package auth

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Policy is what one key may do. The zero value is "anything, with no cap", which is what a
// key made for a local tool should be; every limit is something a person chose to set.
type Policy struct {
	// Models is an allowlist of model ids or aliases. Empty means every model the router
	// knows, because listing everything to mean "everything" is how allowlists rot.
	Models []string `json:"models,omitempty"`
	// SpendCapUSD is the hard dollar ceiling, for providers that bill per token.
	SpendCapUSD float64 `json:"spend_cap_usd,omitempty"`
	// Requests and Tokens are the subscription-shaped limits: a count per window rather than
	// a price, because a plan is spent in requests, not dollars.
	Requests int64 `json:"requests,omitempty"`
	Tokens   int64 `json:"tokens,omitempty"`
	// WindowSeconds bounds Requests, Tokens and SpendCapUSD. Zero means "since the key was
	// made", which is what a one-off script wants and what a monthly cap does not.
	WindowSeconds int64 `json:"window_seconds,omitempty"`
}

// Window is the policy's horizon.
func (p Policy) Window() time.Duration { return time.Duration(p.WindowSeconds) * time.Second }

// AllowsModel reports whether the model (or its alias) is inside the allowlist.
func (p Policy) AllowsModel(model string) bool {
	if len(p.Models) == 0 {
		return true
	}
	return slices.Contains(p.Models, model)
}

// Key is a stored virtual key. The hash is deliberately absent: nothing outside this package
// can read it, and nothing needs to.
type Key struct {
	ID        string
	Lookup    string
	Name      string
	Policy    Policy
	CreatedAt time.Time
	Disabled  bool
}

// Usage is what one key has spent inside its policy window.
type Usage struct {
	Cost     float64
	Requests int64
	Tokens   int64
}

// Store is the key table and its usage ledger, in SQLite.
//
// It is a file rather than memory because a virtual key outlives the daemon: the tray app shows
// the same keys after a restart, and a key revoked while the daemon was down stays revoked.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// Open opens (and on first use creates) the key database.
func Open(path string) (*Store, error) {
	if path == "" {
		return nil, errors.New("auth: empty database path")
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("auth: create %s: %w", dir, err)
		}
	}
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("auth: open %s: %w", path, err)
	}
	// One writer is the honest concurrency model for SQLite, and it removes the "database is
	// locked" class of failure from the proxy's hot path entirely.
	db.SetMaxOpenConns(1)
	store := &Store{db: db, now: time.Now}
	if err := store.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

// Close releases the database.
func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) migrate() error {
	const schema = `
CREATE TABLE IF NOT EXISTS keys (
	id          TEXT PRIMARY KEY,
	lookup      TEXT NOT NULL UNIQUE,
	hash        BLOB NOT NULL,
	name        TEXT NOT NULL,
	policy      TEXT NOT NULL,
	created_at  INTEGER NOT NULL,
	disabled    INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS usage (
	key_id   TEXT NOT NULL,
	at       INTEGER NOT NULL,
	cost     REAL NOT NULL DEFAULT 0,
	requests INTEGER NOT NULL DEFAULT 1,
	tokens   INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS usage_window ON usage(key_id, at);
`
	_, err := s.db.Exec(schema)
	if err != nil {
		return fmt.Errorf("auth: schema: %w", err)
	}
	return nil
}

// Create mints a key and returns its plaintext once. The database only ever receives the hash.
func (s *Store) Create(name string, policy Policy) (string, Key, error) {
	if strings.TrimSpace(name) == "" {
		return "", Key{}, errors.New("auth: a key needs a name")
	}
	token, hash, err := NewToken()
	if err != nil {
		return "", Key{}, err
	}
	encoded, err := json.Marshal(policy)
	if err != nil {
		return "", Key{}, err
	}
	created := s.now().UTC()
	id := token.Lookup
	_, err = s.db.Exec(
		`INSERT INTO keys (id, lookup, hash, name, policy, created_at, disabled) VALUES (?, ?, ?, ?, ?, ?, 0)`,
		id, token.Lookup, hash, strings.TrimSpace(name), string(encoded), created.Unix(),
	)
	if err != nil {
		return "", Key{}, fmt.Errorf("auth: create key: %w", err)
	}
	return token.Raw, Key{
		ID:        id,
		Lookup:    token.Lookup,
		Name:      strings.TrimSpace(name),
		Policy:    policy,
		CreatedAt: created,
	}, nil
}

// Verify is the whole authentication step: parse, look up by the public half, and compare the
// hash of the whole token in constant time.
//
// A key that does not exist is compared against a fixed zero hash before returning, so the
// failure costs the same as a wrong secret. That is not paranoia about the hash — it is that a
// fast "no such key" path tells an attacker which half of a guessed key to work on.
func (s *Store) Verify(raw string) (Key, error) {
	token, err := ParseToken(raw)
	if err != nil {
		return Key{}, err
	}

	var (
		key      Key
		hash     []byte
		policy   string
		created  int64
		disabled int
	)
	row := s.db.QueryRow(
		`SELECT id, lookup, hash, name, policy, created_at, disabled FROM keys WHERE lookup = ?`,
		token.Lookup,
	)
	switch err := row.Scan(&key.ID, &key.Lookup, &hash, &key.Name, &policy, &created, &disabled); {
	case errors.Is(err, sql.ErrNoRows):
		Matches(token.Raw, make([]byte, 32))
		return Key{}, ErrNotFound
	case err != nil:
		return Key{}, fmt.Errorf("auth: verify: %w", err)
	}

	if !Matches(token.Raw, hash) {
		return Key{}, ErrNotFound
	}
	if disabled == 1 {
		return Key{}, ErrNotFound
	}
	if err := json.Unmarshal([]byte(policy), &key.Policy); err != nil {
		return Key{}, fmt.Errorf("auth: key %s has an unreadable policy: %w", key.Lookup, err)
	}
	key.CreatedAt = time.Unix(created, 0).UTC()
	return key, nil
}

