package plugin

import (
	"context"
	"errors"
	"log"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/orbuzo-ai/orbuzo-dlna/internal/jsonrpc"
	"github.com/orbuzo-ai/orbuzo-dlna/internal/protocol"
	"github.com/orbuzo-ai/orbuzo-dlna/internal/upnp"
)

const (
	defaultPageSize = 200
	maxPageSize     = 1000

	// rootObject is the id of a ContentDirectory's top container, on every server.
	rootObject = "0"
	// The parent id a server gives its top container.
	rootParent = "-1"

	// How long getItems and search keep asking a server for more, to fill a page whose items were
	// mostly skipped (photos, say). The host's own limit is 30 seconds.
	fillBudget = 10 * time.Second
)

// itemID is the plugin's id for an object: the server's UDN and the object's id on that server.
type itemID struct {
	udn    string
	object string
}

func (id itemID) String() string { return id.udn + "|" + id.object }

// parseItemID splits an id made by itemID.String. UDNs never contain "|"; object ids may.
func parseItemID(s string) (itemID, bool) {
	udn, object, ok := strings.Cut(s, "|")
	if !ok || udn == "" || object == "" {
		return itemID{}, false
	}
	return itemID{udn: udn, object: object}, true
}

var errUnknownItem = jsonrpc.NewError(jsonrpc.CodeNotFound, "This item is no longer on the media server.")

// flat reports whether one server's own folders are shown at the top of the source, instead of a
// folder per server. That is so when the user named one server in the settings.
func (d *directory) flat() bool { return !d.filter.all() }

// parentOf returns the protocol parent id of an object whose ContentDirectory parent is parent.
func (d *directory) parentOf(udn, object, parent string) *string {
	switch {
	case object == rootObject || parent == rootParent || parent == "":
		return nil // a server's top: the top of the source, or a top-level folder
	case parent == rootObject && d.flat():
		return nil // in a flat source, the server's top folders are the source's
	}
	id := itemID{udn: udn, object: parent}.String()
	return &id
}

func (p *Plugin) getItems(ctx context.Context, d *directory, parentID, cursor *string, limit int) (any, error) {
	limit = pageSize(limit)
	start := 0
	if cursor != nil {
		n, err := strconv.Atoi(*cursor)
		if err != nil || n < 0 {
			return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "This listing changed. Open the folder again.")
		}
		start = n
	}

	if parentID == nil {
		servers, err := d.list(ctx, discoveryTTL)
		if err != nil || len(servers) == 0 {
			return nil, p.noServers(ctx, err)
		}
		p.markReady()
		if d.flat() && len(servers) == 1 {
			return p.browsePage(ctx, d, servers[0], rootObject, start, limit)
		}
		return serversPage(servers, start, limit), nil
	}

	id, ok := parseItemID(*parentID)
	if !ok {
		return nil, errUnknownItem
	}
	s, err := p.server(ctx, d, id.udn)
	if err != nil {
		return nil, err
	}
	return p.browsePage(ctx, d, s, id.object, start, limit)
}

// serversPage lists the servers themselves, as the top folders of the source.
func serversPage(servers []*upnp.Server, start, limit int) protocol.ItemPage {
	page := protocol.ItemPage{Items: []protocol.Item{}}
	end := min(start+limit, len(servers))
	for _, s := range servers[min(start, len(servers)):end] {
		page.Items = append(page.Items, serverItem(s))
	}
	if end < len(servers) {
		next := strconv.Itoa(end)
		page.NextCursor = &next
	}
	return page
}

func serverItem(s *upnp.Server) protocol.Item {
	return protocol.Item{
		ID:    itemID{udn: s.UDN, object: rootObject}.String(),
		Label: s.FriendlyName,
		Type:  protocol.TypeFolder,
	}
}

