package quota

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// ClineBase is the Cline API that reports a plan's usage limits.
const ClineBase = "https://api.cline.bot"

// clineQuota is the account's usage-limits route.
const clineQuota = "/api/v1/users/me/plan/usage-limits"

// ClineReader reads a Cline plan's request allowances.
//
// Cline's plan limits are not a published shape: the account page reads them, and their names
// have moved between releases. The document is walked for objects carrying a cap and a used or
// remaining count, so a renamed field still produces a window, and a reply with no such pair
// fails naming the keys that arrived.
type ClineReader struct {
	Token  func() (string, error)
	Base   string // defaults to ClineBase
	Now    func() time.Time
	Client *http.Client
}

// NewClineReader reads the Cline login the credential pool holds.
func NewClineReader() *ClineReader {
	return &ClineReader{Token: clineToken, Base: ClineBase, Now: time.Now}
}

// Windows reads one window per allowance the plan reports.
func (r *ClineReader) Windows() ([]Window, error) {
	if r.Token == nil {
		return nil, errors.New("cline: no credential source")
	}
	token, err := r.Token()
	if err != nil {
		return nil, fmt.Errorf("cline: %w", err)
	}
	doc, err := r.usage(token)
	if err != nil {
		return nil, err
	}
	return windowsFromDoc("cline", doc, r.now())
}

func (r *ClineReader) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *ClineReader) usage(token string) (map[string]any, error) {
	base := r.Base
	if base == "" {
		base = ClineBase
	}
	req, err := http.NewRequest(http.MethodGet, base+clineQuota, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	client := r.Client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cline: usage: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cline: usage: %s", res.Status)
	}
	var doc map[string]any
	if err := json.NewDecoder(res.Body).Decode(&doc); err != nil {
		return nil, fmt.Errorf("cline: decode usage: %w", err)
	}
	return doc, nil
}

// clineToken reads the Cline login from the shared pool.
func clineToken() (string, error) {
	login, err := poolLoginFor("cline")
	if err != nil {
		return "", fmt.Errorf("cline: %w", err)
	}
	return login.Token, nil
}
