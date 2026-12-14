//go:build darwin || linux

package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// withSocket puts the control plane in a temp directory, so the tests never touch the
// developer's real socket.
func withSocket(t *testing.T) string {
	t.Helper()
	// A socket path is capped near 100 bytes, and t.TempDir() under TMPDIR is already long
	// enough to exceed it on macOS, so the control plane goes somewhere short.
	dir, err := os.MkdirTemp("/tmp", "ipc")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	previousRuntime, previousConfig := userRuntimeDir, userConfigDir
	userRuntimeDir = func() (string, error) { return dir, nil }
	userConfigDir = func() (string, error) { return dir, nil }
	t.Cleanup(func() {
		userRuntimeDir = previousRuntime
		userConfigDir = previousConfig
	})
	return Address()
}

// start runs a server with one echo command and returns a client connected to it.
func start(t *testing.T, register func(*Server)) *Client {
	t.Helper()
	path := withSocket(t)
	server := NewServer(log.New(io.Discard, "", 0))
	if register != nil {
		register(server)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	for {
		client, err := Dial(ctx)
		if err == nil {
			t.Cleanup(func() {
				cancel()
				_ = client.Close()
				select {
				case <-done:
				case <-time.After(2 * time.Second):
					t.Errorf("the server did not stop after cancel")
				}
			})
			return client
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("the control plane never came up at %s: %v", path, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Criterion: a call round-trips JSON, and the reply is decoded into the caller's type.
func TestCallRoundTrip(t *testing.T) {
	client := start(t, func(s *Server) {
		s.Handle("status", func(ctx context.Context, args json.RawMessage) (any, error) {
			return map[string]any{"version": "1.2.3", "paused": false, "mode": "keyring"}, nil
		})
		s.Handle("keys.create", func(ctx context.Context, args json.RawMessage) (any, error) {
			var in struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, err
			}
			if in.Name == "" {
				return nil, errors.New("a key needs a name")
			}
			return map[string]string{"token": "vk-12345678-" + strings.Repeat("A", 32), "name": in.Name}, nil
		})
	})

	var status struct {
		Version string `json:"version"`
		Mode    string `json:"mode"`
	}
	if err := client.Do(context.Background(), "status", nil, &status); err != nil {
		t.Fatalf("status: %v", err)
	}
	if status.Version != "1.2.3" || status.Mode != "keyring" {
		t.Fatalf("status = %+v", status)
	}

	var created struct {
		Token string `json:"token"`
	}
	if err := client.Do(context.Background(), "keys.create", map[string]string{"name": "laptop"}, &created); err != nil {
		t.Fatalf("create: %v", err)
	}
	if !strings.HasPrefix(created.Token, "vk-") {
		t.Fatalf("created = %+v", created)
	}
}

// Criterion: a handler's refusal is a reply with the reason, not a dropped connection.
func TestHandlerErrorAndUnknownCommand(t *testing.T) {
	client := start(t, func(s *Server) {
		s.Handle("fail", func(ctx context.Context, args json.RawMessage) (any, error) {
			return nil, errors.New("the vault is locked")
		})
	})

	if err := client.Do(context.Background(), "fail", nil, nil); err == nil || !strings.Contains(err.Error(), "vault is locked") {
		t.Fatalf("err = %v", err)
	}
	if err := client.Do(context.Background(), "nope", nil, nil); err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("unknown command err = %v", err)
	}
	// The connection survives both, which matters because the tray app reuses it.
	if err := client.Do(context.Background(), "nope", nil, nil); err == nil {
		t.Fatal("the connection died on the first error")
	}
}

// Criterion: the socket is owner-only and its directory is private from creation.
func TestSocketIsOwnerOnly(t *testing.T) {
	path := withSocket(t)
	server := NewServer(log.New(io.Discard, "", 0))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go server.Run(ctx)

	deadline := time.Now().Add(3 * time.Second)
	for {
		info, err := os.Stat(path)
		if err == nil {
			if got := info.Mode().Perm(); got != 0o600 {
				t.Fatalf("socket mode = %04o, want 0600", got)
			}
			dirInfo, err := os.Stat(filepath.Dir(path))
			if err != nil {
				t.Fatal(err)
			}
			if got := dirInfo.Mode().Perm(); got != 0o700 {
				t.Fatalf("socket directory mode = %04o, want 0700", got)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("socket never appeared: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Criterion: a file left by a crashed daemon is replaced, while a live one is respected — the
// difference between "restart worked" and "two daemons fight over one panel".
func TestStaleSocketIsReplacedButALiveOneIsNot(t *testing.T) {
	path := withSocket(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	// A plain file with no listener is exactly what a daemon killed with SIGKILL leaves.
	if err := os.WriteFile(path, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := Listen()
	if err != nil {
		t.Fatalf("a stale socket was not replaced: %v", err)
	}

	if _, err := Listen(); err == nil || !strings.Contains(err.Error(), "already listening") {
		_ = first.Close()
		t.Fatalf("a second listener was created over a live one: %v", err)
	}

	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("closing the listener left the socket file behind: %v", err)
	}
}

// Criterion: a client that talks first without a newline-terminated reply is bounded, and a
// message past the cap is refused rather than buffered without limit.
func TestOversizedMessageIsRefused(t *testing.T) {
	path := withSocket(t)
	server := NewServer(log.New(io.Discard, "", 0))
	server.MaxLine = 64
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go server.Run(ctx)

	deadline := time.Now().Add(3 * time.Second)
	var conn net.Conn
	for {
		var err error
		conn, err = net.Dial("unix", path)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no socket: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	defer conn.Close()

	huge := strings.Repeat("x", 200) + "\n"
	if _, err := conn.Write([]byte(huge)); err != nil {
		t.Fatal(err)
	}
	// The server closes the connection instead of answering; reading returns EOF rather than a
	// reply, which is the visible half of the cap.
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 16)
	if _, err := conn.Read(buf); err == nil {
		t.Fatal("an oversized message was answered")
	}
}

// Criterion: many calls in a row on one connection stay ordered, which is what the menu
// depends on when it creates a key and then lists them.
func TestSequentialCallsStayOrdered(t *testing.T) {
	var mu sync.Mutex
	var seen []int
	client := start(t, func(s *Server) {
		s.Handle("count", func(ctx context.Context, args json.RawMessage) (any, error) {
			var in struct {
				N int `json:"n"`
			}
			_ = json.Unmarshal(args, &in)
			mu.Lock()
			seen = append(seen, in.N)
			mu.Unlock()
			return in, nil
		})
	})

	for i := 0; i < 25; i++ {
		var out struct {
			N int `json:"n"`
		}
		if err := client.Do(context.Background(), "count", map[string]int{"n": i}, &out); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
		if out.N != i {
			t.Fatalf("call %d answered %d", i, out.N)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 25 {
		t.Fatalf("server saw %d calls", len(seen))
	}
	for i, n := range seen {
		if n != i {
			t.Fatalf("calls arrived out of order: %v", seen)
		}
	}
}

// Criterion: nothing listening is ErrNoDaemon, so the app can start the daemon instead of
// reporting a failure.
func TestNoDaemon(t *testing.T) {
	withSocket(t)
	if Available(context.Background()) {
		t.Fatal("Available reported a daemon that is not there")
	}
	if _, err := Dial(context.Background()); !errors.Is(err, ErrNoDaemon) {
		t.Fatalf("Dial = %v, want ErrNoDaemon", err)
	}
}
