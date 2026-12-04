package plugin

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/orbuzo-ai/orbuzo-dlna/internal/jsonrpc"
	"github.com/orbuzo-ai/orbuzo-dlna/internal/protocol"
)

const (
	nasUDN      = "uuid:nas"
	basementUDN = "uuid:basement"
)

// library returns two fake servers: a NAS with lectures, photos and a big folder, and a small one
// in the basement.
func library(t *testing.T) (*fakeServer, *fakeServer) {
	objects := []fakeObj{
		{id: "0", parent: "-1", title: "root", class: "object.container", container: true},
		{id: "1", parent: "0", title: "Lectures", class: "object.container.storageFolder", container: true},
		{id: "2", parent: "0", title: "Photos", class: "object.container.storageFolder", container: true},
		{id: "3", parent: "0", title: "Many", class: "object.container.storageFolder", container: true},
		{
			id: "1$1", parent: "1", title: "Lecture 1 — Why databases", class: "object.item.videoItem",
			creator: "Dr. A. Stone", date: "2026-02-03",
			res: []fakeRes{
				{path: "/files/lec1.mp4", mime: "video/mp4", extra: "DLNA.ORG_PN=AVC;DLNA.ORG_CI=0", size: 1000, duration: "0:10:00"},
				{path: "/files/lec1.mp3", mime: "audio/mpeg", extra: "DLNA.ORG_PN=MP3;DLNA.ORG_CI=1", size: 300},
				{path: "/files/lec1.en.srt", mime: "text/srt", extra: "*"},
			},
			captions: []string{"/files/lec1.en.srt", "/files/lec1.de.srt"},
		},
		{
			id: "1$2", parent: "1", title: "Lecture 2 — Query planning", class: "object.item.audioItem",
			res: []fakeRes{{path: "/files/lec2.m4a", mime: "audio/mp4", extra: "*", size: 5000, duration: "0:01:00"}},
		},
		{
			id: "1$3", parent: "1", title: "Whiteboard", class: "object.item.imageItem.photo",
			res: []fakeRes{{path: "/files/board.jpg", mime: "image/jpeg", extra: "*"}},
		},
		{
			// A hostile server pointing at a service on the user's own computer.
			id: "1$4", parent: "1", title: "Lecture 4 — Sneaky", class: "object.item.videoItem",
			res: []fakeRes{{path: "http://127.0.0.2:9/secret", mime: "video/mp4", extra: "*"}},
		},
	}
	for i := 1; i <= 300; i++ {
		o := fakeObj{id: fmt.Sprintf("3$%d", i), parent: "3", title: fmt.Sprintf("Track %03d", i), class: "object.item.audioItem.musicTrack",
			res: []fakeRes{{path: fmt.Sprintf("/files/t%d.mp3", i), mime: "audio/mpeg", extra: "*"}}}
		if i%6 == 0 { // every sixth is a photo: 50 photos, 250 tracks
			o.class = "object.item.imageItem"
			o.res[0].mime = "image/jpeg"
		}
		objects = append(objects, o)
	}
	nas := newFakeServer(t, nasUDN, "Living room NAS", objects)
	nas.files["/files/lec1.mp4"] = []byte(strings.Repeat("v", 1000))
	nas.files["/files/lec1.mp3"] = []byte(strings.Repeat("a", 300))
	nas.files["/files/lec1.en.srt"] = []byte("1\r\n00:00:00,000 --> 00:00:02,000\r\nHello\r\n")
	nas.files["/files/lec1.de.srt"] = []byte("1\r\n00:00:00,000 --> 00:00:02,000\r\nHallo\r\n")
	nas.files["/files/lec2.m4a"] = []byte(strings.Repeat("m", 5000))

	basement := newFakeServer(t, basementUDN, "Basement", []fakeObj{
		{id: "0", parent: "-1", title: "root", class: "object.container", container: true},
		{id: "a", parent: "0", title: "Old lecture", class: "object.item.audioItem",
			res: []fakeRes{{path: "/files/old.mp3", mime: "audio/mpeg", extra: "*", size: 10}}},
	})
	basement.files["/files/old.mp3"] = []byte("0123456789")
	return nas, basement
}

