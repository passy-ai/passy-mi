package quota

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"time"
)

// GeminiBase is the code-assist host a signed-in Gemini CLI talks to.
const GeminiBase = "https://cloudcode-pa.googleapis.com"

// GeminiReader reads the per-model allowance of the Gemini plan a CLI is signed in to.
//
// Gemini reports the opposite of everyone else: a remaining fraction per model, where 1.0
// is untouched. The window carries the *used* share, because a list that mixes "80% left"
// with "20% used" is unreadable at a glance.
type GeminiReader struct {
	Token  func() (string, error)
	Base   string
	Now    func() time.Time
	Client *http.Client
}

// NewGeminiReader reads the login the Gemini CLI already has.
func NewGeminiReader() *GeminiReader {
	return &GeminiReader{Token: geminiToken, Base: GeminiBase, Now: time.Now}
}

// Gemini's endpoint names, kept as constants because a typo in a gRPC-style method path
// is a 404 that reads like an outage.
const (
	geminiLoadAssist = "/v1internal:loadCodeAssist"
	geminiQuota      = "/v1internal:retrieveUserQuota"
)

type geminiBucket struct {
	ModelID           string  `json:"modelId"`
	RemainingFraction float64 `json:"remainingFraction"`
	ResetTime         string  `json:"resetTime"`
}

// Windows reads one window per model, worst remaining first: a plan that is out of one
// model and fine on the rest must not report "fine" at the top of the list.
func (r *GeminiReader) Windows() ([]Window, error) {
	if r.Token == nil {
		return nil, errors.New("gemini: no credential source")
	}
	token, err := r.Token()
	if err != nil {
		return nil, fmt.Errorf("gemini: %w", err)
	}
	project, err := r.project(token)
	if err != nil {
		return nil, err
	}
	buckets, err := r.buckets(token, project)
	if err != nil {
		return nil, err
	}
	now := r.now()

	windows := make([]Window, 0, len(buckets))
	for _, bucket := range buckets {
		if bucket.RemainingFraction > 1 {
			return nil, errors.New("gemini: the plan reports more than 100% remaining")
		}
		windows = append(windows, Window{
			Provider:   "gemini",
			Kind:       bucket.ModelID,
			Used:       roundPercent((1 - bucket.RemainingFraction) * 100),
			Unit:       UnitPercent,
			ResetsAt:   parseTime(bucket.ResetTime),
			Provenance: Provenance{Source: SourceVendor, Confidence: Live, AsOf: now},
		})
	}
	if len(windows) == 0 {
		return nil, errors.New("gemini: the plan reports no model")
	}
	sort.SliceStable(windows, func(i, j int) bool { return windows[i].Used > windows[j].Used })
	return windows, nil
}

func (r *GeminiReader) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *GeminiReader) client() *http.Client {
	if r.Client != nil {
		return r.Client
	}
	return &http.Client{Timeout: 15 * time.Second}
}

// project asks the plan which Cloud project the quota belongs to. The quota route needs
// it, and it is not a secret: it names the subscription, not the credential.
func (r *GeminiReader) project(token string) (string, error) {
	var payload struct {
		Metadata struct {
			PluginType string `json:"pluginType"`
		} `json:"metadata"`
	}
	payload.Metadata.PluginType = "GEMINI"
	var reply struct {
		CloudAICompanionProject string `json:"cloudaicompanionProject"`
	}
	if err := r.post(token, geminiLoadAssist, payload, &reply); err != nil {
		return "", fmt.Errorf("gemini: load project: %w", err)
	}
	if reply.CloudAICompanionProject == "" {
		return "", errors.New("gemini: the plan names no project")
	}
	return reply.CloudAICompanionProject, nil
}

func (r *GeminiReader) buckets(token, project string) ([]geminiBucket, error) {
	payload := struct {
		Project string `json:"project"`
	}{Project: project}
	var reply struct {
		Buckets []geminiBucket `json:"buckets"`
	}
	if err := r.post(token, geminiQuota, payload, &reply); err != nil {
		// The route answers "quota unavailable" with a 200 and no buckets on some plans;
		// that is an empty answer, not a failure to report as zero.
		return nil, fmt.Errorf("gemini: quota: %w", err)
	}
	return reply.Buckets, nil
}

func (r *GeminiReader) post(token, path string, payload, reply any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	base := r.Base
	if base == "" {
		base = GeminiBase
	}
	req, err := http.NewRequest(http.MethodPost, base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	res, err := r.client().Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s", res.Status)
	}
	return json.NewDecoder(res.Body).Decode(reply)
}

// geminiToken reads the Gemini CLI's credential file, or an explicitly provided token.
func geminiToken() (string, error) {
	if token := os.Getenv("GEMINI_OAUTH_ACCESS_TOKEN"); token != "" {
		return cleanToken(token)
	}
	body, err := readTokenFile(configPath(".gemini", "oauth_creds.json"))
	if err != nil {
		return "", errors.New("the CLI is not signed in")
	}
	token, err := jsonField(body, "access_token")
	if err != nil {
		return "", fmt.Errorf("parse credential: %w", err)
	}
	return cleanToken(token)
}
