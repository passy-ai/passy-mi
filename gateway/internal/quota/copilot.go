package quota

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// CopilotBase is the GitHub API that answers for a Copilot seat.
const CopilotBase = "https://api.github.com"

// CopilotReader reads a Copilot plan's monthly allowances.
//
// Copilot counts two things — chat requests and completions — against one reset date, and
// reports each as an entitlement, a remaining count and, on newer seats, the share left. The
// reader turns whichever arrived into a used share so one panel can compare a Copilot seat with
// a Claude plan.
type CopilotReader struct {
	Token  func() (string, error)
	Base   string
	Now    func() time.Time
	Client *http.Client
}

// NewCopilotReader reads the token the Copilot plugin or the shared pool already holds.
func NewCopilotReader() *CopilotReader {
	return &CopilotReader{Token: copilotToken, Base: CopilotBase, Now: time.Now}
}

type copilotSnapshot struct {
	Entitlement float64 `json:"entitlement"`
	Remaining   float64 `json:"remaining"`
	// PercentRemaining is a pointer because a seat that does not report it must fall back to
	// the pair, and an absent field would otherwise read as "0% remaining" — a spent seat.
	PercentRemaining *float64 `json:"percent_remaining"`
	Unlimited        bool     `json:"unlimited"`
	OverageAllowed   bool     `json:"overage_permitted"`
}

type copilotUsage struct {
	Plan string `json:"copilot_plan"`
	// The reset date carries one of two names depending on the seat's generation: the
	// internal route has answered `reset_date` and `quota_reset_date` in different builds.
	ResetDate      string                     `json:"reset_date"`
	QuotaResetDate string                     `json:"quota_reset_date"`
	QuotaSnapshots map[string]copilotSnapshot `json:"quota_snapshots"`
}

// Windows reads one window per allowance the seat reports.
func (r *CopilotReader) Windows() ([]Window, error) {
	if r.Token == nil {
		return nil, errors.New("copilot: no credential source")
	}
	token, err := r.Token()
	if err != nil {
		return nil, fmt.Errorf("copilot: %w", err)
	}
	usage, err := r.usage(token)
	if err != nil {
		return nil, err
	}
	now := r.now()
	// One reset date covers every allowance on the seat, under whichever of its two names this
	// build sent.
	resets := parseTime(usage.ResetDate)
	if resets.IsZero() {
		resets = parseTime(usage.QuotaResetDate)
	}

	// Sorted so two runs of the same seat produce the same list; a map's order is not a
	// report.
	kinds := make([]string, 0, len(usage.QuotaSnapshots))
	for kind := range usage.QuotaSnapshots {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)

	windows := make([]Window, 0, len(kinds))
	for _, kind := range kinds {
		snapshot := usage.QuotaSnapshots[kind]
		if snapshot.Unlimited || snapshot.Entitlement <= 0 {
			continue
		}
		// percent_remaining is what the seat's own client shows, so it wins when it is there:
		// after a mid-cycle plan change the pair can disagree with it, and the panel should
		// show the number the vendor's page shows. Without it the pair is all there is.
		var used float64
		if snapshot.PercentRemaining != nil {
			used = roundPercent(100 - *snapshot.PercentRemaining)
		} else {
			used = roundPercent((1 - snapshot.Remaining/snapshot.Entitlement) * 100)
		}
		if used < 0 {
			used = 0
		}
		windows = append(windows, Window{
			Provider:   "copilot",
			Plan:       usage.Plan,
			Kind:       kind,
			Used:       used,
			Limit:      snapshot.Entitlement,
			Unit:       UnitRequests,
			ResetsAt:   resets,
			Provenance: Provenance{Source: SourceVendor, Confidence: Live, AsOf: now},
		})
	}
	if len(windows) == 0 {
		return nil, errors.New("copilot: the seat reports no allowance")
	}
	return windows, nil
}

func (r *CopilotReader) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *CopilotReader) usage(token string) (copilotUsage, error) {
	var usage copilotUsage
	base := r.Base
	if base == "" {
		base = CopilotBase
	}
	req, err := http.NewRequest(http.MethodGet, base+"/copilot_internal/user", nil)
	if err != nil {
		return usage, err
	}
	req.Header.Set("Authorization", "token "+token)
	req.Header.Set("Accept", "application/json")
	// GitHub rejects the internal route without a client identity, for the same reason
	// Anthropic does. A token authenticates; these three say which editor is using it.
	req.Header.Set("User-Agent", "GitHubCopilotChat/0.26.7")
	req.Header.Set("Editor-Version", "vscode/1.99.3")
	req.Header.Set("Editor-Plugin-Version", "copilot-chat/0.26.7")
	client := r.Client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	res, err := client.Do(req)
	if err != nil {
		return usage, fmt.Errorf("copilot: usage: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return usage, fmt.Errorf("copilot: usage: %s", res.Status)
	}
	if err := json.NewDecoder(res.Body).Decode(&usage); err != nil {
		return usage, fmt.Errorf("copilot: decode usage: %w", err)
	}
	return usage, nil
}

// copilotToken reads an explicitly provided token first, then the pool this app imports its
// connections from, then the files the Copilot plugins write. `gh auth token` is deliberately
// not shelled out to: it would make a quota refresh depend on a second interactive tool being
// installed.
func copilotToken() (string, error) {
	for _, name := range []string{"GITHUB_COPILOT_TOKEN", "COPILOT_API_TOKEN"} {
		if token := os.Getenv(name); token != "" {
			return cleanToken(token)
		}
	}
	// The pool is where this app's own connections live, so a seat imported there is the one the
	// panel is showing.
	if login, err := poolLoginFor("copilot"); err == nil {
		return login.Token, nil
	}
	for _, name := range []string{"apps.json", "hosts.json"} {
		path := filepath.Join(copilotConfigDir(), name)
		body, err := readTokenFile(path)
		if err != nil {
			continue
		}
		var doc map[string]struct {
			OAuthToken string `json:"oauth_token"`
		}
		if err := json.Unmarshal(body, &doc); err != nil {
			continue
		}
		for _, entry := range doc {
			if entry.OAuthToken != "" {
				return cleanToken(entry.OAuthToken)
			}
		}
	}
	return "", errors.New("no Copilot plug-in credential on this Mac")
}

func copilotConfigDir() string {
	if dir := os.Getenv("COPILOT_CONFIG_DIR"); dir != "" {
		return dir
	}
	return configPath(".config", "github-copilot")
}