func setUp(t *testing.T, server any) (*fakeHost, *fakeServer, *fakeServer, *fakeNetwork) {
	t.Helper()
	nas, basement := library(t)
	n := newFakeNetwork(nas, basement)
	h := startPlugin(t, n)
	var st protocol.Status
	h.call("setOptions", map[string]any{"server": server}, &st)
	if st.Status != protocol.StatusReady {
		t.Fatalf("setOptions: status %+v", st)
	}
	return h, nas, basement, n
}

func ids(items []protocol.Item) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.ID
	}
	return out
}

func strp(s string) *string { return &s }

func TestInfo(t *testing.T) {
	h := startPlugin(t, newFakeNetwork())
	var info protocol.SourceTypeInfo
	h.call("getSourceTypeInfo", map[string]any{"protocol": "1.0"}, &info)
	if info.About.ID != "orbuzo.dlna" || info.Versions.Protocol != "1.0" || info.Versions.SourceType != "1.2.3" {
		t.Errorf("info: %+v", info)
	}
	if !strings.HasPrefix(info.About.URL, "https://github.com/") || len(info.About.Description) > 300 || len(info.About.Name) > 64 {
		t.Errorf("about breaks the protocol's rules: %+v", info.About)
	}
	if len(info.Options) != 1 || info.Options[0].Name != "server" || info.Options[0].Type != protocol.TypeString {
		t.Errorf("options: %+v", info.Options)
	}
	if len(info.Features) != 1 || info.Features[0] != protocol.FeatureSearch {
		t.Errorf("features: %v", info.Features)
	}
}

func TestBeforeSetOptions(t *testing.T) {
	h := startPlugin(t, newFakeNetwork())
	var st protocol.Status
	h.call("ping", nil, &st)
	if st.Status != protocol.StatusNotConfigured {
		t.Errorf("ping: %+v", st)
	}
	for _, m := range []string{"getItems", "getItem", "search", "getCaptions", "download"} {
		if code, _, _ := h.callErr(m, map[string]any{"id": "x"}); code != jsonrpc.CodeNotConfigured {
			t.Errorf("%s before setOptions: code %d", m, code)
		}
	}
	if code, _, _ := h.callErr("noSuchMethod", nil); code != jsonrpc.CodeMethodNotFound {
		t.Errorf("unknown method: code %d", code)
	}
}

func TestEveryServer(t *testing.T) {
	h, _, _, _ := setUp(t, nil)

	var top protocol.ItemPage
	h.call("getItems", map[string]any{"parent_id": nil}, &top)
	if got := ids(top.Items); strings.Join(got, ",") != basementUDN+"|0,"+nasUDN+"|0" {
		t.Fatalf("top: %v", got)
	}
	if top.Items[1].Label != "Living room NAS" || top.Items[1].Type != protocol.TypeFolder || top.Items[1].ParentID != nil {
		t.Errorf("server folder: %+v", top.Items[1])
	}

	var folders protocol.ItemPage
	h.call("getItems", map[string]any{"parent_id": nasUDN + "|0"}, &folders)
	if got := ids(folders.Items); strings.Join(got, ",") != nasUDN+"|1,"+nasUDN+"|2,"+nasUDN+"|3" {
		t.Fatalf("NAS folders: %v", got)
	}
	if p := folders.Items[0].ParentID; p == nil || *p != nasUDN+"|0" {
		t.Errorf("a server's folder's parent is the server: %v", p)
	}

	var lectures protocol.ItemPage
	h.call("getItems", map[string]any{"parent_id": nasUDN + "|1"}, &lectures)
	// The photo and the item pointing at this computer are left out.
	if got := ids(lectures.Items); strings.Join(got, ",") != nasUDN+"|1$1,"+nasUDN+"|1$2" {
		t.Fatalf("lectures: %v", got)
	}
	lec1, lec2 := lectures.Items[0], lectures.Items[1]
	if strings.Join(lec1.Caps, ",") != "stt,cc" || strings.Join(lec2.Caps, ",") != "stt" {
		t.Errorf("caps: %v / %v", lec1.Caps, lec2.Caps)
	}
	if lec1.Mime != "video/mp4" || lec1.Size == nil || *lec1.Size != 1000 {
		t.Errorf("the listing shows the original file: %+v", lec1)
	}
	if lec1.DurationMS == nil || *lec1.DurationMS != 600000 {
		t.Errorf("duration: %v", lec1.DurationMS)
	}
	if lec1.ParentID == nil || *lec1.ParentID != nasUDN+"|1" {
		t.Errorf("parent: %v", lec1.ParentID)
	}
}

