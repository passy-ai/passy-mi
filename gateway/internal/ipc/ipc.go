// Package ipc is the control plane: how the tray app talks to the daemon.
//
// There is no HTTP admin surface. A gateway that holds every provider credential has no
// business answering a TCP request from a browser tab, a local script or a page in another app;
// the control plane is an OS object only the logged-in user can open — a Unix domain socket
// created 0600, or a named pipe whose ACL names the current user's SID.
//
// The protocol is one JSON object per line in each direction. It is deliberately boring: a
// line framing means a reader can be written in twenty lines in any language, a truncated line
// is a clean error rather than a partial key, and there is no handshake to get wrong.
package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"sync"
	"time"
)

// Request is one control-plane call.
type Request struct {
	// ID lets a client match replies to calls; it is echoed untouched.
	ID string `json:"id,omitempty"`
	// Cmd names the operation ("status", "keys.create", "providers.put", …).
	Cmd string `json:"cmd"`
	// Args is operation-specific JSON.
	Args json.RawMessage `json:"args,omitempty"`
}

// Reply is one answer. A failed call is a normal reply with OK false, not a dropped
// connection: the client asked a question and deserves the reason.
type Reply struct {
	ID     string          `json:"id,omitempty"`
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// Handler serves one command.
type Handler func(ctx context.Context, args json.RawMessage) (any, error)

// Server dispatches commands read from control-plane connections.
type Server struct {
	mu       sync.RWMutex
	handlers map[string]Handler
	log      *log.Logger

	// MaxLine caps a request. Nothing this protcol carries is large — a provider record is
	// kilobytes — so a megabyte is generous and a bound stops a wedged client from growing the
	// daemon's heap.
	MaxLine int
}

// NewServer returns a server with no commands yet.
func NewServer(logger *log.Logger) *Server {
	if logger == nil {
		logger = log.Default()
	}
	return &Server{handlers: map[string]Handler{}, log: logger, MaxLine: 1 << 20}
}

// Handle registers a command. Registering the same name twice is a programming error and
// panics, at startup, where it is cheap to see.
func (s *Server) Handle(name string, handler Handler) {
	if name == "" || handler == nil {
		panic("ipc: empty command or handler")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.handlers[name]; exists {
		panic("ipc: command already registered: " + name)
	}
	s.handlers[name] = handler
}

// Commands lists the registered command names, for a client that wants to discover them.
func (s *Server) Commands() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, len(s.handlers))
	for name := range s.handlers {
		out = append(out, name)
	}
	return out
}

// Run listens on the platform's control-plane address and serves until ctx is cancelled.
//
// The listener is closed and the address unlinked on the way out: a socket file left behind by
// a crashed daemon must not make the next start look like "already running" forever.
func (s *Server) Run(ctx context.Context) error {
	listener, err := Listen()
	if err != nil {
		return err
	}
	s.log.Printf("ipc: control plane listening on %s", Address())
	return s.Serve(ctx, listener)
}

// Serve accepts connections until ctx is cancelled.
func (s *Server) Serve(ctx context.Context, listener net.Listener) error {
	closed := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = listener.Close()
		case <-closed:
		}
	}()

	var wg sync.WaitGroup
	defer func() {
		close(closed)
		_ = listener.Close()
		wg.Wait()
	}()

	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			// One failed accept is not a reason to give up the control plane; a listener that
			// is truly dead fails again immediately and the backoff keeps the loop from spinning.
			s.log.Printf("ipc: accept: %v", err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(50 * time.Millisecond):
			}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.conn(ctx, conn)
		}()
	}
}

func (s *Server) conn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	reader := bufio.NewReaderSize(conn, 64<<10)
	writer := bufio.NewWriter(conn)

	for {
		if ctx.Err() != nil {
			return
		}
		line, err := readLine(reader, s.MaxLine)
		if err != nil {
			return
		}
		if len(line) == 0 {
			continue
		}
		reply := s.dispatch(ctx, line)
		encoded, err := json.Marshal(reply)
		if err != nil {
			s.log.Printf("ipc: encode reply: %v", err)
			return
		}
		encoded = append(encoded, '\n')
		if _, err := writer.Write(encoded); err != nil {
			return
		}
		if err := writer.Flush(); err != nil {
			return
		}
	}
}

func (s *Server) dispatch(ctx context.Context, line []byte) Reply {
	var request Request
	if err := json.Unmarshal(line, &request); err != nil {
		return Reply{OK: false, Error: "malformed request: " + err.Error()}
	}
	s.mu.RLock()
	handler, ok := s.handlers[request.Cmd]
	s.mu.RUnlock()
	if !ok {
		return Reply{ID: request.ID, OK: false, Error: fmt.Sprintf("unknown command %q", request.Cmd)}
	}

	result, err := handler(ctx, request.Args)
	if err != nil {
		// The error text is for the person in front of the tray app. It never contains a
		// credential: handlers report what went wrong in terms of a connection's name, not its
		// key, and this is the boundary where that must be true.
		return Reply{ID: request.ID, OK: false, Error: err.Error()}
	}
	if result == nil {
		return Reply{ID: request.ID, OK: true, Result: json.RawMessage(`null`)}
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return Reply{ID: request.ID, OK: false, Error: "could not encode the result: " + err.Error()}
	}
	return Reply{ID: request.ID, OK: true, Result: encoded}
}

// readLine reads one newline-terminated message without allocating past the cap.
func readLine(reader *bufio.Reader, max int) ([]byte, error) {
	line, isPrefix, err := reader.ReadLine()
	if err != nil {
		return nil, err
	}
	if len(line) > max {
		return nil, fmt.Errorf("ipc: message longer than %d bytes", max)
	}
	if !isPrefix {
		return line, nil
	}
	buf := append([]byte(nil), line...)
	for isPrefix {
		if len(buf) > max {
			return nil, fmt.Errorf("ipc: message longer than %d bytes", max)
		}
		chunk, more, err := reader.ReadLine()
		if err != nil {
			return nil, err
		}
		buf = append(buf, chunk...)
		isPrefix = more
	}
	return buf, nil
}
