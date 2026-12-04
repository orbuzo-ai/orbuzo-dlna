// Package plugin is the DLNA source plugin itself: it answers the Orbuzo source protocol's
// requests by talking UPnP ContentDirectory to the media servers on the network.
//
// How the protocol maps onto UPnP:
//
//	getSourceTypeInfo  →  static: who we are, and the one "Media server" setting
//	setOptions         →  SSDP discovery (or one description URL), to check a server answers
//	getItems           →  the servers themselves at the top, then Browse(BrowseDirectChildren)
//	getItem            →  Browse(BrowseMetadata)
//	search             →  ContentDirectory Search, on every server that supports it
//	getCaptions        →  subtitle <res> elements and sec:CaptionInfoEx in the item's DIDL-Lite
//	download           →  HTTP GET of the best <res>, streamed into the host's sink with one PUT
//
// Item ids are "<server UDN>|<ContentDirectory object id>". Both halves are the server's own
// stable ids, so an id survives restarts, address changes, and changes to the plugin's settings.
package plugin

import (
	"context"
	"encoding/json"
	"log"
	"sync"
	"time"

	"github.com/orbuzo-ai/orbuzo-dlna/internal/jsonrpc"
	"github.com/orbuzo-ai/orbuzo-dlna/internal/protocol"
	"github.com/orbuzo-ai/orbuzo-dlna/internal/upnp"
)

// ID is the plugin's about.id. It never changes: saved sources are linked to it.
const ID = "orbuzo.dlna"

// Notifier sends notifications to the host. *jsonrpc.Conn is one.
type Notifier interface {
	Notify(method string, params any) error
}

// Plugin serves one source. Create it with New.
type Plugin struct {
	version string
	network Network

	notifyMu sync.Mutex
	notifier Notifier

	mu     sync.Mutex
	dir    *directory // nil until setOptions succeeds
	status protocol.Status
}

// New returns a plugin that reports version as its own, and uses the real network.
func New(version string) *Plugin {
	return NewWithNetwork(version, upnpNetwork{client: upnp.NewClient(20 * time.Second)})
}

// NewWithNetwork is New with another way to find servers. Tests use it.
func NewWithNetwork(version string, n Network) *Plugin {
	return &Plugin{
		version: version,
		network: n,
		status:  protocol.Status{Status: protocol.StatusNotConfigured},
	}
}

// SetNotifier sets where notifications go. Without one, none are sent.
func (p *Plugin) SetNotifier(n Notifier) {
	p.notifyMu.Lock()
	defer p.notifyMu.Unlock()
	p.notifier = n
}

func (p *Plugin) notify(method string, params any) {
	p.notifyMu.Lock()
	n := p.notifier
	p.notifyMu.Unlock()
	if n != nil {
		if err := n.Notify(method, params); err != nil {
			log.Printf("sending %s: %v", method, err)
		}
	}
}

// Handle answers one message from the host. It is a jsonrpc.Handler.
func (p *Plugin) Handle(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case "getSourceTypeInfo":
		return p.info(), nil
	case "setOptions":
		return p.setOptions(ctx, params)
	case "ping":
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.status, nil
	case "shutdown":
		// Nothing to save. The host closes stdin next, which ends Serve, which cancels anything
		// still running.
		return nil, nil
	}

	dir := p.directory()
	if dir == nil {
		switch method {
		case "getItems", "getItem", "search", "getCaptions", "download":
			return nil, jsonrpc.NewError(jsonrpc.CodeNotConfigured, "This source has not been set up yet.")
		}
		return nil, jsonrpc.NewError(jsonrpc.CodeMethodNotFound, "Unknown method.")
	}

	switch method {
	case "getItems":
		var in struct {
			ParentID *string `json:"parent_id"`
			Limit    int     `json:"limit"`
			Cursor   *string `json:"cursor"`
		}
		if err := decode(params, &in); err != nil {
			return nil, err
		}
		return p.getItems(ctx, dir, in.ParentID, in.Cursor, in.Limit)
	case "getItem":
		id, err := decodeID(params)
		if err != nil {
			return nil, err
		}
		return p.getItem(ctx, dir, id)
	case "search":
		var in struct {
			Query  string  `json:"query"`
			Limit  int     `json:"limit"`
			Cursor *string `json:"cursor"`
		}
		if err := decode(params, &in); err != nil {
			return nil, err
		}
		return p.search(ctx, dir, in.Query, in.Cursor, in.Limit)
	case "getCaptions":
		id, err := decodeID(params)
		if err != nil {
			return nil, err
		}
		return p.getCaptions(ctx, dir, id)
	case "download":
		var in struct {
			ID    string         `json:"id"`
			Track *string        `json:"track"`
			Sink  *protocol.Sink `json:"sink"`
		}
		if err := decode(params, &in); err != nil {
			return nil, err
		}
		if in.ID == "" {
			return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "The request did not say which item.")
		}
		return p.download(ctx, dir, in.ID, in.Track, in.Sink)
	}
	return nil, jsonrpc.NewError(jsonrpc.CodeMethodNotFound, "Unknown method.")
}

