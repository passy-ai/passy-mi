package quota

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// ClaudeBase is the API host that answers for a signed-in Claude Code.
const ClaudeBase = "https://api.anthropic.com"

// claudeUserAgent is not cosmetic: Anthropic's OAuth endpoints reject a request from the
// subscription surface without the client's own User-Agent, and a bare Go client is
// refused before the token is even read.
const claudeUserAgent = "claude-code/2.1.0"

// claudeBeta is the OAuth beta that exposes the usage route to a subscription token.
const claudeBeta = "oauth-2025-04-20"

// ClaudeReader reads a Claude Code plan's windows.
//
// The token belongs to the Claude Code CLI and is read where that CLI keeps it — the
// Keychain item on macOS, ~/.claude/.credentials.json elsewhere — and never refreshed
// here. Rotating it would sign the user out of their own terminal.
type ClaudeReader struct {
	// Token is where the credential comes from. Tests inject one; the default reads the
	// CLI's own storage for this platform.
	Token  func() (string, error)
	Base   string // defaults to ClaudeBase
	Now    func() time.Time
	Client *http.Client
}

// NewClaudeReader reads the login the Claude Code CLI already has.
func NewClaudeReader() *ClaudeReader {
	return &ClaudeReader{Token: claudeToken, Base: ClaudeBase, Now: time.Now}
}

// claudeUsage is the shape the subscription usage route answers with. Every window is
// optional: a plan that bills one bucket simply omits the others.
type claudeUsage struct {
	FiveHour       *claudeWindow `json:"five_hour"`
	SevenDay       *claudeWindow `json:"seven_day"`
	SevenDayOpus   *claudeWindow `json:"seven_day_opus"`
	SevenDaySonnet *claudeWindow `json:"seven_day_sonnet"`
	SevenDayApps   *claudeWindow `json:"seven_day_oauth_apps"`
}

type claudeWindow struct {
	Utilization float64 `json:"utilization"`
	ResetsAt    string  `json:"resets_at"`
}

// Windows reads the plan's session and weekly windows.
func (r *ClaudeReader) Windows() ([]Window, error) {
	if r.Token == nil {
		return nil, errors.New("claude: no credential source")
	}
	token, err := r.Token()
	if err != nil {
		return nil, fmt.Errorf("claude: %w", err)
	}
	usage, err := r.usage(token)
	if err != nil {
		return nil, err
	}
	now := r.now()

	windows := make([]Window, 0, 3)
	add := func(kind string, w *claudeWindow) {
		if w == nil {
			return
		}
		windows = append(windows, Window{
			Provider:   "claude",
			Kind:       kind,
			Span:       spanForKind(kind),
			Used:       w.Utilization,
			Unit:       UnitPercent,
			ResetsAt:   parseTime(w.ResetsAt),
			Provenance: Provenance{Source: SourceVendor, Confidence: Live, AsOf: now},
		})
	}
	add("five_hour", usage.FiveHour)
	add("seven_day", usage.SevenDay)
	add("seven_day_opus", usage.SevenDayOpus)
	add("seven_day_sonnet", usage.SevenDaySonnet)
	add("seven_day_oauth_apps", usage.SevenDayApps)
	if len(windows) == 0 {
		return nil, errors.New("claude: the plan reports no window")
	}
	return windows, nil
}

func (r *ClaudeReader) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *ClaudeReader) usage(token string) (claudeUsage, error) {
	var usage claudeUsage
	base := r.Base
	if base == "" {
		base = ClaudeBase
	}
	req, err := http.NewRequest(http.MethodGet, base+"/api/oauth/usage", nil)
	if err != nil {
		return usage, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("anthropic-beta", claudeBeta)
	req.Header.Set("User-Agent", claudeUserAgent)
	client := r.Client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	res, err := client.Do(req)
	if err != nil {
		return usage, fmt.Errorf("claude: usage: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		// 401 here is the ordinary "the CLI's token expired" case. It is reported as a
		// failure, not repaired: the CLI refreshes it on its next run, and that is the
		// only place a rotation is safe.
		return usage, fmt.Errorf("claude: usage: %s", res.Status)
	}
	if err := json.NewDecoder(res.Body).Decode(&usage); err != nil {
		return usage, fmt.Errorf("claude: decode usage: %w", err)
	}
	return usage, nil
}

// parseClaudeCredential pulls the access token out of the credential document the Claude
// Code CLI owns. One parser serves both platforms: the Keychain item holds the same JSON
// the file does.
func parseClaudeCredential(body []byte) (string, error) {
	var doc struct {
		OAuth struct {
			AccessToken string `json:"accessToken"`
			ExpiresAt   int64  `json:"expiresAt"`
		} `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", fmt.Errorf("parse credential: %w", err)
	}
	token, err := cleanToken(doc.OAuth.AccessToken)
	if err != nil {
		return "", err
	}
	// An expiry in the past is reported, never repaired: the CLI is the only place a
	// rotation is safe, and a window built on a dead token would fail on the next request.
	if doc.OAuth.ExpiresAt > 0 && time.Now().UnixMilli() >= doc.OAuth.ExpiresAt {
		return "", errors.New("the CLI's token has expired")
	}
	return token, nil
}