func TestOneServerByName(t *testing.T) {
	h, _, _, _ := setUp(t, "  living ROOM nas ")
	var top protocol.ItemPage
	h.call("getItems", map[string]any{"parent_id": nil}, &top)
	if got := ids(top.Items); strings.Join(got, ",") != nasUDN+"|1,"+nasUDN+"|2,"+nasUDN+"|3" {
		t.Fatalf("one server's folders are the top of the source: %v", got)
	}
	if top.Items[0].ParentID != nil {
		t.Errorf("top folders have no parent: %v", *top.Items[0].ParentID)
	}
}

func TestOneServerByDescriptionURL(t *testing.T) {
	nas, basement := library(t)
	h := startPlugin(t, newFakeNetwork(nas, basement))
	var st protocol.Status
	h.call("setOptions", map[string]any{"server": basement.location()}, &st)
	var top protocol.ItemPage
	h.call("getItems", map[string]any{"parent_id": nil}, &top)
	if got := ids(top.Items); strings.Join(got, ",") != basementUDN+"|a" {
		t.Fatalf("top: %v", got)
	}
}

func TestServerByAddressAsksItDirectly(t *testing.T) {
	_, _, _, n := setUp(t, "127.0.0.1")
	if u := n.unicastsSent(); len(u) == 0 || u[0].String() != "127.0.0.1" {
		t.Errorf("a typed address must also get a unicast search: %v", u)
	}
}

func TestUnknownServerIsAFieldError(t *testing.T) {
	nas, _ := library(t)
	h := startPlugin(t, newFakeNetwork(nas))
	code, _, data := h.callErr("setOptions", map[string]any{"server": "Kitchen"})
	if code != jsonrpc.CodeInvalidParams {
		t.Fatalf("code %d", code)
	}
	if fields, _ := data["fields"].(map[string]any); fields["server"] == nil {
		t.Errorf("the message must be on the server field: %v", data)
	}
}

func TestNoServersThenOneAppears(t *testing.T) {
	nas, _ := library(t)
	n := newFakeNetwork()
	h := startPlugin(t, n)
	var st protocol.Status
	h.call("setOptions", map[string]any{"server": nil}, &st)
	if st.Status != protocol.StatusUnavailable || st.Message == "" {
		t.Fatalf("an empty network: %+v", st)
	}
	if code, _, _ := h.callErr("getItems", map[string]any{"parent_id": nil}); code != jsonrpc.CodeUnavailable {
		t.Errorf("code %d", code)
	}

	n.set(nas)
	var top protocol.ItemPage
	h.call("getItems", map[string]any{"parent_id": nil}, &top)
	if len(top.Items) != 1 {
		t.Fatalf("top: %v", ids(top.Items))
	}
	changes := h.notifications("statusChanged")
	if len(changes) == 0 || changes[len(changes)-1]["params"].(map[string]any)["status"] != "ready" {
		t.Errorf("the plugin must say when the source is ready again: %v", changes)
	}
}

func TestPagingSkipsWhatCannotBeImported(t *testing.T) {
	h, _, _, _ := setUp(t, "Living room NAS")
	seen := map[string]bool{}
	var cursor *string
	pages := 0
	for {
		var page protocol.ItemPage
		h.call("getItems", map[string]any{"parent_id": nasUDN + "|3", "limit": 100, "cursor": cursor}, &page)
		pages++
		if len(page.Items) > 100 {
			t.Fatalf("page of %d items, over the limit", len(page.Items))
		}
		for _, it := range page.Items {
			if seen[it.ID] {
				t.Fatalf("%s listed twice", it.ID)
			}
			seen[it.ID] = true
		}
		if page.NextCursor == nil {
			break
		}
		cursor = page.NextCursor
		if pages > 10 {
			t.Fatal("paging does not end")
		}
	}
	if len(seen) != 250 || pages != 3 {
		t.Errorf("got %d items in %d pages, want 250 in 3", len(seen), pages)
	}
}

