// Command passybar is the menu bar app and the gateway, in one process.
//
// There is no helper, no sidecar and no second signature: the executable in the bundle is
// both the status item and the localhost proxy. `--headless` exists for running the gateway
// under a test harness or over SSH, where there is no window server to draw a tray in.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"fyne.io/systray"

	"github.com/mnfst/llm-gateway/internal/gateway"
	"github.com/mnfst/llm-gateway/internal/keys"
	"github.com/mnfst/llm-gateway/internal/limits"
	"github.com/mnfst/llm-gateway/internal/otlp"
	"github.com/mnfst/llm-gateway/internal/settings"
	dstore "github.com/mnfst/llm-gateway/internal/store"
)

// version is stamped by the Makefile.
var version = "0.1.0-dev"

// lmnrAccount is where a collector key is kept when it is not in the environment.
const lmnrAccount = "laminar-project-key"

type app struct {
	store  *settings.Store
	db     *dstore.DB
	keys   *keys.Store
	ledger *limits.Ledger
	spans  *otlp.Exporter
	server *gateway.Server
	logger *log.Logger

	mu       sync.Mutex
	healthy  bool
	lastErr  string
	lastPing time.Time
}

func main() {
	headless := flag.Bool("headless", false, "run the gateway without the menu bar item")
	printConfig := flag.Bool("print-config", false, "print the client configuration as JSON and exit")
	flag.Parse()

	a, err := newApp()
	if err != nil {
		fmt.Fprintln(os.Stderr, "passybar:", err)
		os.Exit(1)
	}

	if *printConfig {
		a.printConfig()
		a.cleanup()
		return
	}

	addr, err := a.server.Start()
	if err != nil {
		fmt.Fprintln(os.Stderr, "passybar: gateway:", err)
		os.Exit(1)
	}
	// Record the port actually bound, so a client reading settings.json finds the live one
	// rather than the last one this process happened to try.
	//
	// Only when it is the configured port. Saving a fallback made a momentary collision
	// permanent: one relaunch while the old listener was still closing moved the address,
	// and every agent that had been pointed at the old one kept calling a port nothing
	// answered on. A fallback that is not written back heals on the next launch.
	bound := portOf(addr)
	if want := a.store.Snapshot().Port; want == 0 || want == bound {
		_ = a.store.Update(func(s *settings.Settings) error {
			s.Port = bound
			return nil
		})
	}
	a.logger.Printf("passy bar %s: base URL %s", version, a.server.BaseURL())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.spans.Start(ctx)
	a.watchHealth(ctx)

	if *headless {
		a.runHeadless()
		cancel()
		a.cleanup()
		return
	}
	a.runTray(cancel)
}

