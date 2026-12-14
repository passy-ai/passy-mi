package quota

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// CodexBase is the ChatGPT backend that answers for a signed-in Codex CLI.
const CodexBase = "https://chatgpt.com/backend-api"

// CodexReader reads the allowance of the ChatGPT account the Codex CLI is signed in to.
//
// The login belongs to the CLI: we read ~/.codex/auth.json where it is, and never copy the
// token. A copy would go stale the moment the CLI refreshes, which signs the user out of
// their own tool — the one failure this design must not have.
type CodexReader struct {
	Home   string // ~/.codex
	Base   string // defaults to CodexBase; a test points it at its own server
	Now    func() time.Time
	Client *http.Client
	// Token reads the access token from the connection this app refreshes, when there is one.
	//
	// The CLI's file stays the fallback: it is the login the CLI keeps fresh while the CLI is
	// running. A CLI nobody is running does not refresh it, so a token that died overnight
	// left the plan answering 401 for a seat that was working. The app's own copy is the one
	// with a refresh behind it.
	Token func() (string, error)
}

// NewCodexReader reads the CLI's own directory, honouring CODEX_HOME for the unusual install.
func NewCodexReader() *CodexReader {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		dir, err := os.UserHomeDir()
		if err != nil {
			dir = "."
		}
		home = filepath.Join(dir, ".codex")
	}
	return &CodexReader{Home: home, Base: CodexBase, Now: time.Now}
}

type codexAuth struct {
	AuthMode string `json:"auth_mode"`
	Tokens   struct {
		AccessToken string `json:"access_token"`
		AccountID   string `json:"account_id"`
	} `json:"tokens"`
}

type codexUsage struct {
	PlanType string `json:"plan_type"`
	// The body a signed-in CLI's backend answers uses `rate_limit` with `primary_window` and
	// `secondary_window`. The shape the vendor emits on response headers and websocket frames
	// spells the same thing `rate_limits` with `primary` and `secondary` inside it, and
	// measures a window in minutes rather than seconds. Both are read: which spelling arrives
	// is the vendor's business, and a plan that answers in the other one used to look like an
	// account with no allowance at all.
	RateLimit  *codexRateLimit `json:"rate_limit"`
	RateLimits *codexRateLimit `json:"rate_limits"`
	// Named allowances. A paid plan reports extra pools beside its session and its week, one
	// per model family ("GPT-5.3-Codex-Spark"); a code review pool is separate again. They are
	// allowances in their own right, so dropping them hid part of what the plan bought.
	Additional  codexNamedLimits `json:"additional_rate_limits"`
	CodeReview  *codexRateLimit  `json:"code_review_rate_limit"`
	CodeReviews *codexRateLimit  `json:"code_review_rate_limits"`
	Credits     *struct {
		HasCredits bool     `json:"has_credits"`
		Unlimited  bool     `json:"unlimited"`
		Balance    *float64 `json:"balance"`
	} `json:"credits"`
	ResetCredits *struct {
		AvailableCount int `json:"available_count"`
	} `json:"rate_limit_reset_credits"`
}

// codexRateLimit is one pool of allowance: the base plan's, a named limit's, or the code
// review pool's. Its two windows are read under either spelling, and a named limit may nest
// them under `rate_limit` again.
type codexRateLimit struct {
	Allowed         bool            `json:"allowed"`
	LimitReached    bool            `json:"limit_reached"`
	PrimaryWindow   *codexWindow    `json:"primary_window"`
	SecondaryWindow *codexWindow    `json:"secondary_window"`
	Primary         *codexWindow    `json:"primary"`
	Secondary       *codexWindow    `json:"secondary"`
	Nested          *codexRateLimit `json:"rate_limit"`
}

// windowsOf returns the pool's windows in the order the vendor lists them, reading through the
// nested spelling and skipping the slots that reported null.
func (r *codexRateLimit) windowsOf() []*codexWindow {
	if r == nil {
		return nil
	}
	if r.Nested != nil {
		return r.Nested.windowsOf()
	}
	out := make([]*codexWindow, 0, 2)
	for _, window := range []*codexWindow{r.PrimaryWindow, r.Primary, r.SecondaryWindow, r.Secondary} {
		if window != nil {
			out = append(out, window)
		}
	}
	return out
}

