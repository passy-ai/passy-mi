package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/mnfst/llm-gateway/internal/auth"
	"github.com/mnfst/llm-gateway/internal/ipc"
	"github.com/mnfst/llm-gateway/internal/provider"
	"github.com/mnfst/llm-gateway/internal/router"
	"github.com/mnfst/llm-gateway/internal/vault"
)

// register wires the control plane. Every mutation goes through here, which is what makes "the
// only way to change this daemon" true rather than aspirational.
func (c *Core) register(control *ipc.Server) {
	control.Handle("status", c.status)
	control.Handle("pause", c.pause)
	control.Handle("resume", c.resume)

	control.Handle("keys.list", c.listKeys)
	control.Handle("keys.create", c.createKey)
	control.Handle("keys.revoke", c.revokeKey)
	control.Handle("keys.disable", c.disableKey)

	control.Handle("providers.list", c.listProviders)
	control.Handle("providers.put", c.putProvider)
	control.Handle("providers.delete", c.deleteProvider)
	control.Handle("providers.credential", c.putCredential)

	control.Handle("login.start", c.startLogin)
	control.Handle("login.finish", c.finishLogin)
	control.Handle("login.device", c.startDeviceLogin)
	control.Handle("login.poll", c.pollDeviceLogin)

	control.Handle("routes.list", c.listRoutes)
	control.Handle("routes.put", c.putRoute)
	control.Handle("routes.delete", c.deleteRoute)

	control.Handle("models", c.listModels)
}

// Status is what the panel shows at the top: which mode credentials are in, whether traffic is
// paused, and how many of each thing exists.
type Status struct {
	Version   string    `json:"version"`
	Mode      string    `json:"vault_mode"`
	Paused    bool      `json:"paused"`
	DataPlane string    `json:"data_plane"`
	Providers int       `json:"providers"`
	Keys      int       `json:"keys"`
	Started   time.Time `json:"started"`
	Uptime    string    `json:"uptime"`
}

func (c *Core) status(context.Context, json.RawMessage) (any, error) {
	keys, err := c.Keys.List()
	if err != nil {
		return nil, err
	}
	return Status{
		Version:   c.Version,
		Mode:      string(modeName(c)),
		Paused:    c.Gate.Paused(),
		DataPlane: c.DataAddr,
		Providers: len(c.Providers.List()),
		Keys:      len(keys),
		Started:   c.Started,
		Uptime:    time.Since(c.Started).Round(time.Second).String(),
	}, nil
}

func modeName(c *Core) string {
	return string(vault.ModeOf(c.Vault))
}

func (c *Core) pause(context.Context, json.RawMessage) (any, error) {
	c.Gate.Pause()
	return map[string]bool{"paused": true}, nil
}

func (c *Core) resume(context.Context, json.RawMessage) (any, error) {
	c.Gate.Resume()
	return map[string]bool{"paused": false}, nil
}

// KeyView is a key without its hash — which is also without anything the caller cannot already
// infer, since the lookup half is in the token.
type KeyView struct {
	Lookup    string      `json:"lookup"`
	Name      string      `json:"name"`
	Policy    auth.Policy `json:"policy"`
	CreatedAt time.Time   `json:"created_at"`
	Disabled  bool        `json:"disabled"`
}

func (c *Core) listKeys(context.Context, json.RawMessage) (any, error) {
	keys, err := c.Keys.List()
	if err != nil {
		return nil, err
	}
	out := make([]KeyView, 0, len(keys))
	for _, key := range keys {
		out = append(out, KeyView{
			Lookup: key.Lookup, Name: key.Name, Policy: key.Policy,
			CreatedAt: key.CreatedAt, Disabled: key.Disabled,
		})
	}
	return out, nil
}

type createKeyArgs struct {
	Name   string      `json:"name"`
	Policy auth.Policy `json:"policy"`
}

