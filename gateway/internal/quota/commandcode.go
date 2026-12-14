package quota

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// CommandCodeBase is the Command Code API. The plan's windows are on its /alpha routes, which
// are the ones the vendor's own CLI's `/usage` reads; the /provider model endpoint next door is
// a different surface and knows nothing about a plan.
const CommandCodeBase = "https://api.commandcode.ai"

// commandCodeCredits is the plan's remaining credits and its window caps.
const commandCodeCredits = "/alpha/billing/credits"

// commandCodeSubscriptions names the plan the account is on.
const commandCodeSubscriptions = "/alpha/billing/subscriptions"

// CommandCodeReader reads a Command Code plan: the credits left this month and the two rolling
// windows the vendor enforces beside them.
//
// The shape is documented in the vendor's own client and confirmed against
// a live account: `credits` holds the dollars, `windowLimits` holds fiveHour and weekly, each
// with `used`, `cap` and an `resetAt` in unix milliseconds. The plan's name is a separate
// route, and it is the id (`individual-goat`) rather than a display name.
type CommandCodeReader struct {
	Token  func() (string, error)
	Base   string // defaults to CommandCodeBase
	Now    func() time.Time
	Client *http.Client
}

// NewCommandCodeReader reads the token stored on a Command Code connection.
func NewCommandCodeReader() *CommandCodeReader {
	return &CommandCodeReader{Token: commandCodeToken, Base: CommandCodeBase, Now: time.Now}
}

func (r *CommandCodeReader) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *CommandCodeReader) client() *http.Client {
	if r.Client != nil {
		return r.Client
	}
	return &http.Client{Timeout: 10 * time.Second}
}

// commandCodeCreditsDoc is /alpha/billing/credits as the vendor sends it.
//
// Every number is `any` because the vendor is inconsistent about the type: `used` and `cap`
// arrive as JSON numbers today, and `monthlyCredits` arrives as a number where the plan route
// sends its money as a string. Reading both through numberFrom means a change of type does not
// silently become a zero, which on a plan page reads as "nothing left".
type commandCodeCreditsDoc struct {
	Credits *struct {
		MonthlyCredits   any  `json:"monthlyCredits"`
		PurchasedCredits any  `json:"purchasedCredits"`
		FreeCredits      any  `json:"freeCredits"`
		BelowThreshold   bool `json:"belowThreshold"`
	} `json:"credits"`
	WindowLimits *struct {
		Limited  bool               `json:"limited"`
		Exceeded *bool              `json:"exceeded"`
		FiveHour *commandCodeWindow `json:"fiveHour"`
		Weekly   *commandCodeWindow `json:"weekly"`
	} `json:"windowLimits"`
}

type commandCodeWindow struct {
	Used     any   `json:"used"`
	Cap      any   `json:"cap"`
	ResetAt  any   `json:"resetAt"` // unix milliseconds
	Exceeded *bool `json:"exceeded"`
}

// Windows reads the plan's two rolling allowances, the five-hour session and the week.
//
// The month's credits are deliberately left out. The vendor reports how many are *left*, never
// what the month started with, so there is no honest percentage to draw: the difference would
// need the plan's price, which is a number this gateway does not have and will not guess. A
// window of `remaining` in dollars is not the shape the panel draws, and a cap invented to make
// it fit would be wrong on every account that bought credits on top of its plan.
func (r *CommandCodeReader) Windows() ([]Window, error) {
	if r.Token == nil {
		return nil, errors.New("commandcode: no credential source")
	}
	token, err := r.Token()
	if err != nil {
		return nil, fmt.Errorf("commandcode: %w", err)
	}
	if token == "" {
		return nil, errors.New("commandcode: no token stored on the connection")
	}
	doc, err := r.credits(token)
	if err != nil {
		return nil, err
	}
	now := r.now()
	windows := make([]Window, 0, 3)

	if limits := doc.WindowLimits; limits != nil {
		for _, spec := range []struct {
			kind string
			win  *commandCodeWindow
		}{
			{"five_hour", limits.FiveHour},
			{"seven_day", limits.Weekly},
		} {
			window, ok := commandCodePercentWindow("commandcode", spec.kind, spec.win, now)
			if ok {
				windows = append(windows, window)
			}
		}
	}

	if len(windows) == 0 {
		return nil, fmt.Errorf("commandcode: no windows in the credits answer")
	}
	return windows, nil
}