func newApp() (*app, error) {
	store, err := settings.Load()
	if err != nil {
		return nil, err
	}
	logger, closer := newLogger()
	a := &app{
		store:  store,
		keys:   keys.New(),
		logger: logger,
	}

	dir := filepath.Dir(store.Path())
	ledgerPath := filepath.Join(dir, "usage.jsonl")
	ledger, err := limits.Open(ledgerPath)
	if err != nil {
		closer()
		return nil, fmt.Errorf("usage ledger: %w", err)
	}
	a.ledger = ledger

	// The database is the record: the JSONL files beside it are what it replaced, and are
	// imported once into empty tables. A failure to open it must not stop the gateway from
	// starting — a person with a full disk still wants to route requests — so the ledger and
	// the span log simply stay on their files.
	db, dbErr := dstore.Open(filepath.Join(dir, "passy.db"))
	if dbErr != nil {
		logger.Printf("warning: no database, keeping the files: %v", dbErr)
	} else {
		a.db = db
		if tookRequests, tookSpans, err := db.ImportJSONL(
			ledgerPath, filepath.Join(dir, "traces.jsonl"),
		); err != nil {
			logger.Printf("warning: importing the old files: %v", err)
		} else if tookRequests > 0 || tookSpans > 0 {
			logger.Printf("imported %d requests and %d spans into %s", tookRequests, tookSpans, db.Path())
		}
		ledger.UseDB(db)
	}

	otlp.ServiceVersion = version
	a.spans = otlp.New(store, a.laminarKey, func(msg string) { logger.Printf("warning: %s", msg) })
	// One key per collector: a panel with a Laminar sink and a local one cannot send the
	// first key to the second endpoint. Falls back to the single target's key when a sink
	// has none of its own.
	a.spans.SetSinkKey(func(sink settings.Sink) string {
		if sink.ID != "" {
			if value, err := a.keys.Get("sink:" + sink.ID); err == nil && strings.TrimSpace(value) != "" {
				return value
			}
		}
		return a.laminarKey()
	})
	if dir, err := settings.Dir(); err == nil {
		spans := otlp.NewLog(filepath.Join(dir, "traces.jsonl"))
		if a.db != nil {
			spans.UseDB(a.db)
		}
		// The window is applied here, before the first request: the panel writes it into the
		// document and restarts this process, so boot is the one moment it has to be read.
		if days := store.Snapshot().Tracing.RetentionDays; days > 0 {
			spans.SetRetention(days)
		}
		a.spans.SetLog(spans)
	}
	a.server = gateway.New(gateway.Config{
		Store:  store,
		Keys:   a.keys,
		Ledger: ledger,
		Spans:  a.spans,
		Logger: logger,
		// The real gateway routes on who serves a model, which needs the model lists.
		WarmModels: true,
	})
	return a, nil
}

// laminarKey resolves the collector credential at send time: the environment first (which
// is how it is documented and how a developer supplies it), then the Keychain.
func (a *app) laminarKey() string {
	if v := strings.TrimSpace(os.Getenv("LMNR_PROJECT_API_KEY")); v != "" {
		return v
	}
	if v, err := a.keys.Get(lmnrAccount); err == nil {
		return v
	}
	return ""
}