func (p *Plugin) directory() *directory {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.dir
}

// Messages the source shows while it cannot reach any server. The same sentence every time, so
// the status does not flicker between wordings.
const (
	msgNoServers = "No media servers answered on your network. Check that your server is switched on."
	msgNoNetwork = "This computer could not search its network for media servers."
)

// The settings, by name.
const optServer = "server"

func (p *Plugin) info() protocol.SourceTypeInfo {
	return protocol.SourceTypeInfo{
		Versions: protocol.Versions{Protocol: protocol.Version, SourceType: p.version},
		About: protocol.About{
			ID:          ID,
			Name:        "DLNA media server",
			Author:      "Orbuzo",
			Description: "Browse the media servers on your own network — a NAS, MiniDLNA, Jellyfin, Plex and other DLNA or UPnP servers — and import their recordings.",
			URL:         "https://github.com/orbuzo-ai/orbuzo-dlna",
		},
		Features: []string{protocol.FeatureSearch},
		Options: []protocol.OptionSpec{
			{
				Name:  optServer,
				Label: "Media server",
				Description: "Leave empty to show every media server on your network. " +
					"Or type one server's name as your network shows it, its IP address, " +
					"or the address of its description file (http://…/description.xml).",
				Type: protocol.TypeString,
			},
		},
	}
}

func (p *Plugin) setOptions(ctx context.Context, params json.RawMessage) (any, error) {
	var in map[string]json.RawMessage
	if err := decode(params, &in); err != nil {
		return nil, err
	}
	var server string
	if raw, ok := in[optServer]; ok && string(raw) != "null" {
		if json.Unmarshal(raw, &server) != nil {
			return nil, fieldError(optServer, "Type a server name or address.")
		}
	}
	filter, ok := parseServerFilter(server)
	if !ok {
		return nil, fieldError(optServer, "This address is not valid.")
	}

	dir := newDirectory(p.network, filter)
	servers, err := dir.refresh(ctx)
	if ctx.Err() != nil {
		return nil, jsonrpc.NewError(jsonrpc.CodeCancelled, "Cancelled.")
	}

	var st protocol.Status
	switch {
	case filter.url != "" && len(servers) == 0:
		return nil, fieldError(optServer, "No media server answered at this address.")
	case !filter.all() && len(servers) == 0:
		return nil, fieldError(optServer, "No media server with this name or address answered. "+
			"Check that it is switched on and on the same network as this computer.")
	case err != nil:
		st = protocol.Status{Status: protocol.StatusUnavailable,
			Message: msgNoNetwork}
	case len(servers) == 0:
		st = protocol.Status{Status: protocol.StatusUnavailable,
			Message: msgNoServers}
	default:
		st = protocol.Status{Status: protocol.StatusReady}
	}

	p.mu.Lock()
	p.dir = dir
	p.status = st
	p.mu.Unlock()
	return st, nil
}

// setStatus records the source's health, and tells the host when it changes.
func (p *Plugin) setStatus(st protocol.Status) {
	p.mu.Lock()
	changed := p.status != st
	p.status = st
	p.mu.Unlock()
	if changed {
		p.notify("statusChanged", st)
	}
}

func (p *Plugin) markReady() { p.setStatus(protocol.Status{Status: protocol.StatusReady}) }

func (p *Plugin) markUnavailable(message string) {
	p.setStatus(protocol.Status{Status: protocol.StatusUnavailable, Message: message})
}

// progress tells the host a slow request is still working. percent < 0 means unknown.
func (p *Plugin) progress(ctx context.Context, percent int) {
	id := jsonrpc.RequestID(ctx)
	if id == nil {
		return
	}
	pr := protocol.Progress{RequestID: id}
	if percent >= 0 {
		pr.Percent = &percent
	}
	p.notify("progress", pr)
}

func decode(params json.RawMessage, v any) error {
	if len(params) == 0 || string(params) == "null" {
		return nil
	}
	if err := json.Unmarshal(params, v); err != nil {
		return jsonrpc.NewError(jsonrpc.CodeInvalidParams, "The request was not understood.")
	}
	return nil
}

func decodeID(params json.RawMessage) (string, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := decode(params, &in); err != nil {
		return "", err
	}
	if in.ID == "" {
		return "", jsonrpc.NewError(jsonrpc.CodeInvalidParams, "The request did not say which item.")
	}
	return in.ID, nil
}

// fieldError is a setOptions refusal that says which setting is wrong.
func fieldError(name, message string) *jsonrpc.Error {
	return &jsonrpc.Error{
		Code:    jsonrpc.CodeInvalidParams,
		Message: "Some settings need fixing.",
		Data:    map[string]any{"fields": map[string]string{name: message}},
	}
}