// codexNamedLimit is one named allowance and the name the vendor gave it.
type codexNamedLimit struct {
	LimitName string `json:"limit_name"`
	codexRateLimit
}

// codexNamedLimits reads `additional_rate_limits` in either shape it arrives in: an array of
// objects that each carry `limit_name`, or an object keyed by the limit's name.
type codexNamedLimits []codexNamedLimit

func (n *codexNamedLimits) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var list []codexNamedLimit
	if err := json.Unmarshal(data, &list); err == nil {
		*n = list
		return nil
	}
	var byName map[string]codexRateLimit
	if err := json.Unmarshal(data, &byName); err != nil {
		return err
	}
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	sort.Strings(names)
	named := make(codexNamedLimits, 0, len(names))
	for _, name := range names {
		named = append(named, codexNamedLimit{LimitName: name, codexRateLimit: byName[name]})
	}
	*n = named
	return nil
}

type codexWindow struct {
	// Both spellings of the same two fields: `used_percent` and `usedPercent` arrive from the
	// endpoint and from the event stream respectively, and they are pointers so an absent
	// percent is not a spent window.
	UsedPercent        *float64 `json:"used_percent"`
	UsedPercentCamel   *float64 `json:"usedPercent"`
	LimitWindowSeconds int64    `json:"limit_window_seconds"`
	WindowMinutes      int64    `json:"window_minutes"`
	ResetAfterSeconds  int64    `json:"reset_after_seconds"`
	ResetAt            int64    `json:"reset_at"`
}

func (w *codexWindow) percent() float64 {
	if w.UsedPercent != nil {
		return *w.UsedPercent
	}
	if w.UsedPercentCamel != nil {
		return *w.UsedPercentCamel
	}
	return 0
}

// minutes is how long the window lasts, from whichever unit the vendor stated it in.
func (w *codexWindow) minutes() int {
	if w.LimitWindowSeconds > 0 {
		return int(w.LimitWindowSeconds / 60)
	}
	return int(w.WindowMinutes)
}

// Windows reads the plan's windows. It returns an error rather than a zero window when the
// read fails: a quota that reads 0 blocks everything at the worst possible moment.
func (r *CodexReader) Windows() ([]Window, error) {
	auth, err := r.auth()
	if err != nil {
		return nil, err
	}
	usage, err := r.usage(auth)
	if err != nil {
		return nil, err
	}
	now := r.now()

	out := make([]Window, 0, 4)
	// add turns one window into one row. `fallback` is the vendor's slot name, used only when
	// the window states no length; `label` is the vendor's own name for a named pool, and
	// `kindPrefix` keeps two pools of the same length from becoming one key on screen.
	add := func(fallback, kindPrefix, label string, w *codexWindow) {
		if w == nil {
			return
		}
		// The window's own length is the period. The name beside it is a slot, not a period: a
		// free plan calls its thirty day allowance "primary", and labelling that "Session" put
		// a month countdown next to the word.
		span := w.minutes()
		kind := windowKindForSpan(span)
		if kind == "" {
			kind = fallback
		}
		if kindPrefix != "" {
			kind = kindPrefix + ":" + kind
		}
		out = append(out, Window{
			Provider:   "codex",
			Account:    shortID(auth.Tokens.AccountID),
			Plan:       usage.PlanType,
			Kind:       kind,
			Label:      label,
			Span:       span,
			Used:       w.percent(),
			Unit:       UnitPercent,
			ResetsAt:   resetAt(w, now),
			Provenance: Provenance{Source: SourceVendor, Confidence: Live, AsOf: now},
		})
	}

	base := usage.RateLimit
	if base == nil {
		base = usage.RateLimits
	}
	for index, window := range base.windowsOf() {
		fallback := "primary"
		if index%2 == 1 {
			fallback = "secondary"
		}
		add(fallback, "", "", window)
	}
	for _, named := range usage.Additional {
		name := strings.TrimSpace(named.LimitName)
		if name == "" {
			continue
		}
		for _, window := range named.codexRateLimit.windowsOf() {
			// A named pool is its own allowance: its kind carries the name, and the label is
			// the name itself, so the panel prints "GPT-5.3-Codex-Spark" and not a slug.
			add("window", codexSlug(name), name, window)
		}
	}
	review := usage.CodeReview
	if review == nil {
		review = usage.CodeReviews
	}
	for _, window := range review.windowsOf() {
		add("window", "code_review", "Code review", window)
	}
	if len(out) == 0 {
		return nil, errors.New("codex: the account reports no window")
	}
	return out, nil
}