func TestServerThatSendsTooMuch(t *testing.T) {
	h, nas, _, _ := setUp(t, "Living room NAS")
	nas.mu.Lock()
	nas.ignoreCount = true
	nas.mu.Unlock()
	seen := map[string]bool{}
	var cursor *string
	for i := 0; i < 10; i++ {
		var page protocol.ItemPage
		h.call("getItems", map[string]any{"parent_id": nasUDN + "|3", "limit": 100, "cursor": cursor}, &page)
		if len(page.Items) > 100 {
			t.Fatalf("page of %d items, over the limit", len(page.Items))
		}
		for _, it := range page.Items {
			if seen[it.ID] {
				t.Fatalf("%s listed twice", it.ID)
			}
			seen[it.ID] = true
		}
		if page.NextCursor == nil {
			break
		}
		cursor = page.NextCursor
	}
	if len(seen) != 250 {
		t.Errorf("got %d items, want 250", len(seen))
	}
}

func TestGetItem(t *testing.T) {
	h, _, _, _ := setUp(t, nil)
	var it protocol.Item
	h.call("getItem", map[string]any{"id": nasUDN + "|1$1"}, &it)
	if it.Meta == nil || it.Meta.Title != "Lecture 1 — Why databases" || it.Meta.Author != "Dr. A. Stone" ||
		it.Meta.PublishedAt != "2026-02-03T00:00:00Z" {
		t.Errorf("meta: %+v", it.Meta)
	}

	var srv protocol.Item
	h.call("getItem", map[string]any{"id": nasUDN + "|0"}, &srv)
	if srv.Label != "Living room NAS" || srv.Type != protocol.TypeFolder {
		t.Errorf("a server: %+v", srv)
	}

	// Not importable, but still described.
	var sneaky protocol.Item
	h.call("getItem", map[string]any{"id": nasUDN + "|1$4"}, &sneaky)
	if len(sneaky.Caps) != 0 {
		t.Errorf("an item whose only file is on this computer has no caps: %+v", sneaky)
	}

	for _, id := range []string{nasUDN + "|nope", "no-separator", "uuid:unknown|1"} {
		code, _, _ := h.callErr("getItem", map[string]any{"id": id})
		if code != jsonrpc.CodeNotFound && code != jsonrpc.CodeUnavailable {
			t.Errorf("getItem %q: code %d", id, code)
		}
	}
}

func TestSearch(t *testing.T) {
	h, _, basement, _ := setUp(t, nil)
	basement.setSearchCaps("") // the basement server cannot search
	var page protocol.ItemPage
	h.call("search", map[string]any{"query": "LECTURE", "limit": 50}, &page)
	got := ids(page.Items)
	if strings.Join(got, ",") != nasUDN+"|1$1,"+nasUDN+"|1$2" {
		t.Errorf("search: %v", got)
	}

	var empty protocol.ItemPage
	h.call("search", map[string]any{"query": "   "}, &empty)
	if len(empty.Items) != 0 {
		t.Errorf("an empty query finds nothing: %v", ids(empty.Items))
	}

	// Paging across a server's results.
	seen := 0
	var cursor *string
	for i := 0; i < 10; i++ {
		var p protocol.ItemPage
		h.call("search", map[string]any{"query": "track", "limit": 100, "cursor": cursor}, &p)
		seen += len(p.Items)
		if p.NextCursor == nil {
			break
		}
		cursor = p.NextCursor
	}
	if seen != 250 {
		t.Errorf("search paging found %d tracks, want 250", seen)
	}
}

