// Package mcpbridge routes a local MCP stdio session to explicitly registered tools.
package mcpbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	maxConnections = 8
	maxCalls       = 8
	maxFrame       = 1 << 20 // bytes, including newline
	callTimeout    = 30 * time.Second
	writeTimeout   = 10 * time.Second
	initTimeout    = 10 * time.Second
	latestVersion  = "2025-11-25"
)

// Tool is an entry in the tool allowlist. A nil InputSchema means an object
// with no declared properties. The handler validates tool-specific arguments.
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema"`
	// Timeout overrides the 30-second call deadline when positive.
	Timeout time.Duration `json:"-"`
}

type server struct {
	listed   json.RawMessage
	timeouts map[string]time.Duration
	call     func(context.Context, string, json.RawMessage) (any, error)
	slots    chan struct{}
}

func newServer(tools []Tool, call func(context.Context, string, json.RawMessage) (any, error)) (*server, error) {
	if len(tools) != 0 && call == nil {
		return nil, errors.New("MCP tool dispatcher is required")
	}
	s := &server{timeouts: make(map[string]time.Duration, len(tools)), call: call, slots: make(chan struct{}, maxCalls)}
	list := make([]Tool, len(tools))
	for i, t := range tools {
		if _, exists := s.timeouts[t.Name]; strings.TrimSpace(t.Name) == "" || exists {
			return nil, fmt.Errorf("invalid or duplicate MCP tool name %q", t.Name)
		}
		if t.InputSchema == nil {
			t.InputSchema = map[string]any{"type": "object"}
		} else if kind, _ := t.InputSchema["type"].(string); kind != "object" {
			return nil, fmt.Errorf("MCP tool %q needs an object input schema", t.Name)
		}
		if t.Timeout <= 0 {
			t.Timeout = callTimeout
		}
		list[i], s.timeouts[t.Name] = t, t.Timeout
	}
	// Snapshot the schemas before serving; neither callers nor concurrent sessions
	// mutate the advertised catalog after registration.
	var err error
	s.listed, err = json.Marshal(map[string]any{"tools": list})
	if err != nil {
		return nil, fmt.Errorf("encode MCP tool catalog: %w", err)
	}
	if len(s.listed) > maxFrame-1024 {
		return nil, errors.New("MCP tool catalog exceeds frame limit")
	}
	return s, nil
}

// A blank line is reserved on the private pipe for graceful shutdown when
// stdin reaches EOF. It never appears on stdout or in valid MCP stdio traffic.
var eofFrame = []byte{'\n'}

func newFrameReader(r io.Reader) *bufio.Reader { return bufio.NewReaderSize(r, 4096) }

func readFrame(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(line)+len(part) > maxFrame || (err == io.EOF && len(line)+len(part) >= maxFrame) {
			return nil, errors.New("MCP frame exceeds size limit")
		}
		line = append(line, part...)
		switch err {
		case nil:
			return line, nil
		case bufio.ErrBufferFull:
			continue
		case io.EOF:
			if len(line) > 0 {
				return append(line, '\n'), nil
			}
		}
		return nil, err
	}
}

func writeFrame(w io.Writer, b []byte) error {
	n, err := w.Write(b)
	if err == nil && n != len(b) {
		return io.ErrShortWrite
	}
	return err
}

type request struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type response struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func idKey(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return "s:" + s, true
		}
		return "", false
	}
	n := strings.TrimPrefix(string(raw), "-")
	if n == "" || strings.IndexFunc(n, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return "", false
	}
	if n == "0" {
		return "n:0", true
	}
	return "n:" + string(raw), true
}

func isObject(raw json.RawMessage) bool { return len(raw) > 0 && raw[0] == '{' }

// Caller describes the peer process and MCP client identity for an active session.
type Caller struct {
	ClientName    string
	ClientVersion string
	ProcessName   string
	ProcessPID    uint32
	ParentChain   string
}

type callerContextKey struct{}

// WithCaller returns a copy of ctx carrying the MCP caller identity.
func WithCaller(ctx context.Context, caller Caller) context.Context {
	return context.WithValue(ctx, callerContextKey{}, caller)
}

// CallerFromContext extracts the MCP caller identity attached to ctx, if any.
func CallerFromContext(ctx context.Context) Caller {
	if ctx == nil {
		return Caller{}
	}
	caller, _ := ctx.Value(callerContextKey{}).(Caller)
	return caller
}