// plan names the subscription the token is on, which is the only place the tier is written
// down. Best effort: a plan that cannot be named still has usable windows.
func (r *CommandCodeReader) plan(token string) string {
	var doc struct {
		Data *struct {
			PlanID string `json:"planId"`
			Status string `json:"status"`
		} `json:"data"`
	}
	if err := getJSON(r.client(), r.Base+commandCodeSubscriptions, token, &doc); err != nil {
		return ""
	}
	if doc.Data == nil || doc.Data.PlanID == "" {
		return ""
	}
	if doc.Data.Status == "canceled" || doc.Data.Status == "incomplete_expired" {
		return ""
	}
	return doc.Data.PlanID
}

func (r *CommandCodeReader) credits(token string) (commandCodeCreditsDoc, error) {
	var doc commandCodeCreditsDoc
	err := getJSON(r.client(), r.Base+commandCodeCredits, token, &doc)
	return doc, err
}

// commandCodePercentWindow turns one {used, cap, resetAt} into a share. A window with no cap is
// not a window: dividing by it would be an infinite percentage.
func commandCodePercentWindow(provider, kind string, win *commandCodeWindow, now time.Time) (Window, bool) {
	if win == nil {
		return Window{}, false
	}
	used, hasUsed := numberFrom(map[string]any{"v": win.Used}, "v")
	cap, hasCap := numberFrom(map[string]any{"v": win.Cap}, "v")
	if !hasUsed || !hasCap || cap <= 0 {
		return Window{}, false
	}
	share := used / cap * 100
	return Window{
		Provider: provider,
		Kind:     kind,
		// The vendor names its own periods, so the length travels with the window and the
		// panel never has to look a name up.
		Span:     spanForKind(kind),
		Used:     roundPercent(share),
		Limit:    100,
		Unit:     UnitPercent,
		ResetsAt: millisOrZero(win.ResetAt),
		Provenance: Provenance{
			Source:     SourceVendor,
			Confidence: Live,
			AsOf:       now,
		},
	}, true
}

// commandCodeToken reads the account Command Code's own CLI is signed in to, the same file
// magpie reads: ~/.commandcode/auth.json. It is only a fallback; the proxy passes the token
// stored on the connection, which is the one that serves requests.
func commandCodeToken() (string, error) {
	body, err := readTokenFile(configPath(".commandcode", "auth.json"))
	if err != nil {
		return "", fmt.Errorf("commandcode: %w", err)
	}
	var doc struct {
		APIKey string `json:"apiKey"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", fmt.Errorf("commandcode: auth.json: %w", err)
	}
	if doc.APIKey == "" {
		return "", errors.New("commandcode: auth.json has no apiKey")
	}
	return doc.APIKey, nil
}

// getJSON performs one authenticated read. The two routes are on the vendor's alpha surface and
// answer JSON; anything else is reported with its status so a moved route reads as a 404 rather
// than as an empty plan.
func getJSON(client *http.Client, url, token string, into any) error {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, into); err != nil {
		return fmt.Errorf("%s: %w", url, err)
	}
	return nil
}

// millisOrZero reads a unix-millisecond stamp. The vendor sends it as a number; a stamp in
// seconds would be a date in 1970 and is left out rather than printed as a countdown.
func millisOrZero(value any) time.Time {
	raw, ok := numberFrom(map[string]any{"v": value}, "v")
	if !ok || raw <= 0 {
		return time.Time{}
	}
	// Seconds and milliseconds are 1970 and 2026 respectively at this magnitude.
	if raw < 1e11 {
		return time.Unix(int64(raw), 0)
	}
	return time.UnixMilli(int64(raw))
}

// sumNumbers adds the numeric fields it was given, reporting whether any of them was a number.
func sumNumbers(values ...any) (float64, bool) {
	total := 0.0
	found := false
	for _, value := range values {
		number, ok := numberFrom(map[string]any{"v": value}, "v")
		if !ok {
			continue
		}
		found = true
		total += number
	}
	return total, found
}