func TestSearchOnAServerThatCannot(t *testing.T) {
	h, _, basement, _ := setUp(t, "Basement")
	basement.setSearchCaps("")
	if code, msg, _ := h.callErr("search", map[string]any{"query": "x"}); code != jsonrpc.CodeAccessDenied || msg == "" {
		t.Errorf("code %d, %q", code, msg)
	}
}

func TestCaptions(t *testing.T) {
	h, _, _, _ := setUp(t, nil)
	var c protocol.Captions
	h.call("getCaptions", map[string]any{"id": nasUDN + "|1$1"}, &c)
	if len(c.Tracks) != 2 {
		t.Fatalf("tracks: %+v", c.Tracks)
	}
	en, de := c.Tracks[0], c.Tracks[1]
	if en.ID != "srt-1" || en.Format != "srt" || en.Language == nil || *en.Language != "en" {
		t.Errorf("en: %+v", en)
	}
	if de.ID != "srt-2" || de.Language == nil || *de.Language != "de" {
		t.Errorf("de: %+v", de)
	}

	var again protocol.Captions
	h.call("getCaptions", map[string]any{"id": nasUDN + "|1$1"}, &again)
	if again.Tracks[0].ID != en.ID || again.Tracks[1].ID != de.ID {
		t.Error("track ids must be the same on every call")
	}

	var none protocol.Captions
	h.call("getCaptions", map[string]any{"id": nasUDN + "|1$2"}, &none)
	if none.Tracks == nil || len(none.Tracks) != 0 {
		t.Errorf("no captions is an empty list: %+v", none)
	}
}

func TestDownloadPicksTheAudio(t *testing.T) {
	h, _, _, _ := setUp(t, nil)
	sink := newFakeSink(t)
	var d protocol.Downloaded
	h.call("download", map[string]any{"id": nasUDN + "|1$1", "track": nil, "sink": sink.spec()}, &d)
	got, header := sink.received()
	if string(got) != strings.Repeat("a", 300) {
		t.Errorf("the sink got %d bytes of %q…", len(got), string(got[:min(5, len(got))]))
	}
	if d.FileName != "Lecture 1 — Why databases.mp3" || d.Mime != "audio/mpeg" || d.Size != 300 {
		t.Errorf("downloaded: %+v", d)
	}
	if header.Get("Content-Type") != "audio/mpeg" || header.Get("Content-Length") != "300" {
		t.Errorf("PUT headers: %v", header)
	}
}

func TestDownloadCaptionTrack(t *testing.T) {
	h, _, _, _ := setUp(t, nil)
	sink := newFakeSink(t)
	var d protocol.Downloaded
	h.call("download", map[string]any{"id": nasUDN + "|1$1", "track": "srt-2", "sink": sink.spec()}, &d)
	if got, _ := sink.received(); !strings.Contains(string(got), "Hallo") {
		t.Errorf("sink got %q", got)
	}
	if d.FileName != "Lecture 1 — Why databases.de.srt" {
		t.Errorf("file name: %q", d.FileName)
	}
	if code, _, _ := h.callErr("download", map[string]any{"id": nasUDN + "|1$1", "track": "srt-9", "sink": sink.spec()}); code != jsonrpc.CodeNotFound {
		t.Errorf("unknown track: code %d", code)
	}
}

func TestDownloadRefusals(t *testing.T) {
	h, _, _, _ := setUp(t, nil)
	sink := newFakeSink(t)

	remote := sink.spec()
	remote["url"] = "http://192.168.1.5:5000/in/abc"
	if code, _, _ := h.callErr("download", map[string]any{"id": nasUDN + "|1$2", "sink": remote}); code != jsonrpc.CodeInvalidParams {
		t.Errorf("a sink on another computer: code %d", code)
	}
	pipe := sink.spec()
	pipe["kind"] = "pipe"
	if code, _, _ := h.callErr("download", map[string]any{"id": nasUDN + "|1$2", "sink": pipe}); code != jsonrpc.CodeInvalidParams {
		t.Errorf("an unknown sink kind: code %d", code)
	}
	if code, _, _ := h.callErr("download", map[string]any{"id": nasUDN + "|1", "sink": sink.spec()}); code != jsonrpc.CodeInvalidParams {
		t.Errorf("a folder: code %d", code)
	}
	if code, _, _ := h.callErr("download", map[string]any{"id": nasUDN + "|1$4", "sink": sink.spec()}); code != jsonrpc.CodeAccessDenied {
		t.Errorf("a file on this computer: code %d", code)
	}
	if got, _ := sink.received(); got != nil {
		t.Error("nothing may reach the sink")
	}

	sink.answer(413)
	if code, _, _ := h.callErr("download", map[string]any{"id": nasUDN + "|1$2", "sink": sink.spec()}); code != jsonrpc.CodeAccessDenied {
		t.Errorf("a sink that says too large: code %d", code)
	}
}