// newLogger writes to ~/Library/Logs/passybar.log and to stderr. The file is 0600 because
// even a disciplined log is a file other local users should not read.
func newLogger() (*log.Logger, func()) {
	home, err := os.UserHomeDir()
	if err != nil {
		return log.New(os.Stderr, "passybar ", log.LstdFlags), func() {}
	}
	dir := filepath.Join(home, "Library", "Logs")
	_ = os.MkdirAll(dir, 0o700)
	f, err := os.OpenFile(filepath.Join(dir, "passybar.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return log.New(os.Stderr, "passybar ", log.LstdFlags), func() {}
	}
	w := &scrubWriter{next: f}
	return log.New(newTee(os.Stderr, w), "passybar ", log.LstdFlags), func() { f.Close() }
}

// scrubWriter is the last line of defence for the "a key never reaches a log line" rule: it
// strips any credential this process knows about from anything written. It is redundant on
// a correct log call, which is the point — a future careless call should not leak.
type scrubWriter struct {
	next io.Writer
}

var (
	secretsMu sync.RWMutex
	secrets   []string
)

// registerSecret teaches the log scrubber about a credential. Only ever called with values
// this process already holds.
func registerSecret(s string) {
	if len(s) < 8 {
		return
	}
	secretsMu.Lock()
	defer secretsMu.Unlock()
	for _, existing := range secrets {
		if existing == s {
			return
		}
	}
	secrets = append(secrets, s)
}

func (w *scrubWriter) Write(p []byte) (int, error) {
	secretsMu.RLock()
	known := append([]string(nil), secrets...)
	secretsMu.RUnlock()

	line := string(p)
	for _, s := range known {
		line = strings.ReplaceAll(line, s, "[redacted]")
	}
	if _, err := w.next.Write([]byte(line)); err != nil {
		return 0, err
	}
	return len(p), nil
}

// teeWriter writes to both sinks, tolerating one of them failing.
type teeWriter struct {
	a, b io.Writer
}

func newTee(a, b io.Writer) io.Writer { return &teeWriter{a: a, b: b} }

func (t *teeWriter) Write(p []byte) (int, error) {
	_, _ = t.a.Write(p)
	return t.b.Write(p)
}

func (a *app) printConfig() {
	cfg := a.store.Snapshot()
	out := map[string]any{
		"base_url":    "http://127.0.0.1:" + strconv.Itoa(cfg.Port) + "/v1",
		"gateway_key": cfg.GatewayKey,
		"providers":   len(cfg.Providers),
		"cards":       len(cfg.Cards),
		"settings":    a.store.Path(),
	}
	if len(cfg.Cards) > 0 {
		out["card_key"] = cfg.Cards[0].Token
	}
	body, _ := json.MarshalIndent(out, "", "  ")
	fmt.Println(string(body))
}

func (a *app) runHeadless() {
	fmt.Printf("listening=%s\n", a.server.Addr())
	fmt.Printf("base_url=%s\n", a.server.BaseURL())
	fmt.Printf("gateway_key=%s\n", a.store.GatewayKey())
	fmt.Printf("cards=%d\n", len(a.store.Snapshot().Cards))
	fmt.Printf("settings=%s\n", a.store.Path())

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	select {
	case <-sig:
	case <-parentGone():
		fmt.Fprintln(os.Stderr, "passybar: the app that started this gateway is gone, stopping")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = a.server.Close(ctx)
}

// parentGone closes when the process that started this gateway is no longer its parent.
//
// This gateway is a child of the menu bar app. A hard kill of the app, a force quit or a
// debugger reparents the child to launchd, where it keeps the loopback port bound and the
// settings file open with nobody able to see it or stop it, and the next launch adopts a
// gateway it did not start. Watching the parent is what makes the gateway's lifetime the
// app's, whatever ends the app.
func parentGone() <-chan struct{} {
	out := make(chan struct{})
	start := os.Getppid()
	if start <= 1 {
		// launchd started this one on purpose, so there is no app whose exit it should follow.
		return out
	}
	go func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for range ticker.C {
			if os.Getppid() != start {
				close(out)
				return
			}
		}
	}()
	return out
}

// watchHealth polls the collector so the tray can show whether traces are actually going
// somewhere, which is a different question from whether the gateway is listening.
func (a *app) watchHealth(ctx context.Context) {
	go func() {
		check := func() {
			cfg := a.store.TracingConfig()
			err := otlp.CheckHealth(ctx, cfg.Endpoint)
			a.mu.Lock()
			a.healthy = err == nil
			a.lastPing = time.Now()
			if err != nil {
				a.lastErr = err.Error()
			} else {
				a.lastErr = ""
			}
			a.mu.Unlock()
		}
		check()
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				check()
			}
		}
	}()
}

func (a *app) healthLine() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lastPing.IsZero() {
		return "traces: checking"
	}
	if a.healthy {
		return "traces: collector reachable"
	}
	return "traces: " + a.lastErr
}