// browsePage lists one page of a container's children, skipping what Orbuzo cannot use. The
// cursor is the server's own StartingIndex.
func (p *Plugin) browsePage(ctx context.Context, d *directory, s *upnp.Server, object string, start, limit int) (any, error) {
	page := protocol.ItemPage{Items: []protocol.Item{}}
	deadline := time.Now().Add(fillBudget)
	for len(page.Items) < limit {
		want := limit - len(page.Items)
		res, err := d.net.Client().Browse(ctx, s, object, upnp.BrowseDirectChildren, start, want)
		if err != nil {
			return nil, p.serverError(ctx, d, s, err)
		}
		if full, next := appendItems(&page, res, limit, func(o upnp.Object) (protocol.Item, bool) {
			return toItem(d, s, o, false)
		}); full {
			// The server sent more than asked for: the page ends mid-answer.
			p.markReady()
			cursor := strconv.Itoa(start + next)
			page.NextCursor = &cursor
			return page, nil
		}
		start += res.NumberReturned
		more := res.NumberReturned > 0 &&
			(start < res.TotalMatches || (res.TotalMatches == 0 && res.NumberReturned >= want))
		if !more {
			p.markReady()
			return page, nil
		}
		if time.Now().After(deadline) {
			break
		}
	}
	p.markReady()
	next := strconv.Itoa(start)
	page.NextCursor = &next
	return page, nil
}

func (p *Plugin) getItem(ctx context.Context, d *directory, raw string) (any, error) {
	id, ok := parseItemID(raw)
	if !ok {
		return nil, errUnknownItem
	}
	s, o, err := p.object(ctx, d, id)
	if err != nil {
		return nil, err
	}
	if id.object == rootObject && !d.flat() {
		return serverItem(s), nil
	}
	it, ok := toItem(d, s, *o, true)
	if !ok {
		// Not media: still described, so the host can show it, but with no caps.
		it = protocol.Item{ID: raw, ParentID: d.parentOf(s.UDN, o.ID, o.ParentID), Label: label(o), Type: protocol.TypeFile}
	}
	return it, nil
}

// object fetches one object's metadata.
func (p *Plugin) object(ctx context.Context, d *directory, id itemID) (*upnp.Server, *upnp.Object, error) {
	s, err := p.server(ctx, d, id.udn)
	if err != nil {
		return nil, nil, err
	}
	res, err := d.net.Client().Browse(ctx, s, id.object, upnp.BrowseMetadata, 0, 1)
	if err != nil {
		return nil, nil, p.serverError(ctx, d, s, err)
	}
	p.markReady()
	if len(res.Objects) == 0 {
		return nil, nil, errUnknownItem
	}
	o := res.Objects[0]
	return s, &o, nil
}

// toItem turns a ContentDirectory object into a tree row. It returns false for objects Orbuzo has
// no use for: photos, playlists, items with nothing to download. full adds the details getItem
// gives.
func toItem(d *directory, s *upnp.Server, o upnp.Object, full bool) (protocol.Item, bool) {
	it := protocol.Item{
		ID:       itemID{udn: s.UDN, object: o.ID}.String(),
		ParentID: d.parentOf(s.UDN, o.ID, o.ParentID),
		Label:    label(&o),
	}
	if o.IsContainer {
		it.Type = protocol.TypeFolder
		return it, true
	}

	best, ok := bestMedia(s, &o)
	if !ok {
		return it, false
	}
	it.Type = protocol.TypeFile
	it.Mime = best.ProtocolInfo.Mime
	if orig, ok := original(s, &o); ok {
		// Show the file as the user knows it: the original's type and size.
		it.Mime = orig.ProtocolInfo.Mime
		it.Size = orig.Size
	}
	for _, r := range o.Resources {
		if r.Duration != nil && *r.Duration > 0 {
			ms := r.Duration.Milliseconds()
			it.DurationMS = &ms
			break
		}
	}
	it.Caps = []string{protocol.CapTranscribe}
	if len(captionTracks(s, &o)) > 0 {
		it.Caps = append(it.Caps, protocol.CapCaptions)
	}

	if full {
		m := &protocol.Meta{Title: o.Title, Description: o.Description}
		m.Author = o.Artist
		if m.Author == "" {
			m.Author = o.Creator
		}
		if lang := o.Language; isLanguageTag(lang) {
			m.Language = lang
		}
		if t, ok := parseDate(o.Date); ok {
			m.PublishedAt = t
		}
		if *m != (protocol.Meta{}) {
			it.Meta = m
		}
	}
	return it, true
}

