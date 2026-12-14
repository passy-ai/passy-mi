//go:build darwin || linux

package ipc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"
)

// socketName is short on purpose: a Unix socket path is limited to about 100 bytes on macOS,
// and os.UserConfigDir() on that platform is already 60 of them.
const socketName = "admin.sock"

// maxSocketPath is the usable length of sun_path (104 on macOS). A longer path fails at bind
// with "invalid argument", which says nothing about the cause, so it is checked here instead.
const maxSocketPath = 100

// dirName groups this daemon's control-plane files.
const dirName = "passycore"

// Address is where the control plane lives.
//
// The runtime directory is preferred over the config directory: on Linux XDG_RUNTIME_DIR is a
// tmpfs the system clears on logout, and on macOS TMPDIR is per-user and already short, which
// matters because a Unix socket path cannot exceed about 100 bytes and the config path is
// already 60 of them.
//
// Both are variables so a test can put the control plane in a temp directory instead of the
// developer's real one.
var userRuntimeDir = runtimeDir
var userConfigDir = os.UserConfigDir

// runtimeDir returns the per-user runtime directory for this platform, or an empty string when
// there is none, so the caller can fall back.
func runtimeDir() (string, error) {
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		return dir, nil
	}
	if dir := os.Getenv("TMPDIR"); dir != "" {
		return dir, nil
	}
	return "", errors.New("ipc: no runtime directory")
}

// Address returns the socket path this daemon uses.
func Address() string {
	dir, err := userRuntimeDir()
	if err != nil || dir == "" {
		dir, err = userConfigDir()
		if err != nil || dir == "" {
			dir = os.TempDir()
		}
	}
	return filepath.Join(dir, dirName, socketName)
}

// Listen creates the control-plane socket, owner-only, replacing a stale one.
//
// The permission is applied with a umask-safe chmod *after* bind because the umask of a
// launchd login item is not something this program controls, and a socket that is briefly
// group-writable is a window someone else's process can connect through.
func Listen() (net.Listener, error) {
	path := Address()
	if len(path) >= maxSocketPath {
		return nil, fmt.Errorf("ipc: socket path %q is %d bytes, the limit is %d; point VAULT_DIR or TMPDIR somewhere shorter", path, len(path), maxSocketPath)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("ipc: create %s: %w", dir, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("ipc: tighten %s: %w", dir, err)
	}

	if err := clearStale(path); err != nil {
		return nil, err
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("ipc: listen %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("ipc: socket permissions: %w", err)
	}
	return &unlinkListener{Listener: listener, path: path}, nil
}

// clearStale removes a socket file nobody is listening on.
//
// The distinction matters: a file that refuses connections is a crashed daemon's leavings and
// must go, while a file that answers means another instance is running and starting a second
// one would give the person two daemons fighting over one panel.
func clearStale(path string) error {
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	conn, err := net.DialTimeout("unix", path, 300*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		return fmt.Errorf("ipc: another instance is already listening on %s", path)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("ipc: remove stale socket %s: %w", path, err)
	}
	return nil
}

// unlinkListener removes the socket file when the listener closes, so the next start does not
// have to guess whether the file is stale.
type unlinkListener struct {
	net.Listener
	path string
}

func (l *unlinkListener) Close() error {
	err := l.Listener.Close()
	_ = os.Remove(l.path)
	return err
}

// dial connects to the control-plane socket.
func dial(ctx context.Context) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", Address())
}