func (a *app) runTray(cancel context.CancelFunc) {
	systray.Run(func() {
		systray.SetTemplateIcon(trayIcon(), trayIcon())
		systray.SetTooltip("passy bar gateway " + a.server.Addr())

		// The title is the reachability readout: a port here means the proxy answered, with
		// no panel to open.
		systray.SetTitle(" ● " + strconv.Itoa(portOf(a.server.Addr())))
		sysInfo := systray.AddMenuItem("gateway "+a.server.Addr(), "listening on loopback")
		sysInfo.Disable()
		traceItem := systray.AddMenuItem(a.healthLine(), "collector health")
		traceItem.Disable()
		systray.AddSeparator()

		copyBase := systray.AddMenuItem("Copy base URL", a.server.BaseURL())
		copyKey := systray.AddMenuItem("Copy gateway key", "clients need this")
		providerItem := systray.AddMenuItem("Add provider key…", "stored in the Keychain")
		limitItem := systray.AddMenuItem("Set token limit…", "a local ledger, not a bill")
		usageItem := systray.AddMenuItem("Usage…", "what this machine has sent")
		systray.AddSeparator()
		tracingItem := systray.AddMenuItemCheckbox("Tracing", "export spans to Laminar",
			a.store.TracingConfig().Enabled)
		bodiesItem := systray.AddMenuItemCheckbox("Send prompts and completions", "off by default",
			a.store.TracingConfig().Bodies)
		systray.AddSeparator()
		rotateItem := systray.AddMenuItem("Rotate gateway key", "invalidates the current one")
		settingsItem := systray.AddMenuItem("Open settings file", a.store.Path())
		systray.AddSeparator()
		quitItem := systray.AddMenuItem("Quit", "stop the gateway too")

		go func() {
			t := time.NewTicker(10 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-t.C:
					traceItem.SetTitle(a.healthLine())
				case <-quitItem.ClickedCh:
					cancel()
					systray.Quit()
					return
				}
			}
		}()

		go func() {
			for {
				select {
				case <-copyBase.ClickedCh:
					copyToClipboard(a.server.BaseURL())
					notify("Base URL copied", a.server.BaseURL())
				case <-copyKey.ClickedCh:
					copyToClipboard(a.store.GatewayKey())
					notify("Gateway key copied", "Clients authenticate with this value.")
				case <-providerItem.ClickedCh:
					if err := a.addProviderFlow(); err != nil {
						notify("Could not add provider", err.Error())
					}
				case <-limitItem.ClickedCh:
					if err := a.setLimitFlow(); err != nil {
						notify("Could not set limit", err.Error())
					}
				case <-usageItem.ClickedCh:
					notify("Usage", a.usageSummary())
				case <-tracingItem.ClickedCh:
					on := a.store.TracingConfig().Enabled
					_ = a.store.Update(func(s *settings.Settings) error {
						s.Tracing.Enabled = !on
						return nil
					})
					if !on {
						tracingItem.Check()
					} else {
						tracingItem.Uncheck()
					}
				case <-bodiesItem.ClickedCh:
					on := a.store.TracingConfig().Bodies
					// Turning bodies ON is the explicit consent the spec requires; the
					// dialog is the record of it.
					if !on {
						if !confirm("Send prompts and completions to Laminar?",
							"Span bodies include message text from your agents. They are sent to the collector you configured.") {
							continue
						}
					}
					_ = a.store.Update(func(s *settings.Settings) error {
						s.Tracing.Bodies = !on
						return nil
					})
					if !on {
						bodiesItem.Check()
					} else {
						bodiesItem.Uncheck()
					}
				case <-rotateItem.ClickedCh:
					if err := a.rotateGatewayKey(); err != nil {
						notify("Could not rotate", err.Error())
					} else {
						notify("Gateway key rotated", "Clients must be updated with the new key.")
					}
				case <-settingsItem.ClickedCh:
					_ = exec.Command("/usr/bin/open", "-R", a.store.Path()).Start()
				}
			}
		}()
	}, func() {
		ctx, cancelCtx := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancelCtx()
		_ = a.server.Close(ctx)
		a.cleanup()
	})
}

func (a *app) cleanup() {
	if a.ledger != nil {
		_ = a.ledger.Close()
	}
	if a.db != nil {
		_ = a.db.Close()
	}
}

func (a *app) rotateGatewayKey() error {
	next := settings.NewID() + settings.NewID()
	if err := a.store.Update(func(s *settings.Settings) error {
		s.GatewayKey = next
		return nil
	}); err != nil {
		return err
	}
	registerSecret(next)
	copyToClipboard(next)
	return nil
}

