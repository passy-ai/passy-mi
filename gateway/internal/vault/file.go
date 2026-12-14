package vault

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Permissions are part of the security model, not a style preference, so they are asserted in
// one place: every file this package writes is 0600 and every directory it creates is 0700.

const (
	privateFileMode os.FileMode = 0o600
	privateDirMode  os.FileMode = 0o700
)

// ensurePrivateDir creates dir if needed and re-tightens it if it was widened.
func ensurePrivateDir(dir string) error {
	if dir == "" {
		return errors.New("vault: empty directory")
	}
	if err := os.MkdirAll(dir, privateDirMode); err != nil {
		return fmt.Errorf("vault: create %s: %w", dir, err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("vault: %s is not a directory", dir)
	}
	if info.Mode().Perm() != privateDirMode {
		if err := os.Chmod(dir, privateDirMode); err != nil {
			return fmt.Errorf("vault: tighten %s: %w", dir, err)
		}
	}
	return nil
}

// enforcePrivate checks a file that already exists and narrows it if a copy, restore or editor
// left it readable. A failure here is fatal: continuing would mean reading secrets that any
// other user on the machine could have read first.
func enforcePrivate(path string, mode Mode) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("vault: stat %s: %w", filepath.Base(path), err)
	}
	if info.Mode().Perm() == privateFileMode {
		return nil
	}
	if err := os.Chmod(path, privateFileMode); err != nil {
		return fmt.Errorf("vault: %s is mode %04o and could not be narrowed to 0600: %w",
			filepath.Base(path), info.Mode().Perm(), err)
	}
	return nil
}

// writePrivate replaces path with data atomically.
//
// The temporary file is created with 0600 in the destination directory and then renamed, so at
// no point does the payload exist under a name another process can open, and a crash mid-write
// leaves the previous vault intact rather than a truncated one.
func writePrivate(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp*")
	if err != nil {
		return fmt.Errorf("vault: create temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(privateFileMode); err != nil {
		cleanup()
		return fmt.Errorf("vault: chmod temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return fmt.Errorf("vault: write %s: %w", filepath.Base(path), err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("vault: sync %s: %w", filepath.Base(path), err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("vault: close %s: %w", filepath.Base(path), err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("vault: replace %s: %w", filepath.Base(path), err)
	}
	// The rename is durable only once the directory entry is: without this a power loss can
	// leave the old name pointing at nothing.
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
