package quota

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// KiroBase is the AWS Q host that reports a Kiro plan's usage.
const KiroBase = "https://q.us-east-1.amazonaws.com"

// kiroQuota is the getUsageLimits call Kiro's own client makes. `origin=AI_EDITOR` and
// `resourceType=AGENTIC_REQUEST` are the service's words for the client and for the requests
// the plan counts; drop either and the route answers about something else.
const kiroQuota = "/getUsageLimits?isEmailRequired=true&origin=AI_EDITOR&resourceType=AGENTIC_REQUEST"

// kiroUserAgent is read by the service as the client family. It goes in the AWS SDK's own
// header rather than `User-Agent` because that is where this route looks for it.
const kiroUserAgent = "aws-sdk-js/3.0.0 Kiro"

// KiroReader reads a Kiro plan's request allowances.
//
// Kiro answers in the AWS SDK's own shape and does not document it for this route: the counts
// arrive in a breakdown list whose field names are the SDK's, not Kiro's. The document is walked
// for objects carrying a cap and a used or remaining count, and a reply with no such pair fails
// naming the keys that arrived.
type KiroReader struct {
	Token  func() (string, error)
	Base   string // defaults to KiroBase
	Now    func() time.Time
	Client *http.Client
}

// NewKiroReader reads the Kiro login the credential pool holds.
func NewKiroReader() *KiroReader {
	return &KiroReader{Token: kiroToken, Base: KiroBase, Now: time.Now}
}

// Windows reads one window per allowance the plan reports.
func (r *KiroReader) Windows() ([]Window, error) {
	if r.Token == nil {
		return nil, errors.New("kiro: no credential source")
	}
	token, err := r.Token()
	if err != nil {
		return nil, fmt.Errorf("kiro: %w", err)
	}
	doc, err := r.usage(token)
	if err != nil {
		return nil, err
	}
	return windowsFromDoc("kiro", doc, r.now())
}

func (r *KiroReader) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *KiroReader) usage(token string) (map[string]any, error) {
	base := r.Base
	if base == "" {
		base = KiroBase
	}
	req, err := http.NewRequest(http.MethodGet, base+kiroQuota, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("x-amz-user-agent", kiroUserAgent)
	client := r.Client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("kiro: usage: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("kiro: usage: %s", res.Status)
	}
	var doc map[string]any
	if err := json.NewDecoder(res.Body).Decode(&doc); err != nil {
		return nil, fmt.Errorf("kiro: decode usage: %w", err)
	}
	return doc, nil
}

// kiroToken reads the Kiro login from the shared pool.
func kiroToken() (string, error) {
	login, err := poolLoginFor("kiro")
	if err != nil {
		return "", fmt.Errorf("kiro: %w", err)
	}
	return login.Token, nil
}
