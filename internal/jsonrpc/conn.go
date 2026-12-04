// Package jsonrpc is a small JSON-RPC 2.0 connection over a line-delimited stream, as the Orbuzo
// source protocol uses it: one JSON object per line, requests in both directions, and cancellation
// with `$/cancelRequest`.
//
// It is deliberately small, so it is easy to read and to port. A plugin in another language needs
// the same four things:
//
//   - a reader loop that never blocks on a handler, because requests can overlap;
//   - a lock around writes, so two answers never interleave on one line;
//   - a table of the requests being worked on, so `$/cancelRequest` can stop one;
//   - an exit when the input ends, because that is how Orbuzo says goodbye.
//
// This side never calls the host (protocol 1.0 has no host methods), so there is no table of
// outgoing calls.
package jsonrpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"sync"
)

// MaxMessage is the protocol's limit on one message (one line), in bytes. Orbuzo kills a plugin
// that sends a longer line.
const MaxMessage = 1 << 20

// Standard JSON-RPC error codes, and the ones the Orbuzo source protocol adds. See "Errors" in the
// protocol reference.
const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternal       = -32603
	CodeCancelled      = -32800
	CodeAuthRequired   = -32001
	CodeNotFound       = -32002
	CodeAccessDenied   = -32003
	CodeUnavailable    = -32004
	CodeNotConfigured  = -32005
)

// Error is a JSON-RPC error object. Orbuzo shows Message to the user, so it must be a plain
// sentence; details belong in the log.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *Error) Error() string { return fmt.Sprintf("%s (code %d)", e.Message, e.Code) }

// NewError returns an *Error with no data.
func NewError(code int, message string) *Error { return &Error{Code: code, Message: message} }

// Handler answers one incoming request or notification. For a notification the result is dropped.
// ctx is cancelled when the host cancels the request, or when the connection ends.
//
// An error that is not an *Error is logged and sent to the host as a generic internal error, so
// that no Go error text ever reaches the user.
type Handler func(ctx context.Context, method string, params json.RawMessage) (any, error)

type requestIDKey struct{}

// RequestID returns the id of the incoming request ctx belongs to, exactly as the host sent it.
// `progress` notifications quote it.
func RequestID(ctx context.Context) json.RawMessage {
	id, _ := ctx.Value(requestIDKey{}).(json.RawMessage)
	return id
}

// incoming is any message from the host, before we know which kind it is.
type incoming struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type notification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

// A success response must carry "result" even when it is null, so it is its own type.
type resultResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
}

type errorResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Error   *Error          `json:"error"`
}

// Conn is the plugin's end of the connection.
type Conn struct {
	in      io.Reader
	out     io.Writer
	handler Handler

	writeMu sync.Mutex

	mu       sync.Mutex
	inflight map[string]context.CancelFunc // requests being worked on, by raw id
}

// NewConn returns a connection that reads requests from in, writes answers and notifications to
// out, and passes each request to handler.
func NewConn(in io.Reader, out io.Writer, handler Handler) *Conn {
	return &Conn{
		in:       in,
		out:      out,
		handler:  handler,
		inflight: map[string]context.CancelFunc{},
	}
}

// Serve reads messages until the input ends, handling each request in its own goroutine. It returns
// nil at the end of input — for a source plugin, the signal to exit — after every handler has
// returned. It returns an error if reading fails, or a line is longer than MaxMessage.
func (c *Conn) Serve(ctx context.Context) error {
	// On the way out, cancel every handler still running, then wait for them. Defers run in
	// reverse order, so this reads bottom-up.
	var wg sync.WaitGroup
	defer wg.Wait()
	ctx, stop := context.WithCancel(ctx)
	defer stop()

	scanner := bufio.NewScanner(c.in)
	scanner.Buffer(make([]byte, 64*1024), MaxMessage+1)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var msg incoming
		if err := json.Unmarshal(line, &msg); err != nil || msg.JSONRPC != "2.0" {
			c.sendError(json.RawMessage("null"), NewError(CodeParseError, "The message was not valid JSON-RPC."))
			continue
		}

		switch {
		case msg.Method == "":
			// A response. Protocol 1.0 has no host methods, so we never asked anything: ignore it.
		case msg.Method == "$/cancelRequest":
			c.cancel(msg.Params)
		default:
			wg.Add(1)
			go func() {
				defer wg.Done()
				c.dispatch(ctx, &msg)
			}()
		}
	}
	return scanner.Err()
}

// Notify sends a notification to the host. There is no answer.
func (c *Conn) Notify(method string, params any) error {
	return c.write(notification{JSONRPC: "2.0", Method: method, Params: params})
}

func (c *Conn) dispatch(ctx context.Context, msg *incoming) {
	isRequest := len(msg.ID) > 0 && string(msg.ID) != "null"
	if !isRequest {
		_, _ = c.handler(ctx, msg.Method, msg.Params)
		return
	}

	key := string(msg.ID)
	reqCtx, cancel := context.WithCancel(context.WithValue(ctx, requestIDKey{}, msg.ID))
	c.mu.Lock()
	c.inflight[key] = cancel
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.inflight, key)
		c.mu.Unlock()
		cancel()
	}()

	result, err := c.handler(reqCtx, msg.Method, msg.Params)
	if err != nil && reqCtx.Err() != nil {
		// Whatever went wrong, it was because the request was cancelled.
		err = NewError(CodeCancelled, "Cancelled.")
	}
	if err != nil {
		var rerr *Error
		if !errors.As(err, &rerr) {
			log.Printf("%s failed: %v", msg.Method, err)
			rerr = NewError(CodeInternal, "Something went wrong in the DLNA plugin.")
		}
		c.sendError(msg.ID, rerr)
		return
	}

	raw, err := json.Marshal(result)
	if err != nil {
		log.Printf("%s: encoding the result: %v", msg.Method, err)
		c.sendError(msg.ID, NewError(CodeInternal, "Something went wrong in the DLNA plugin."))
		return
	}
	if err := c.write(resultResponse{JSONRPC: "2.0", ID: msg.ID, Result: raw}); err != nil {
		log.Printf("%s: sending the result: %v", msg.Method, err)
		c.sendError(msg.ID, NewError(CodeInternal, "The answer was too large to send."))
	}
}

func (c *Conn) cancel(params json.RawMessage) {
	var p struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	c.mu.Lock()
	cancel := c.inflight[string(p.ID)]
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (c *Conn) sendError(id json.RawMessage, e *Error) {
	if err := c.write(errorResponse{JSONRPC: "2.0", ID: id, Error: e}); err != nil {
		log.Printf("sending an error: %v", err)
	}
}

// errTooLarge is returned by write for a message over MaxMessage. Nothing is written.
var errTooLarge = errors.New("message is over the protocol's size limit")

func (c *Conn) write(v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(line) > MaxMessage {
		return errTooLarge
	}
	line = append(line, '\n')

	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.out.Write(line)
	return err
}
