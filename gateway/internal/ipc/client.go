package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"time"
)

// ErrNoDaemon is returned when nothing is listening: the tray app uses it to decide whether to
// start the daemon rather than to show an error.
var ErrNoDaemon = errors.New("ipc: the daemon is not running")

// Client is the control-plane client, one connection at a time.
//
// It is not safe for concurrent use: a control-plane call is a menu action, and serialising them
// is what keeps "create a key then list keys" ordered without a request id dance.
type Client struct {
	conn    net.Conn
	reader  *bufio.Reader
	writer  *bufio.Writer
	counter atomic.Uint64
	timeout time.Duration
}

// Dial connects to the control plane.
func Dial(ctx context.Context) (*Client, error) {
	conn, err := dial(ctx)
	if err != nil {
		// A missing socket or pipe is the normal "not running yet" case, not a failure to
		// report as something broken.
		return nil, fmt.Errorf("%w: %v", ErrNoDaemon, err)
	}
	return &Client{conn: conn, reader: bufio.NewReader(conn), writer: bufio.NewWriter(conn), timeout: 30 * time.Second}, nil
}

// Close closes the connection.
func (c *Client) Close() error {
	if c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

// Call sends one command and waits for its reply.
func (c *Client) Call(ctx context.Context, cmd string, args any) (json.RawMessage, error) {
	if c.conn == nil {
		return nil, errors.New("ipc: client is closed")
	}
	id := fmt.Sprintf("%d", c.counter.Add(1))

	var raw json.RawMessage
	if args != nil {
		encoded, err := json.Marshal(args)
		if err != nil {
			return nil, err
		}
		raw = encoded
	}
	request, err := json.Marshal(Request{ID: id, Cmd: cmd, Args: raw})
	if err != nil {
		return nil, err
	}
	request = append(request, '\n')

	// The deadline is on the call, not the connection, so one slow command does not poison the
	// client for the next one.
	if deadline, ok := ctx.Deadline(); ok {
		_ = c.conn.SetDeadline(deadline)
	} else {
		_ = c.conn.SetDeadline(time.Now().Add(c.timeout))
	}
	defer func() { _ = c.conn.SetDeadline(time.Time{}) }()

	if _, err := c.writer.Write(request); err != nil {
		return nil, err
	}
	if err := c.writer.Flush(); err != nil {
		return nil, err
	}
	line, err := c.reader.ReadBytes('\n')
	if err != nil {
		return nil, err
	}

	var reply Reply
	if err := json.Unmarshal(line, &reply); err != nil {
		return nil, fmt.Errorf("ipc: the daemon's reply is not JSON: %w", err)
	}
	if reply.ID != id {
		return nil, fmt.Errorf("ipc: reply %q does not match request %q", reply.ID, id)
	}
	if !reply.OK {
		return nil, errors.New(reply.Error)
	}
	return reply.Result, nil
}

// Do is Call with the result decoded into out, which is the shape every caller wants.
func (c *Client) Do(ctx context.Context, cmd string, args, out any) error {
	raw, err := c.Call(ctx, cmd, args)
	if err != nil {
		return err
	}
	if out == nil || len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// Available reports whether a daemon is listening, without treating "no" as an error.
func Available(ctx context.Context) bool {
	conn, err := dial(ctx)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}