func sanitizeMeta(raw string, maxRunes int) string {
	var b strings.Builder
	count := 0
	for _, r := range strings.TrimSpace(raw) {
		if r < 0x20 || r == 0x7f {
			continue
		}
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}

// session reads requests independently of invocations so disconnects and
// cancellation notifications reach the handler while it is still running.
type session struct {
	server *server
	peer   Caller
	write  func([]byte) error
	stop   context.CancelFunc
	output sync.Mutex
	mu     sync.Mutex
	calls  map[string]context.CancelFunc
	wg     sync.WaitGroup
	state  int // 0: new; 1: initialize replied; 2: client ready
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func (s *server) run(ctx context.Context, read func(context.Context, []byte) (int, error), send func(context.Context, []byte) error) bool {
	return s.runWithPeer(ctx, Caller{}, read, send)
}

func (s *server) runWithPeer(ctx context.Context, peer Caller, read func(context.Context, []byte) (int, error), send func(context.Context, []byte) error) bool {
	ctx, stop := context.WithCancel(ctx)
	write := func(p []byte) error {
		deadline, cancel := context.WithTimeout(ctx, writeTimeout)
		defer cancel()
		return send(deadline, p)
	}
	session := &session{server: s, peer: peer, write: write, stop: stop, calls: make(map[string]context.CancelFunc)}
	defer session.wg.Wait()
	defer stop()
	readCtx, initDone := context.WithTimeout(ctx, initTimeout)
	defer initDone()
	rd := newFrameReader(readerFunc(func(p []byte) (int, error) { return read(readCtx, p) }))
	for readCtx.Err() == nil {
		line, err := readFrame(rd)
		if err != nil {
			return false
		}
		if bytes.Equal(line, eofFrame) {
			session.wg.Wait()
			return ctx.Err() == nil && write(eofFrame) == nil
		}
		session.handle(ctx, line)
		if session.state == 2 && readCtx != ctx {
			initDone()
			readCtx = ctx
		}
	}
	return false
}

func (s *session) reply(id json.RawMessage, result any, rpc *rpcError) {
	b, err := json.Marshal(response{"2.0", id, result, rpc})
	if err != nil || len(b) >= maxFrame {
		b, _ = json.Marshal(response{"2.0", id, nil, &rpcError{-32603, "response exceeds bridge limits"}})
	}
	if len(b) >= maxFrame {
		s.stop()
		return
	}
	s.output.Lock()
	defer s.output.Unlock()
	if s.write(append(b, '\n')) != nil {
		s.stop()
	}
}

func (s *session) fail(id json.RawMessage, code int, msg string) {
	s.reply(id, nil, &rpcError{code, msg})
}

func (s *session) handle(ctx context.Context, line []byte) {
	if !utf8.Valid(line) || !json.Valid(line) {
		s.fail(nil, -32700, "parse error")
		return
	}
	var req request
	if err := json.Unmarshal(line, &req); err != nil || req.Version != "2.0" || req.Method == "" {
		s.fail(nil, -32600, "invalid request")
		return
	}
	if len(req.ID) == 0 {
		s.notify(req)
		return
	}
	key, ok := idKey(req.ID)
	if !ok {
		s.fail(nil, -32600, "invalid request ID")
		return
	}
	// Tolerate explicit null for clients sending a parameterless ping.
	if req.Method == "ping" && bytes.Equal(req.Params, []byte("null")) {
		req.Params = nil
	}
	if len(req.Params) != 0 && !isObject(req.Params) {
		s.fail(req.ID, -32602, "params must be an object")
		return
	}
	if req.Method == "ping" {
		s.reply(req.ID, struct{}{}, nil)
		return
	}
	if req.Method == "initialize" {
		s.initialize(req)
		return
	}
	if s.state != 2 {
		s.fail(req.ID, -32002, "MCP session is not initialized")
		return
	}
	switch req.Method {
	case "tools/list":
		var params struct{ Cursor string }
		if len(req.Params) > 0 && (json.Unmarshal(req.Params, &params) != nil || params.Cursor != "") {
			s.fail(req.ID, -32602, "invalid tool list cursor")
			return
		}
		s.reply(req.ID, s.server.listed, nil)
	case "tools/call":
		s.invoke(ctx, key, req)
	default:
		s.fail(req.ID, -32601, "method not found")
	}
}

func (s *session) initialize(req request) {
	if s.state != 0 {
		s.fail(req.ID, -32600, "MCP session already initialized")
		return
	}
	var params struct {
		ProtocolVersion string `json:"protocolVersion"`
		ClientInfo      struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"clientInfo"`
	}
	if json.Unmarshal(req.Params, &params) != nil || params.ProtocolVersion == "" {
		s.fail(req.ID, -32602, "protocolVersion is required")
		return
	}
	s.peer.ClientName = sanitizeMeta(params.ClientInfo.Name, 64)
	s.peer.ClientVersion = sanitizeMeta(params.ClientInfo.Version, 32)
	version := params.ProtocolVersion
	switch version {
	case latestVersion, "2025-06-18", "2024-11-05":
	default:
		version = latestVersion
	}
	s.reply(req.ID, map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{"tools": struct{}{}},
		"serverInfo":      map[string]string{"name": "EnvDock", "version": "1.0.0"},
	}, nil)
	s.state = 1
}

func (s *session) notify(req request) {
	switch req.Method {
	case "notifications/initialized":
		if s.state == 1 && (len(req.Params) == 0 || isObject(req.Params)) {
			s.state = 2
		}
	case "notifications/cancelled":
		var params struct{ RequestID json.RawMessage }
		if json.Unmarshal(req.Params, &params) != nil {
			return
		}
		key, ok := idKey(params.RequestID)
		if !ok {
			return
		}
		s.mu.Lock()
		if cancel := s.calls[key]; cancel != nil {
			cancel()
		}
		s.mu.Unlock()
	}
}

func (s *session) invoke(parent context.Context, key string, req request) {
	var params struct {
		Name      string
		Arguments json.RawMessage
	}
	if json.Unmarshal(req.Params, &params) != nil || params.Name == "" {
		s.fail(req.ID, -32602, "tool name is required")
		return
	}
	timeout, ok := s.server.timeouts[params.Name]
	if !ok {
		s.fail(req.ID, -32602, "unknown tool")
		return
	}
	if len(params.Arguments) == 0 {
		params.Arguments = json.RawMessage("{}")
	} else if !isObject(params.Arguments) {
		s.fail(req.ID, -32602, "tool arguments must be an object")
		return
	}
	// Retain the global slot until the callback actually exits, even if it
	// ignores cancellation. A non-cooperative callback cannot grow the pool.
	s.mu.Lock()
	if len(s.calls) >= maxCalls || s.calls[key] != nil {
		s.mu.Unlock()
		s.fail(req.ID, -32600, "request already in progress or session at capacity")
		return
	}
	select {
	case s.server.slots <- struct{}{}:
	default:
		s.mu.Unlock()
		s.fail(req.ID, -32000, "tool dispatcher busy")
		return
	}
	ctx, cancel := context.WithTimeout(WithCaller(parent, s.peer), timeout)
	s.calls[key] = cancel
	s.mu.Unlock()

	done := make(chan toolResult, 1)
	go func() {
		defer func() { <-s.server.slots }()
		defer func() {
			if recover() != nil {
				done <- failedTool("tool failed")
			}
		}()
		if ctx.Err() != nil {
			return
		}
		value, err := s.server.call(ctx, params.Name, params.Arguments)
		if err != nil {
			done <- failedTool("tool failed")
			return
		}
		text, ok := value.(string)
		if !ok {
			encoded, err := json.Marshal(value)
			if err != nil {
				done <- failedTool("tool result could not be encoded")
				return
			}
			text = string(encoded)
		}
		done <- makeToolResult(text, false)
	}()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer cancel()
		defer func() {
			s.mu.Lock()
			delete(s.calls, key)
			s.mu.Unlock()
		}()
		var result toolResult
		select {
		case result = <-done:
		case <-ctx.Done():
		}
		switch ctx.Err() {
		case context.Canceled:
			return // the client cancelled or already disconnected
		case context.DeadlineExceeded:
			result = failedTool("tool timed out")
		}
		s.reply(req.ID, result, nil)
	}()
}

type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolResult struct {
	Content []textContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

func failedTool(text string) toolResult { return makeToolResult(text, true) }

func makeToolResult(text string, isError bool) toolResult {
	return toolResult{[]textContent{{"text", text}}, isError}
}