func label(o *upnp.Object) string {
	if o.Title != "" {
		return o.Title
	}
	return o.ID
}

// parseDate reads a dc:date — "2026-03-12", or a full date and time — as RFC 3339 in UTC.
func parseDate(s string) (string, bool) {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC().Format(time.RFC3339), true
		}
	}
	return "", false
}

func (p *Plugin) search(ctx context.Context, d *directory, query string, cursor *string, limit int) (any, error) {
	limit = pageSize(limit)
	query = strings.TrimSpace(query)
	page := protocol.ItemPage{Items: []protocol.Item{}}
	if query == "" {
		return page, nil
	}

	// The cursor is "<server index>:<starting index on that server>".
	serverIdx, start := 0, 0
	if cursor != nil {
		a, b, ok := strings.Cut(*cursor, ":")
		i, err1 := strconv.Atoi(a)
		j, err2 := strconv.Atoi(b)
		if !ok || err1 != nil || err2 != nil || i < 0 || j < 0 {
			return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "These results changed. Search again.")
		}
		serverIdx, start = i, j
	}

	servers, err := d.list(ctx, discoveryTTL)
	if err != nil || len(servers) == 0 {
		return nil, p.noServers(ctx, err)
	}

	searched := false
	deadline := time.Now().Add(fillBudget)
	for ; serverIdx < len(servers); serverIdx, start = serverIdx+1, 0 {
		s := servers[serverIdx]
		criteria, ok := p.searchCriteria(ctx, d, s, query)
		if !ok {
			continue // this server cannot search
		}
		searched = true
		for len(page.Items) < limit {
			want := limit - len(page.Items)
			res, err := d.net.Client().Search(ctx, s, rootObject, criteria, start, want)
			if err != nil {
				if ctx.Err() != nil {
					return nil, jsonrpc.NewError(jsonrpc.CodeCancelled, "Cancelled.")
				}
				// One server failing must not hide the others' results.
				log.Printf("search on one server failed: %v", redact(err))
				break
			}
			if full, next := appendItems(&page, res, limit, func(o upnp.Object) (protocol.Item, bool) {
				it, ok := toItem(d, s, o, false)
				return it, ok && it.Type == protocol.TypeFile
			}); full {
				cursor := strconv.Itoa(serverIdx) + ":" + strconv.Itoa(start+next)
				page.NextCursor = &cursor
				return page, nil
			}
			start += res.NumberReturned
			more := res.NumberReturned > 0 &&
				(start < res.TotalMatches || (res.TotalMatches == 0 && res.NumberReturned >= want))
			if !more {
				break
			}
			if len(page.Items) >= limit || time.Now().After(deadline) {
				next := strconv.Itoa(serverIdx) + ":" + strconv.Itoa(start)
				page.NextCursor = &next
				return page, nil
			}
		}
		if len(page.Items) >= limit && serverIdx+1 < len(servers) {
			next := strconv.Itoa(serverIdx+1) + ":0"
			page.NextCursor = &next
			return page, nil
		}
	}
	if !searched && cursor == nil {
		msg := "This media server cannot search. Browse its folders instead."
		if len(servers) > 1 {
			msg = "None of your media servers can search. Browse their folders instead."
		}
		return nil, jsonrpc.NewError(jsonrpc.CodeAccessDenied, msg)
	}
	return page, nil
}