func (a *app) addProviderFlow() error {
	kind, ok := choose("Provider", []string{"openai", "anthropic", "passy"})
	if !ok {
		return nil
	}
	defaultBase := map[string]string{
		"openai":    "https://api.openai.com/v1",
		"anthropic": "https://api.anthropic.com/v1",
		"passy":     "http://127.0.0.1:3201/v1",
	}[kind]

	base, ok := ask("Base URL", "Where requests are forwarded.", defaultBase, false)
	if !ok {
		return nil
	}
	secret, ok := ask("API key for "+kind, "Stored in the macOS Keychain, never in settings.json.", "", true)
	if !ok {
		return nil
	}
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return errors.New("empty key, nothing stored")
	}

	id := settings.NewID()
	if err := a.keys.Set(id, secret); err != nil {
		return err
	}
	registerSecret(secret)

	provider := settings.Provider{
		ID:          id,
		Name:        kind,
		Kind:        kind,
		BaseURL:     strings.TrimSuffix(strings.TrimSpace(base), "/"),
		KeyID:       id,
		Fingerprint: keys.Fingerprint(secret),
	}
	return a.store.Update(func(s *settings.Settings) error {
		s.Providers = append(s.Providers, provider)
		s.ActiveProvider = id
		return nil
	})
}

func (a *app) setLimitFlow() error {
	cfg := a.store.Snapshot()
	if len(cfg.Providers) == 0 {
		return errors.New("add a provider key first")
	}
	window, ok := ask("Limit window", "5h, 7d, 30d or month.", "5h", false)
	if !ok {
		return nil
	}
	windowSec, err := parseWindow(window)
	if err != nil {
		return err
	}
	capStr, ok := ask("Token cap", fmt.Sprintf("Tokens allowed per %s window.", strings.TrimSpace(window)), "1000000", false)
	if !ok {
		return nil
	}
	capTokens, err := strconv.ParseInt(strings.ReplaceAll(strings.TrimSpace(capStr), ",", ""), 10, 64)
	if err != nil || capTokens <= 0 {
		return errors.New("cap must be a positive number")
	}

	active := cfg.Providers[0]
	if cfg.ActiveProvider != "" {
		for _, p := range cfg.Providers {
			if p.ID == cfg.ActiveProvider {
				active = p
			}
		}
	}

	return a.store.Update(func(s *settings.Settings) error {
		s.Limits = append(s.Limits, settings.Limit{
			ID:        settings.NewID(),
			KeyID:     active.KeyID,
			WindowSec: windowSec,
			CapTokens: capTokens,
			SetAt:     time.Now(),
		})
		return nil
	})
}

// parseWindow turns "5h", "7d", "30d" or "month" into seconds. Zero means a calendar month,
// which is a different thing from 30 days and is what a monthly subscription means.
func parseWindow(s string) (int64, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || s == "month" || s == "monthly" {
		return 0, nil
	}
	if len(s) < 2 {
		return 0, fmt.Errorf("unknown window %q", s)
	}
	n, err := strconv.ParseInt(s[:len(s)-1], 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("unknown window %q", s)
	}
	switch s[len(s)-1] {
	case 'h':
		return n * 3600, nil
	case 'd':
		return n * 86400, nil
	case 'w':
		return n * 7 * 86400, nil
	case 'm':
		return n * 30 * 86400, nil
	default:
		return 0, fmt.Errorf("unknown window %q", s)
	}
}

func (a *app) usageSummary() string {
	cfg := a.store.Snapshot()
	usage := a.ledger.Usage(cfg.Limits)
	if len(usage) == 0 {
		return "No limits set. Recorded requests: " + strconv.Itoa(len(a.ledger.Recent(0)))
	}
	var b strings.Builder
	for _, u := range usage {
		fmt.Fprintf(&b, "%d / %d tokens, resets %s\n",
			u.Used, u.Limit.CapTokens, u.ResetsAt.Format("2 Jan 15:04"))
	}
	return strings.TrimSpace(b.String())
}

