package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/orbuzo-ai/orbuzo-dlna/internal/jsonrpc"
	"github.com/orbuzo-ai/orbuzo-dlna/internal/protocol"
	"github.com/orbuzo-ai/orbuzo-dlna/internal/upnp"
)

const (
	// How often a download reports progress. Each report also keeps the download alive: the
	// host gives up after 60 seconds with no bytes and no progress.
	progressEvery = time.Second
	// How long the media server may send nothing before the download is given up as stalled.
	stallTimeout = 45 * time.Second
)

// downloadClient fetches media files and sends them to the sink. It has no overall timeout — a
// recording can be gigabytes — but it does not wait forever for a connection or for headers, and
// the copy loop gives up on a stalled server.
var downloadClient = &http.Client{
	Transport: &http.Transport{
		Proxy:                 nil, // the media server and the sink are both on the local network
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       30 * time.Second,
		// Do not ask for gzip: a media file does not shrink, and the size must stay known.
		DisableCompression: true,
	},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func (p *Plugin) getCaptions(ctx context.Context, d *directory, raw string) (any, error) {
	id, ok := parseItemID(raw)
	if !ok {
		return nil, errUnknownItem
	}
	s, o, err := p.object(ctx, d, id)
	if err != nil {
		return nil, err
	}
	out := protocol.Captions{Tracks: []protocol.CaptionTrack{}}
	for _, t := range captionTracks(s, o) {
		out.Tracks = append(out.Tracks, t.CaptionTrack)
	}
	return out, nil
}

func (p *Plugin) download(ctx context.Context, d *directory, raw string, trackID *string, sink *protocol.Sink) (any, error) {
	if sink == nil || sink.Kind != "http" {
		return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "This plugin can only send files to Orbuzo over HTTP.")
	}
	if !isLoopbackURL(sink.URL) {
		return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "This plugin only sends files to Orbuzo on this computer.")
	}
	id, ok := parseItemID(raw)
	if !ok {
		return nil, errUnknownItem
	}
	// Fetch the item again rather than trusting an old listing: resource URLs can change.
	s, o, err := p.object(ctx, d, id)
	if err != nil {
		return nil, err
	}
	if o.IsContainer {
		return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "A folder cannot be downloaded.")
	}

	var (
		from string
		name string
		mime string
	)
	if trackID != nil {
		var t *track
		for _, c := range captionTracks(s, o) {
			if c.ID == *trackID {
				t = &c
				break
			}
		}
		if t == nil {
			return nil, jsonrpc.NewError(jsonrpc.CodeNotFound, "This subtitle track is no longer on the media server.")
		}
		from, mime = t.url, captionMime[t.Format]
		name = label(o)
		if t.Language != nil {
			name += "." + *t.Language
		}
		name += "." + t.Format
	} else {
		r, ok := bestMedia(s, o)
		if !ok {
			return nil, jsonrpc.NewError(jsonrpc.CodeAccessDenied, "The media server offers no file of this item that Orbuzo can use.")
		}
		from, mime = r.URL, r.ProtocolInfo.Mime
		name = fileName(label(o), r.URL, mime)
	}

	size, err := p.transfer(ctx, s, from, mime, sink)
	if err != nil {
		return nil, err
	}
	p.markReady()
	return protocol.Downloaded{FileName: name, Mime: mime, Size: size}, nil
}

var captionMime = map[string]string{
	"srt":  "application/x-subrip",
	"vtt":  "text/vtt",
	"ass":  "text/x-ass",
	"ssa":  "text/x-ssa",
	"ttml": "application/ttml+xml",
	"dfxp": "application/ttml+xml",
}

// errStalled is the cause of a download cancelled because the media server stopped sending.
var errStalled = errors.New("the media server stopped sending")