// appendItems adds the usable objects of res to page, but never more than limit items in all. If
// the page fills up before res ends — a server that sent more than it was asked for — it returns
// true and the index in res of the first object left out, where the next page starts.
func appendItems(page *protocol.ItemPage, res *upnp.Page, limit int, convert func(upnp.Object) (protocol.Item, bool)) (bool, int) {
	for i, o := range res.Objects {
		it, ok := convert(o)
		if !ok {
			continue
		}
		if len(page.Items) == limit {
			return true, i
		}
		page.Items = append(page.Items, it)
	}
	return false, 0
}

// searchCriteria returns the search for query on s, or false if s cannot search by title.
func (p *Plugin) searchCriteria(ctx context.Context, d *directory, s *upnp.Server, query string) (string, bool) {
	caps, err := d.net.Client().SearchCapabilities(ctx, s)
	if err != nil {
		return "", false
	}
	all := slices.Contains(caps, "*")
	if !all && !slices.Contains(caps, "dc:title") {
		return "", false
	}
	if all || slices.Contains(caps, "upnp:class") {
		return upnp.SearchCriteria(query), true
	}
	return upnp.TitleCriteria(query), true
}

// server finds the server an item lives on.
func (p *Plugin) server(ctx context.Context, d *directory, udn string) (*upnp.Server, error) {
	s, err := d.lookup(ctx, udn)
	switch {
	case err == nil:
		return s, nil
	case ctx.Err() != nil:
		return nil, jsonrpc.NewError(jsonrpc.CodeCancelled, "Cancelled.")
	case errors.Is(err, errServerGone):
		return nil, jsonrpc.NewError(jsonrpc.CodeUnavailable,
			"This media server is not answering. Check that it is switched on and on your network.")
	}
	return nil, p.noServers(ctx, err)
}

// noServers is the error for a discovery that found nothing.
func (p *Plugin) noServers(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return jsonrpc.NewError(jsonrpc.CodeCancelled, "Cancelled.")
	}
	msg := msgNoServers
	if err != nil {
		msg = msgNoNetwork
	}
	p.markUnavailable(msg)
	return jsonrpc.NewError(jsonrpc.CodeUnavailable, msg)
}

// serverError turns a failed ContentDirectory call into an error for the host.
func (p *Plugin) serverError(ctx context.Context, d *directory, s *upnp.Server, err error) error {
	if ctx.Err() != nil {
		return jsonrpc.NewError(jsonrpc.CodeCancelled, "Cancelled.")
	}
	if upnp.IsNoSuchObject(err) {
		return errUnknownItem
	}
	var soapErr *upnp.SOAPError
	if errors.As(err, &soapErr) {
		log.Printf("media server refused a request: %v", err)
		return jsonrpc.NewError(jsonrpc.CodeAccessDenied, "The media server refused this request.")
	}
	var nerr net.Error
	if errors.As(err, &nerr) || errors.Is(err, errServerGone) {
		// The server may have moved to a new address: forget it, so the next request looks again.
		d.forget(s.UDN)
		log.Printf("media server not answering: %v", redact(err))
		msg := "The media server is not answering. Orbuzo will try again shortly."
		p.markUnavailable(msg)
		return jsonrpc.NewError(jsonrpc.CodeUnavailable, msg)
	}
	log.Printf("media server sent an answer this plugin could not read: %v", redact(err))
	return jsonrpc.NewError(jsonrpc.CodeAccessDenied, "The media server sent an answer this plugin could not read.")
}

func pageSize(limit int) int {
	if limit <= 0 {
		return defaultPageSize
	}
	return min(limit, maxPageSize)
}

// isLanguageTag reports whether s looks like a BCP 47 tag this plugin can pass on: "en", "pt-BR".
func isLanguageTag(s string) bool {
	lang, region, hasRegion := strings.Cut(s, "-")
	if len(lang) != 2 || !isLetters(lang) {
		return false
	}
	return !hasRegion || (len(region) == 2 && isLetters(region))
}

func isLetters(s string) bool {
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') {
			return false
		}
	}
	return s != ""
}