// CreatedKey is the one time the plaintext token is available. It is returned here, on the
// control plane, and never written anywhere: a key that can be shown twice is a key stored in
// the clear somewhere.
type CreatedKey struct {
	Token  string      `json:"token"`
	Lookup string      `json:"lookup"`
	Name   string      `json:"name"`
	Policy auth.Policy `json:"policy"`
}

func (c *Core) createKey(_ context.Context, args json.RawMessage) (any, error) {
	var in createKeyArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	token, key, err := c.Keys.Create(in.Name, in.Policy)
	if err != nil {
		return nil, err
	}
	return CreatedKey{Token: token, Lookup: key.Lookup, Name: key.Name, Policy: key.Policy}, nil
}

func (c *Core) revokeKey(_ context.Context, args json.RawMessage) (any, error) {
	var in struct {
		Lookup string `json:"lookup"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	if err := c.Keys.Revoke(in.Lookup); err != nil {
		return nil, err
	}
	return map[string]string{"revoked": in.Lookup}, nil
}

func (c *Core) disableKey(_ context.Context, args json.RawMessage) (any, error) {
	var in struct {
		Lookup   string `json:"lookup"`
		Disabled bool   `json:"disabled"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	if err := c.Keys.SetDisabled(in.Lookup, in.Disabled); err != nil {
		return nil, err
	}
	return map[string]any{"lookup": in.Lookup, "disabled": in.Disabled}, nil
}

func (c *Core) listProviders(context.Context, json.RawMessage) (any, error) {
	return c.Providers.List(), nil
}

// putProvider stores a connection. A caller may not set Secret to a value that is itself a
// credential: Secret names the vault entry, and the value goes through providers.credential.
func (c *Core) putProvider(_ context.Context, args json.RawMessage) (any, error) {
	var p provider.Provider
	if err := json.Unmarshal(args, &p); err != nil {
		return nil, err
	}
	if p.Secret == "" {
		p.Secret = "provider/" + p.ID + "/credential"
	}
	if err := c.Providers.Put(p); err != nil {
		return nil, err
	}
	c.Refresher.Forget(p.ID)
	return p, nil
}

func (c *Core) deleteProvider(_ context.Context, args json.RawMessage) (any, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	p, err := c.Providers.Get(in.ID)
	if err == nil {
		// A deleted connection must not leave its credential behind: the vault entry is the
		// thing that would still work if somebody recreated the id.
		if p.Secret != "" {
			_ = c.Vault.Delete(p.Secret)
		}
	}
	if err := c.Providers.Delete(in.ID); err != nil {
		return nil, err
	}
	c.Refresher.Forget(in.ID)
	return map[string]string{"deleted": in.ID}, nil
}

func (c *Core) putCredential(_ context.Context, args json.RawMessage) (any, error) {
	var in struct {
		ID    string `json:"id"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	p, err := c.Providers.Get(in.ID)
	if err != nil {
		return nil, err
	}
	if err := c.Refresher.PutSecret(p, in.Value); err != nil {
		return nil, err
	}
	// Report the name and the length only. Echoing the credential back would put it in the
	// caller's log, and a log line with a key in it is how keys escape.
	return map[string]any{"id": p.ID, "stored": true, "length": len(in.Value)}, nil
}

// login.start returns the URL to open in the system browser and a session the caller passes
// back with the code. The verifier stays here.
func (c *Core) startLogin(_ context.Context, args json.RawMessage) (any, error) {
	p, err := c.oauthProvider(args)
	if err != nil {
		return nil, err
	}
	session, err := provider.StartPKCE(*p.OAuth, "")
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": p.ID, "session": session, "url": session.URL}, nil
}

func (c *Core) finishLogin(ctx context.Context, args json.RawMessage) (any, error) {
	var in struct {
		ID      string                `json:"id"`
		Session provider.LoginSession `json:"session"`
		Code    string                `json:"code"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	p, err := c.Providers.Get(in.ID)
	if err != nil {
		return nil, err
	}
	if p.OAuth == nil {
		return nil, fmt.Errorf("%w: %q has no login flow", provider.ErrInvalid, p.ID)
	}
	credentials, err := provider.Exchange(ctx, nil, *p.OAuth, in.Session, in.Code)
	if err != nil {
		return nil, err
	}
	if err := c.Refresher.Store(p, credentials); err != nil {
		return nil, err
	}
	return c.recordLogin(p, credentials)
}

func (c *Core) startDeviceLogin(ctx context.Context, args json.RawMessage) (any, error) {
	p, err := c.oauthProvider(args)
	if err != nil {
		return nil, err
	}
	session, err := provider.StartDevice(ctx, nil, *p.OAuth)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": p.ID, "session": session, "url": session.URL}, nil
}

func (c *Core) pollDeviceLogin(ctx context.Context, args json.RawMessage) (any, error) {
	var in struct {
		ID      string                `json:"id"`
		Session provider.LoginSession `json:"session"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	p, err := c.Providers.Get(in.ID)
	if err != nil {
		return nil, err
	}
	if p.OAuth == nil {
		return nil, fmt.Errorf("%w: %q has no login flow", provider.ErrInvalid, p.ID)
	}
	credentials, err := provider.PollDevice(ctx, nil, *p.OAuth, in.Session)
	if err != nil {
		if errors.Is(err, provider.ErrPending) {
			// Pending is a successful answer: the caller polls again.
			return map[string]any{"pending": true}, nil
		}
		return nil, err
	}
	if err := c.Refresher.Store(p, credentials); err != nil {
		return nil, err
	}
	return c.recordLogin(p, credentials)
}

// recordLogin stores the account name for display and answers without the tokens.
func (c *Core) recordLogin(p provider.Provider, credentials provider.Credentials) (any, error) {
	if credentials.Account != "" && credentials.Account != p.Account {
		p.Account = credentials.Account
		if err := c.Providers.Put(p); err != nil {
			return nil, err
		}
	}
	return map[string]any{
		"id":         p.ID,
		"account":    p.Account,
		"expires_at": credentials.ExpiresAt,
		"connected":  true,
	}, nil
}

func (c *Core) oauthProvider(args json.RawMessage) (provider.Provider, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return provider.Provider{}, err
	}
	p, err := c.Providers.Get(in.ID)
	if err != nil {
		return provider.Provider{}, err
	}
	if p.OAuth == nil {
		return provider.Provider{}, fmt.Errorf("%w: %q has no login flow", provider.ErrInvalid, p.ID)
	}
	return p, nil
}

func (c *Core) listRoutes(context.Context, json.RawMessage) (any, error) {
	return c.Table.Routes(), nil
}

func (c *Core) putRoute(_ context.Context, args json.RawMessage) (any, error) {
	var route router.Route
	if err := json.Unmarshal(args, &route); err != nil {
		return nil, err
	}
	if err := c.Table.Set(route); err != nil {
		return nil, err
	}
	if err := c.persistRoutes(); err != nil {
		return nil, err
	}
	return route, nil
}

func (c *Core) deleteRoute(_ context.Context, args json.RawMessage) (any, error) {
	var in struct {
		Alias string `json:"alias"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	c.Table.Delete(in.Alias)
	return map[string]string{"deleted": in.Alias}, c.persistRoutes()
}

func (c *Core) persistRoutes() error {
	encoded, err := json.Marshal(c.Table.Routes())
	if err != nil {
		return err
	}
	return c.Vault.Set("routes", encoded)
}

func (c *Core) listModels(context.Context, json.RawMessage) (any, error) {
	type model struct {
		ID       string `json:"id"`
		Provider string `json:"provider"`
	}
	seen := map[string]model{}
	for _, route := range c.Table.Routes() {
		seen[route.Alias] = model{ID: route.Alias, Provider: "gateway"}
	}
	for _, p := range c.Providers.List() {
		for _, id := range p.Models {
			if _, ok := seen[id]; !ok {
				seen[id] = model{ID: id, Provider: p.ID}
			}
		}
	}
	out := make([]model, 0, len(seen))
	for _, item := range seen {
		out = append(out, item)
	}
	return out, nil
}