func TestDownloadProgressAndCancel(t *testing.T) {
	h, nas, _, _ := setUp(t, nil)
	nas.setSlow("/files/lec2.m4a")
	sink := newFakeSink(t)

	var d protocol.Downloaded
	h.call("download", map[string]any{"id": nasUDN + "|1$2", "sink": sink.spec()}, &d)
	if got, _ := sink.received(); d.Size != 5000 || len(got) != 5000 {
		t.Errorf("size %d, sink got %d", d.Size, len(got))
	}
	progress := h.notifications("progress")
	if len(progress) == 0 {
		t.Fatal("a slow download must send progress")
	}
	if p := progress[0]["params"].(map[string]any); p["request_id"] == nil || p["percent"] == nil {
		t.Errorf("progress: %v", p)
	}

	id, ch := h.send("download", map[string]any{"id": nasUDN + "|1$2", "sink": sink.spec()})
	time.Sleep(300 * time.Millisecond)
	h.notify("$/cancelRequest", map[string]any{"id": id})
	m := h.wait(ch)
	if e, ok := m["error"].(map[string]any); !ok || e["code"].(float64) != jsonrpc.CodeCancelled {
		t.Errorf("cancelled download: %v", m)
	}
}

func TestParentIDs(t *testing.T) {
	all := &directory{filter: serverFilter{}}
	flat := &directory{filter: serverFilter{raw: "NAS"}}
	cases := []struct {
		d              *directory
		object, parent string
		want           *string
	}{
		{all, "0", "-1", nil},
		{all, "1", "0", strp("u|0")},
		{all, "1$1", "1", strp("u|1")},
		{flat, "1", "0", nil},
		{flat, "1$1", "1", strp("u|1")},
	}
	for _, c := range cases {
		got := c.d.parentOf("u", c.object, c.parent)
		if (got == nil) != (c.want == nil) || (got != nil && *got != *c.want) {
			t.Errorf("parentOf(%s, %s), flat=%v: %v", c.object, c.parent, c.d.flat(), got)
		}
	}
}

func TestItemIDRoundTrip(t *testing.T) {
	for _, s := range []string{"uuid:a|0", "uuid:a|64$1$2", "uuid:a|x|y"} {
		id, ok := parseItemID(s)
		if !ok || id.String() != s {
			t.Errorf("%q: %+v %v", s, id, ok)
		}
	}
	for _, s := range []string{"", "|1", "uuid:a|", "nobar"} {
		if _, ok := parseItemID(s); ok {
			t.Errorf("%q must not parse", s)
		}
	}
}

func TestFileName(t *testing.T) {
	cases := []struct{ label, url, mime, want string }{
		{"Talk", "http://h/MediaItems/22.mp3", "audio/mpeg", "Talk.mp3"},
		{"Talk.mp3", "http://h/MediaItems/22.mp3", "audio/mpeg", "Talk.mp3"},
		{"Talk", "http://h/stream?id=4", "audio/mp4", "Talk.m4a"},
		{"Talk", "http://h/x.m4a", "audio/mp4", "Talk.m4a"},
		{"Talk", "http://h/x", "application/x-unknown", "Talk"},
	}
	for _, c := range cases {
		if got := fileName(c.label, c.url, c.mime); got != c.want {
			t.Errorf("fileName(%q, %q, %q) = %q, want %q", c.label, c.url, c.mime, got, c.want)
		}
	}
}