// codexSlug turns a limit's name into a stable key. It is not displayed: a named allowance
// keeps its own name in Label, and this only has to be unique and printable.
func codexSlug(name string) string {
	var slug strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			slug.WriteRune(r)
			dash = false
		case !dash && slug.Len() > 0:
			slug.WriteByte('-')
			dash = true
		}
	}
	return strings.TrimSuffix(slug.String(), "-")
}

func (r *CodexReader) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *CodexReader) auth() (codexAuth, error) {
	var auth codexAuth
	path := filepath.Join(r.Home, "auth.json")
	body, err := os.ReadFile(path)
	if err != nil {
		return auth, fmt.Errorf("codex: read %s: %w", path, err)
	}
	if err := json.Unmarshal(body, &auth); err != nil {
		return auth, fmt.Errorf("codex: parse %s: %w", path, err)
	}
	if auth.Tokens.AccessToken == "" {
		return auth, errors.New("codex: the CLI is not signed in")
	}
	// The account id stays the CLI's: it is written at sign-in and does not expire. Only the
	// token is borrowed, because only the token is the thing that dies.
	if r.Token != nil {
		if token, err := r.Token(); err == nil && token != "" {
			auth.Tokens.AccessToken = token
		}
	}
	return auth, nil
}

func (r *CodexReader) usage(auth codexAuth) (codexUsage, error) {
	var usage codexUsage
	base := r.Base
	if base == "" {
		base = CodexBase
	}
	req, err := http.NewRequest(http.MethodGet, base+"/wham/usage", nil)
	if err != nil {
		return usage, err
	}
	req.Header.Set("Authorization", "Bearer "+auth.Tokens.AccessToken)
	req.Header.Set("Accept", "application/json")
	if auth.Tokens.AccountID != "" {
		req.Header.Set("chatgpt-account-id", auth.Tokens.AccountID)
	}
	client := r.Client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	res, err := client.Do(req)
	if err != nil {
		return usage, fmt.Errorf("codex: usage: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return usage, fmt.Errorf("codex: usage: %s", res.Status)
	}
	if err := json.NewDecoder(res.Body).Decode(&usage); err != nil {
		return usage, fmt.Errorf("codex: decode usage: %w", err)
	}
	return usage, nil
}

// windowKindForSpan names a window by how long it lasts. The boundaries are the vendor's
// own periods, with slack for a window that reports 7 days as 10080 minutes and a day as
// 1440: a four hour fifty minute window is the five hour one.
func windowKindForSpan(minutes int) string {
	switch {
	case minutes <= 0:
		return ""
	case minutes <= 6*60:
		return "five_hour"
	case minutes <= 36*60:
		return "daily"
	case minutes <= 8*24*60:
		return "seven_day"
	default:
		return "monthly"
	}
}

func resetAt(w *codexWindow, now time.Time) time.Time {
	if w.ResetAt > 0 {
		return time.Unix(w.ResetAt, 0)
	}
	if w.ResetAfterSeconds > 0 {
		return now.Add(time.Duration(w.ResetAfterSeconds) * time.Second)
	}
	return time.Time{}
}

// shortID keeps a prefix of an account id, so a window can be attributed on screen without
// putting a full identifier into a log or a screenshot.
func shortID(id string) string {
	if id == "" {
		return ""
	}
	if i := strings.IndexAny(id, "-"); i > 0 && i <= 12 {
		return id[:i]
	}
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