// List returns every key, newest last, without hashes.
func (s *Store) List() ([]Key, error) {
	rows, err := s.db.Query(`SELECT id, lookup, name, policy, created_at, disabled FROM keys ORDER BY created_at`)
	if err != nil {
		return nil, fmt.Errorf("auth: list keys: %w", err)
	}
	defer rows.Close()

	var keys []Key
	for rows.Next() {
		var (
			key      Key
			policy   string
			created  int64
			disabled int
		)
		if err := rows.Scan(&key.ID, &key.Lookup, &key.Name, &policy, &created, &disabled); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(policy), &key.Policy); err != nil {
			return nil, fmt.Errorf("auth: key %s has an unreadable policy: %w", key.Lookup, err)
		}
		key.CreatedAt = time.Unix(created, 0).UTC()
		key.Disabled = disabled == 1
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

// Revoke deletes a key and its usage history. Deleting is idempotent: the caller's intent
// (this key is gone) is satisfied either way.
func (s *Store) Revoke(lookup string) error {
	if _, err := s.db.Exec(`DELETE FROM keys WHERE lookup = ?`, lookup); err != nil {
		return fmt.Errorf("auth: revoke: %w", err)
	}
	if _, err := s.db.Exec(`DELETE FROM usage WHERE key_id = ?`, lookup); err != nil {
		return fmt.Errorf("auth: revoke usage: %w", err)
	}
	return nil
}

// SetDisabled turns a key off without deleting it, so its history and its policy survive.
func (s *Store) SetDisabled(lookup string, disabled bool) error {
	flag := 0
	if disabled {
		flag = 1
	}
	_, err := s.db.Exec(`UPDATE keys SET disabled = ? WHERE lookup = ?`, flag, lookup)
	if err != nil {
		return fmt.Errorf("auth: disable: %w", err)
	}
	return nil
}

// Usage reports what a key has spent inside its window.
func (s *Store) Usage(lookup string) (Usage, error) {
	key, err := s.key(lookup)
	if err != nil {
		return Usage{}, err
	}
	return s.usageFor(key)
}

func (s *Store) usageFor(key Key) (Usage, error) {
	query := `SELECT COALESCE(SUM(cost),0), COALESCE(SUM(requests),0), COALESCE(SUM(tokens),0) FROM usage WHERE key_id = ?`
	args := []any{key.Lookup}
	if window := key.Policy.Window(); window > 0 {
		query += ` AND at >= ?`
		args = append(args, s.now().Add(-window).Unix())
	}
	var usage Usage
	if err := s.db.QueryRow(query, args...).Scan(&usage.Cost, &usage.Requests, &usage.Tokens); err != nil {
		return Usage{}, fmt.Errorf("auth: usage: %w", err)
	}
	return usage, nil
}

func (s *Store) key(lookup string) (Key, error) {
	var (
		key      Key
		policy   string
		created  int64
		disabled int
	)
	row := s.db.QueryRow(`SELECT id, lookup, name, policy, created_at, disabled FROM keys WHERE lookup = ?`, lookup)
	if err := row.Scan(&key.ID, &key.Lookup, &key.Name, &policy, &created, &disabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Key{}, ErrNotFound
		}
		return Key{}, err
	}
	if err := json.Unmarshal([]byte(policy), &key.Policy); err != nil {
		return Key{}, err
	}
	key.CreatedAt = time.Unix(created, 0).UTC()
	key.Disabled = disabled == 1
	return key, nil
}

// Admit is the pre-flight check: the model is allowed, and the key has room for one more
// request. It runs before the upstream is contacted, so a spent key costs nothing upstream.
func (s *Store) Admit(key Key, model string) error {
	if !key.Policy.AllowsModel(model) {
		return fmt.Errorf("%w: %q", ErrModelNotAllowed, model)
	}
	usage, err := s.usageFor(key)
	if err != nil {
		return err
	}
	policy := key.Policy
	if policy.SpendCapUSD > 0 && usage.Cost >= policy.SpendCapUSD {
		return fmt.Errorf("%w: $%.2f of $%.2f", ErrBudgetExhausted, usage.Cost, policy.SpendCapUSD)
	}
	if policy.Requests > 0 && usage.Requests >= policy.Requests {
		return fmt.Errorf("%w: %d of %d requests", ErrBudgetExhausted, usage.Requests, policy.Requests)
	}
	if policy.Tokens > 0 && usage.Tokens >= policy.Tokens {
		return fmt.Errorf("%w: %d of %d tokens", ErrBudgetExhausted, usage.Tokens, policy.Tokens)
	}
	return nil
}

// Charge records what a served request actually cost.
func (s *Store) Charge(lookup string, cost float64, tokens int64) error {
	_, err := s.db.Exec(
		`INSERT INTO usage (key_id, at, cost, requests, tokens) VALUES (?, ?, ?, 1, ?)`,
		lookup, s.now().Unix(), cost, tokens,
	)
	if err != nil {
		return fmt.Errorf("auth: charge: %w", err)
	}
	return nil
}