// trayIcon draws the status item: a ring with a keyhole, as a template image so macOS
// tints it for light and dark menu bars.
func trayIcon() []byte {
	const size = 44
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	ring := func(cx, cy, r, thickness float64) {
		for y := 0; y < size; y++ {
			for x := 0; x < size; x++ {
				dx := float64(x) + 0.5 - cx
				dy := float64(y) + 0.5 - cy
				d := dx*dx + dy*dy
				inner := (r - thickness) * (r - thickness)
				outer := r * r
				if d <= outer && d >= inner {
					img.Set(x, y, color.NRGBA{0, 0, 0, 255})
				}
			}
		}
	}
	cx, cy := float64(size)/2, float64(size)/2-1
	ring(cx, cy, 11, 3)
	// keyhole stem
	for y := int(cy) + 4; y < int(cy)+13; y++ {
		for x := int(cx) - 1; x <= int(cx)+1; x++ {
			img.Set(x, y, color.NRGBA{0, 0, 0, 255})
		}
	}
	var buf strings.Builder
	w := &stringWriter{b: &buf}
	_ = png.Encode(w, img)
	return []byte(buf.String())
}

type stringWriter struct{ b *strings.Builder }

func (w *stringWriter) Write(p []byte) (int, error) { return w.b.WriteString(string(p)) }

func portOf(addr string) int {
	i := strings.LastIndex(addr, ":")
	if i < 0 {
		return 0
	}
	n, _ := strconv.Atoi(addr[i+1:])
	return n
}

// --- tiny AppleScript dialogs -------------------------------------------------
//
// The app has no settings window: a menu bar utility that needs three fields should ask for
// three fields, not open a dashboard. `osascript` is the shortest path to a native dialog
// and keeps the bundle free of a UI framework.

func escapeAppleScript(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`)
}

func ask(title, message, def string, hidden bool) (string, bool) {
	script := fmt.Sprintf(`display dialog "%s" with title "%s" default answer "%s" buttons {"Cancel", "OK"} default button "OK"`,
		escapeAppleScript(message), escapeAppleScript(title), escapeAppleScript(def))
	if hidden {
		script = fmt.Sprintf(`display dialog "%s" with title "%s" default answer "" with hidden answer buttons {"Cancel", "OK"} default button "OK"`,
			escapeAppleScript(message), escapeAppleScript(title))
	}
	out, err := exec.Command("/usr/bin/osascript", "-e", script).Output()
	if err != nil {
		return "", false // cancelled
	}
	text := string(out)
	const marker = "text returned:"
	i := strings.Index(text, marker)
	if i < 0 {
		return "", false
	}
	return strings.TrimSpace(text[i+len(marker):]), true
}

func choose(title string, options []string) (string, bool) {
	quoted := make([]string, 0, len(options))
	for _, o := range options {
		quoted = append(quoted, `"`+escapeAppleScript(o)+`"`)
	}
	script := fmt.Sprintf(`choose from list {%s} with title "%s" with prompt "Which provider?"`,
		strings.Join(quoted, ", "), escapeAppleScript(title))
	out, err := exec.Command("/usr/bin/osascript", "-e", script).Output()
	if err != nil {
		return "", false
	}
	v := strings.TrimSpace(string(out))
	if v == "false" || v == "" {
		return "", false
	}
	return v, true
}

func confirm(title, message string) bool {
	script := fmt.Sprintf(`display dialog "%s" with title "%s" buttons {"No", "Yes"} default button "No"`,
		escapeAppleScript(message), escapeAppleScript(title))
	out, err := exec.Command("/usr/bin/osascript", "-e", script).Output()
	if err != nil {
		return false
	}
	return strings.Contains(string(out), "button returned:Yes")
}

func notify(title, message string) {
	script := fmt.Sprintf(`display notification "%s" with title "%s"`,
		escapeAppleScript(message), escapeAppleScript(title))
	_ = exec.Command("/usr/bin/osascript", "-e", script).Run()
}

func copyToClipboard(s string) {
	cmd := exec.Command("/usr/bin/pbcopy")
	cmd.Stdin = strings.NewReader(s)
	_ = cmd.Run()
}
