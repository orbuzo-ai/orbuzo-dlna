package jsonrpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// pipeHost is the host's end of a connection under test.
type pipeHost struct {
	t     *testing.T
	in    *io.PipeWriter // to the plugin
	out   *bufio.Scanner // from the plugin
	done  chan error
	lines chan map[string]any
}

func start(t *testing.T, h Handler) *pipeHost {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := NewConn(inR, outW, h)
	p := &pipeHost{t: t, in: inW, out: bufio.NewScanner(outR), done: make(chan error, 1), lines: make(chan map[string]any, 16)}
	go func() { p.done <- c.Serve(context.Background()); outW.Close() }()
	go func() {
		for p.out.Scan() {
			var m map[string]any
			if err := json.Unmarshal(p.out.Bytes(), &m); err != nil {
				t.Errorf("plugin wrote a line that is not JSON: %q", p.out.Text())
				continue
			}
			p.lines <- m
		}
		close(p.lines)
	}()
	t.Cleanup(func() { inW.Close() })
	return p
}

func (p *pipeHost) send(line string) {
	p.t.Helper()
	if _, err := io.WriteString(p.in, line+"\n"); err != nil {
		p.t.Fatal(err)
	}
}

func (p *pipeHost) next() map[string]any {
	p.t.Helper()
	select {
	case m, ok := <-p.lines:
		if !ok {
			p.t.Fatal("connection closed")
		}
		return m
	case <-time.After(5 * time.Second):
		p.t.Fatal("no message from the plugin")
	}
	return nil
}

func TestRequestResultAndError(t *testing.T) {
	h := start(t, func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "echo":
			return json.RawMessage(params), nil
		case "nothing":
			return nil, nil
		case "fail":
			return nil, NewError(CodeNotFound, "Not here.")
		case "crash":
			return nil, errors.New("secret internal detail")
		}
		return nil, NewError(CodeMethodNotFound, "Unknown method.")
	})

	h.send(`{"jsonrpc":"2.0","id":1,"method":"echo","params":{"a":1}}`)
	m := h.next()
	if m["id"].(float64) != 1 || m["result"].(map[string]any)["a"].(float64) != 1 {
		t.Errorf("echo: %v", m)
	}

	h.send(`{"jsonrpc":"2.0","id":"x","method":"nothing"}`)
	m = h.next()
	if _, ok := m["result"]; !ok || m["result"] != nil || m["id"] != "x" {
		t.Errorf("a null result must still be sent as \"result\": null: %v", m)
	}

	h.send(`{"jsonrpc":"2.0","id":2,"method":"fail"}`)
	m = h.next()
	if e := m["error"].(map[string]any); e["code"].(float64) != CodeNotFound || e["message"] != "Not here." {
		t.Errorf("fail: %v", m)
	}

	h.send(`{"jsonrpc":"2.0","id":3,"method":"crash"}`)
	m = h.next()
	e := m["error"].(map[string]any)
	if e["code"].(float64) != CodeInternal || strings.Contains(e["message"].(string), "secret") {
		t.Errorf("a Go error must not reach the user: %v", m)
	}

	h.send(`not json`)
	m = h.next()
	if m["error"].(map[string]any)["code"].(float64) != CodeParseError {
		t.Errorf("parse error: %v", m)
	}
}

func TestCancelRequest(t *testing.T) {
	started := make(chan struct{})
	h := start(t, func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	h.send(`{"jsonrpc":"2.0","id":7,"method":"slow"}`)
	<-started
	h.send(`{"jsonrpc":"2.0","method":"$/cancelRequest","params":{"id":7}}`)
	m := h.next()
	if m["id"].(float64) != 7 || m["error"].(map[string]any)["code"].(float64) != CodeCancelled {
		t.Errorf("cancel: %v", m)
	}
}

func TestRequestIDAndNotify(t *testing.T) {
	var c *Conn
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c = NewConn(inR, outW, func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		_ = c.Notify("progress", map[string]any{"request_id": RequestID(ctx)})
		return "ok", nil
	})
	go func() { _ = c.Serve(context.Background()) }()
	defer inW.Close()

	sc := bufio.NewScanner(outR)
	go func() { _, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":42,"method":"x"}`+"\n") }()
	if !sc.Scan() {
		t.Fatal("no notification")
	}
	var n struct {
		Method string `json:"method"`
		ID     any    `json:"id"`
		Params struct {
			RequestID float64 `json:"request_id"`
		} `json:"params"`
	}
	_ = json.Unmarshal(sc.Bytes(), &n)
	if n.Method != "progress" || n.Params.RequestID != 42 || n.ID != nil {
		t.Errorf("notification: %s", sc.Text())
	}
}

func TestServeEndsAtEOF(t *testing.T) {
	h := start(t, func(ctx context.Context, method string, params json.RawMessage) (any, error) { return nil, nil })
	h.in.Close()
	select {
	case err := <-h.done:
		if err != nil {
			t.Errorf("Serve at EOF: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return at end of input")
	}
}

func TestOversizedResultIsAnError(t *testing.T) {
	h := start(t, func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		return strings.Repeat("x", MaxMessage), nil
	})
	h.send(`{"jsonrpc":"2.0","id":1,"method":"big"}`)
	m := h.next()
	if m["error"].(map[string]any)["code"].(float64) != CodeInternal {
		t.Errorf("an answer over the limit must become an error: %v", m)
	}
}
