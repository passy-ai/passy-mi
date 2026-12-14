// Command passyd is the headless gateway core: a loopback data plane and a control plane that
// has no web surface at all.
//
// Two listeners, two audiences, two security models:
//
//	127.0.0.1:<port>  the data plane. Serves /v1/* and nothing else — no HTML, no static files,
//	                  no /admin, no /ui. It is an API, and an API that also renders pages is a
//	                  page an attacker can get a person's browser to load.
//	OS socket         the control plane (internal/ipc): an owner-only Unix socket or a named
//	                  pipe ACL'd to the current user. This is where keys are minted, connections
//	                  are configured, logins are started and the panic switch lives.
//
// It is a separate binary from the tray app's proxy on purpose: the app owns the menu bar and
// the panel, this owns credentials and egress, and neither needs the other's bugs.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/mnfst/llm-gateway/internal/auth"
	"github.com/mnfst/llm-gateway/internal/ipc"
	"github.com/mnfst/llm-gateway/internal/provider"
	"github.com/mnfst/llm-gateway/internal/router"
	"github.com/mnfst/llm-gateway/internal/vault"
)

// version is stamped at build time by the packaging script; a daemon that cannot say what it
// is makes "which build is installed" a guessing game.
var version = "dev"

func main() {
	var (
		addr    = flag.String("listen", "127.0.0.1:3210", "data-plane address; loopback only by default")
		dataDir = flag.String("data-dir", "", "directory for the vault and key database (default: the user config directory)")
		show    = flag.Bool("version", false, "print the version and exit")
	)
	flag.Parse()
	if *show {
		fmt.Println(version)
		return
	}

	logger := log.New(os.Stderr, "passyd: ", log.LstdFlags|log.Lmsgprefix)
	if err := run(logger, *addr, *dataDir); err != nil {
		logger.Fatalf("%v", err)
	}
}

func run(logger *log.Logger, addr, dataDir string) error {
	dir := dataDir
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return fmt.Errorf("no config directory: %w", err)
		}
		dir = filepath.Join(base, vault.DefaultService)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	// The vault decides where credentials live; the key database holds hashes, which are not
	// secrets but are still owner-only, for the same reason a password file is.
	store, err := vault.Open(vault.Options{
		Mode:       vault.Mode(os.Getenv("VAULT_MODE")),
		Dir:        dir,
		Passphrase: os.Getenv("VAULT_PASSPHRASE"),
		Warn:       logger.Printf,
	})
	if err != nil {
		return err
	}
	keys, err := auth.Open(filepath.Join(dir, "keys.db"))
	if err != nil {
		return err
	}
	defer keys.Close()

	registry, err := provider.LoadRegistry(store)
	if err != nil {
		return err
	}
	refresher := provider.NewRefresher(store)
	table, err := loadRoutes(store)
	if err != nil {
		return err
	}
	gate := auth.NewGate(logger)

	core := &Core{
		Dir:       dir,
		Vault:     store,
		Keys:      keys,
		Providers: registry,
		Refresher: refresher,
		Table:     table,
		Gate:      gate,
		Started:   time.Now(),
		Version:   version,
		Logger:    logger,
	}
	core.Dispatcher = router.NewDispatcher(table, registry, refresher)

	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("data plane: %w", err)
	}
	core.DataAddr = listener.Addr().String()
	if host, _, _ := net.SplitHostPort(addr); !isLoopback(host) {
		// Binding beyond loopback is allowed because a container or a VM needs it, but it is
		// never quiet: this process holds every provider credential on the machine.
		logger.Printf("WARNING: the data plane is bound to %s, not loopback — anyone who can reach this port can spend your plans", addr)
	}

	api := &API{Core: core, Server: &http.Server{
		Handler:           gate.Wrap(keys, core.routes()),
		ReadHeaderTimeout: 15 * time.Second,
		// No write timeout: a streamed completion is a long-lived response by design.
		IdleTimeout: 120 * time.Second,
	}}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	control := ipc.NewServer(logger)
	core.register(control)
	go func() {
		if err := api.Server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Printf("data plane stopped: %v", err)
			stop()
		}
	}()

	logger.Printf("data plane on http://%s (v1 only), control plane on %s, vault mode %s", listener.Addr(), ipc.Address(), vault.ModeOf(store))

	controlErr := make(chan error, 1)
	go func() { controlErr <- control.Run(ctx) }()

	select {
	case <-ctx.Done():
	case err := <-controlErr:
		if err != nil {
			logger.Printf("control plane stopped: %v", err)
		}
		stop()
	}

	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = api.Server.Shutdown(shutdown)
	logger.Printf("stopped")
	return nil
}

func isLoopback(host string) bool {
	if host == "" || host == "localhost" {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// routes is the data plane: /v1/* only, JSON only, and a 404 that is JSON too — because a
// browser that finds this port should learn nothing about what is behind it.
func (c *Core) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", c.models)
	mux.HandleFunc("/v1/chat/completions", c.infer)
	mux.HandleFunc("/v1/messages", c.infer)
	mux.HandleFunc("/v1/responses", c.infer)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error": map[string]any{
				"message": "this gateway serves /v1 only; there is no web UI and no admin route on this port",
				"type":    "invalid_request_error",
				"code":    "not_found",
			},
		})
	})
	return mux
}

// loadRoutes reads the persisted alias chains.
func loadRoutes(store vault.SecretStore) (*router.Table, error) {
	table := router.NewTable()
	raw, err := store.Get("routes")
	if err != nil {
		if errors.Is(err, vault.ErrNotFound) {
			return table, nil
		}
		return nil, err
	}
	var routes []router.Route
	if err := json.Unmarshal(raw, &routes); err != nil {
		return nil, fmt.Errorf("routes: %w", err)
	}
	for _, route := range routes {
		if err := table.Set(route); err != nil {
			return nil, err
		}
	}
	return table, nil
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