// transfer GETs from the media server and PUTs the same bytes into the sink, as they arrive. It
// returns the number of bytes the sink accepted. It reports progress while it runs, and stops
// when ctx is cancelled or the server stalls.
func (p *Plugin) transfer(ctx context.Context, s *upnp.Server, from, mime string, sink *protocol.Sink) (int64, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	get, err := http.NewRequestWithContext(ctx, http.MethodGet, from, nil)
	if err != nil {
		return 0, jsonrpc.NewError(jsonrpc.CodeAccessDenied, "The media server gave an address this plugin cannot use.")
	}
	get.Header.Set("User-Agent", "OrbuzoDLNA/1")
	// Ask DLNA servers for a plain, complete file transfer.
	get.Header.Set("transferMode.dlna.org", "Streaming")
	src, err := downloadClient.Do(get)
	if err != nil {
		return 0, p.fetchError(ctx, err)
	}
	defer src.Body.Close()
	if src.StatusCode != http.StatusOK {
		log.Printf("media server answered a download with HTTP %d", src.StatusCode)
		if src.StatusCode >= 500 {
			return 0, jsonrpc.NewError(jsonrpc.CodeUnavailable, "The media server could not send this file right now.")
		}
		return 0, jsonrpc.NewError(jsonrpc.CodeAccessDenied, "The media server would not send this file.")
	}
	total := src.ContentLength // -1 if unknown
	if total > sink.MaxSize {
		return 0, jsonrpc.NewError(jsonrpc.CodeAccessDenied, "This file is larger than Orbuzo accepts.")
	}

	body := &countingReader{r: src.Body}
	put, err := http.NewRequestWithContext(ctx, http.MethodPut, sink.URL, body)
	if err != nil {
		return 0, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "Orbuzo gave an address this plugin cannot use.")
	}
	put.ContentLength = total // -1: sent chunked
	if total == 0 {
		put.Body = http.NoBody
	}
	for k, v := range sink.Headers {
		put.Header.Set(k, v)
	}
	if mime != "" {
		put.Header.Set("Content-Type", mime)
	}

	// Report progress every second, and give up if the server sends nothing for too long.
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(progressEvery)
		defer ticker.Stop()
		last, lastChange := int64(0), time.Now()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				n := body.n.Load()
				if n != last {
					last, lastChange = n, now
				} else if now.Sub(lastChange) > stallTimeout {
					cancel(errStalled)
					return
				}
				percent := -1
				if total > 0 {
					percent = int(min(100, n*100/total))
				}
				p.progress(ctx, percent)
			}
		}
	}()
	resp, err := downloadClient.Do(put)
	close(done)
	if err != nil {
		switch {
		case errors.Is(context.Cause(ctx), errStalled):
			log.Printf("download stalled after %d bytes", body.n.Load())
			return 0, jsonrpc.NewError(jsonrpc.CodeUnavailable, "The media server stopped sending the file.")
		case ctx.Err() != nil:
			return 0, jsonrpc.NewError(jsonrpc.CodeCancelled, "Cancelled.")
		case body.readErr() != nil:
			// The media server broke off; the PUT failed because its body did.
			return 0, p.fetchError(ctx, body.readErr())
		}
		// Never log err itself: it holds the sink's address, which is secret.
		log.Printf("sending a file to Orbuzo failed after %d bytes", body.n.Load())
		return 0, jsonrpc.NewError(jsonrpc.CodeInternal, "The file could not be sent to Orbuzo.")
	}
	resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusCreated, http.StatusOK, http.StatusNoContent:
		return body.n.Load(), nil
	case http.StatusRequestEntityTooLarge:
		return 0, jsonrpc.NewError(jsonrpc.CodeAccessDenied, "This file is larger than Orbuzo accepts.")
	case http.StatusGone, http.StatusNotFound:
		return 0, jsonrpc.NewError(jsonrpc.CodeCancelled, "Cancelled.")
	}
	log.Printf("Orbuzo refused the file: HTTP %d", resp.StatusCode)
	return 0, jsonrpc.NewError(jsonrpc.CodeInternal, "Orbuzo did not accept the file.")
}

// fetchError turns a failure to read from the media server into an error for the host.
func (p *Plugin) fetchError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		if errors.Is(context.Cause(ctx), errStalled) {
			return jsonrpc.NewError(jsonrpc.CodeUnavailable, "The media server stopped sending the file.")
		}
		return jsonrpc.NewError(jsonrpc.CodeCancelled, "Cancelled.")
	}
	log.Printf("downloading from the media server failed: %v", redact(err))
	return jsonrpc.NewError(jsonrpc.CodeUnavailable, "The media server is not answering. Try again later.")
}

// isLoopbackURL accepts only http://127.0.0.1:…, http://[::1]:… — the protocol's sinks are never
// anywhere else, and the plugin must not send a user's file to another computer.
func isLoopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && ip.IsLoopback()
}

// countingReader counts the bytes read through it, and remembers a read error, so the copy can be
// told apart from a failing sink.
//
// The HTTP client reads it on a goroutine of its own, so both fields are safe to read from others.
type countingReader struct {
	r   io.Reader
	n   atomic.Int64
	err atomic.Pointer[error]
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	if err != nil && err != io.EOF {
		wrapped := fmt.Errorf("reading from the media server: %w", err)
		c.err.CompareAndSwap(nil, &wrapped)
	}
	return n, err
}

// readErr returns the first error reading from the media server, or nil.
func (c *countingReader) readErr() error {
	if e := c.err.Load(); e != nil {
		return *e
	}
	return nil
}
