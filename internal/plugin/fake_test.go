package plugin

// Test doubles: a fake media server that speaks enough ContentDirectory for the plugin, a fake
// network that "discovers" fake servers, a fake sink, and a fake host that drives the plugin over
// a real JSON-RPC connection.

import (
	"bufio"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orbuzo-ai/orbuzo-dlna/internal/jsonrpc"
	"github.com/orbuzo-ai/orbuzo-dlna/internal/upnp"
)

type fakeRes struct {
	path     string // served by the fake server; or a full URL to point elsewhere
	mime     string
	extra    string // the fourth protocolInfo field
	size     int64
	duration string
}

type fakeObj struct {
	id, parent string
	title      string
	class      string
	container  bool
	creator    string
	date       string
	res        []fakeRes
	captions   []string // sec:CaptionInfoEx paths, type srt
}

type fakeServer struct {
	t           *testing.T
	udn, name   string
	objects     []fakeObj
	files       map[string][]byte
	slowFile    string // this path is sent in parts, with pauses
	searchCaps  string
	ignoreCount bool // answer Browse and Search with everything, as some servers do

	srv *httptest.Server

	mu    sync.Mutex // guards calls, and searchCaps and slowFile once serving
	calls []string   // SOAP actions, in order
}

func newFakeServer(t *testing.T, udn, name string, objects []fakeObj) *fakeServer {
	f := &fakeServer{t: t, udn: udn, name: name, objects: objects, files: map[string][]byte{}, searchCaps: "dc:title,upnp:class"}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeServer) location() string { return f.srv.URL + "/desc.xml" }

func (f *fakeServer) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/desc.xml":
		fmt.Fprintf(w, `<?xml version="1.0"?><root xmlns="urn:schemas-upnp-org:device-1-0"><device>
<deviceType>urn:schemas-upnp-org:device:MediaServer:1</deviceType><friendlyName>%s</friendlyName><UDN>%s</UDN>
<serviceList><service><serviceType>urn:schemas-upnp-org:service:ContentDirectory:1</serviceType><controlURL>/ctl</controlURL></service></serviceList>
</device></root>`, html.EscapeString(f.name), f.udn)
	case r.URL.Path == "/ctl":
		f.control(w, r)
	default:
		data, ok := f.files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		f.mu.Lock()
		slow := r.URL.Path == f.slowFile
		f.mu.Unlock()
		if !slow {
			_, _ = w.Write(data)
			return
		}
		for i := 0; i < 3; i++ {
			part := data[i*len(data)/3 : (i+1)*len(data)/3]
			_, _ = w.Write(part)
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(700 * time.Millisecond):
			}
		}
	}
}

func (f *fakeServer) control(w http.ResponseWriter, r *http.Request) {
	action := strings.Trim(r.Header.Get("Soapaction"), `"`)
	action = action[strings.LastIndex(action, "#")+1:]
	f.mu.Lock()
	f.calls = append(f.calls, action)
	f.mu.Unlock()
	args := soapArgs(f.t, r.Body)

	switch action {
	case "GetSearchCapabilities":
		f.mu.Lock()
		caps := f.searchCaps
		f.mu.Unlock()
		f.respond(w, action, [][2]string{{"SearchCaps", caps}})
	case "Browse":
		if args["BrowseFlag"] == "BrowseMetadata" {
			for _, o := range f.objects {
				if o.id == args["ObjectID"] {
					f.respondPage(w, action, []fakeObj{o}, 1)
					return
				}
			}
			f.fault(w, 701, "No such object")
			return
		}
		var children []fakeObj
		for _, o := range f.objects {
			if o.parent == args["ObjectID"] {
				children = append(children, o)
			}
		}
		f.respondSlice(w, action, children, args)
	case "Search":
		crit := args["SearchCriteria"]
		i := strings.LastIndex(crit, `dc:title contains "`)
		if i < 0 {
			f.fault(w, 708, "Unsupported search criteria")
			return
		}
		text := strings.TrimSuffix(crit[i+len(`dc:title contains "`):], `"`)
		text = strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(text)
		var hits []fakeObj
		for _, o := range f.objects {
			if !o.container && strings.Contains(strings.ToLower(o.title), strings.ToLower(text)) {
				hits = append(hits, o)
			}
		}
		f.respondSlice(w, action, hits, args)
	default:
		f.fault(w, 401, "Invalid action")
	}
}

func (f *fakeServer) respondSlice(w http.ResponseWriter, action string, all []fakeObj, args map[string]string) {
	start, _ := strconv.Atoi(args["StartingIndex"])
	count, _ := strconv.Atoi(args["RequestedCount"])
	start = min(start, len(all))
	end := len(all)
	f.mu.Lock()
	ignoreCount := f.ignoreCount
	f.mu.Unlock()
	if count > 0 && !ignoreCount {
		end = min(start+count, len(all))
	}
	f.respondPage(w, action, all[start:end], len(all))
}

func (f *fakeServer) respondPage(w http.ResponseWriter, action string, objs []fakeObj, total int) {
	var d strings.Builder
	d.WriteString(`<DIDL-Lite xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/" xmlns:sec="http://www.sec.co.kr/">`)
	for _, o := range objs {
		tag := "item"
		if o.container {
			tag = "container"
		}
		fmt.Fprintf(&d, `<%s id="%s" parentID="%s" restricted="1"><dc:title>%s</dc:title><upnp:class>%s</upnp:class>`,
			tag, html.EscapeString(o.id), html.EscapeString(o.parent), html.EscapeString(o.title), o.class)
		if o.creator != "" {
			fmt.Fprintf(&d, `<dc:creator>%s</dc:creator>`, html.EscapeString(o.creator))
		}
		if o.date != "" {
			fmt.Fprintf(&d, `<dc:date>%s</dc:date>`, o.date)
		}
		for _, r := range o.res {
			attrs := fmt.Sprintf(` protocolInfo="http-get:*:%s:%s"`, r.mime, html.EscapeString(r.extra))
			if r.size > 0 {
				attrs += fmt.Sprintf(` size="%d"`, r.size)
			}
			if r.duration != "" {
				attrs += fmt.Sprintf(` duration="%s"`, r.duration)
			}
			fmt.Fprintf(&d, `<res%s>%s</res>`, attrs, html.EscapeString(f.url(r.path)))
		}
		for _, c := range o.captions {
			fmt.Fprintf(&d, `<sec:CaptionInfoEx sec:type="srt">%s</sec:CaptionInfoEx>`, html.EscapeString(f.url(c)))
		}
		fmt.Fprintf(&d, `</%s>`, tag)
	}
	d.WriteString(`</DIDL-Lite>`)
	f.respond(w, action, [][2]string{
		{"Result", d.String()},
		{"NumberReturned", strconv.Itoa(len(objs))},
		{"TotalMatches", strconv.Itoa(total)},
		{"UpdateID", "1"},
	})
}

func (f *fakeServer) url(path string) string {
	if strings.HasPrefix(path, "http") {
		return path
	}
	return f.srv.URL + path
}

func (f *fakeServer) respond(w http.ResponseWriter, action string, out [][2]string) {
	w.Header().Set("Content-Type", `text/xml; charset="utf-8"`)
	fmt.Fprintf(w, `<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:%sResponse xmlns:u="urn:schemas-upnp-org:service:ContentDirectory:1">`, action)
	for _, kv := range out {
		fmt.Fprintf(w, "<%s>%s</%s>", kv[0], html.EscapeString(kv[1]), kv[0])
	}
	fmt.Fprintf(w, `</u:%sResponse></s:Body></s:Envelope>`, action)
}

func (f *fakeServer) fault(w http.ResponseWriter, code int, desc string) {
	w.WriteHeader(http.StatusInternalServerError)
	fmt.Fprintf(w, `<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><s:Fault><faultcode>s:Client</faultcode><faultstring>UPnPError</faultstring><detail><UPnPError xmlns="urn:schemas-upnp-org:control-1-0"><errorCode>%d</errorCode><errorDescription>%s</errorDescription></UPnPError></detail></s:Fault></s:Body></s:Envelope>`, code, desc)
}

func (f *fakeServer) setSearchCaps(caps string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.searchCaps = caps
}

func (f *fakeServer) setSlow(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.slowFile = path
}

func (f *fakeServer) actions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// soapArgs reads the arguments of a SOAP request, by name.
func soapArgs(t *testing.T, body io.Reader) map[string]string {
	d := xml.NewDecoder(body)
	args := map[string]string{}
	depth := 0
	var name string
	for {
		tok, err := d.Token()
		if err != nil {
			return args
		}
		switch tt := tok.(type) {
		case xml.StartElement:
			depth++
			if depth == 4 { // Envelope > Body > Action > Argument
				name = tt.Name.Local
				args[name] = ""
			}
		case xml.CharData:
			if depth == 4 {
				args[name] += string(tt)
			}
		case xml.EndElement:
			depth--
		}
	}
}

// fakeNetwork "discovers" the fake servers it was given.
type fakeNetwork struct {
	mu       sync.Mutex
	servers  []*fakeServer
	unicasts []net.IP
	client   *upnp.Client
}

func newFakeNetwork(servers ...*fakeServer) *fakeNetwork {
	return &fakeNetwork{servers: servers, client: upnp.NewClient(5 * time.Second)}
}

func (n *fakeNetwork) Search(_ context.Context, unicast net.IP) ([]string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if unicast != nil {
		n.unicasts = append(n.unicasts, unicast)
	}
	var out []string
	for _, s := range n.servers {
		out = append(out, s.location())
	}
	return out, nil
}

func (n *fakeNetwork) Describe(ctx context.Context, location string) (*upnp.Server, error) {
	return n.client.Describe(ctx, location)
}

func (n *fakeNetwork) Client() *upnp.Client { return n.client }

func (n *fakeNetwork) unicastsSent() []net.IP {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]net.IP(nil), n.unicasts...)
}

func (n *fakeNetwork) set(servers ...*fakeServer) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.servers = servers
}

// fakeSink is the host's one-time upload address.
type fakeSink struct {
	srv   *httptest.Server
	token string

	mu     sync.Mutex
	got    []byte
	header http.Header
	status int // what to answer; 0 = 201
}

func newFakeSink(t *testing.T) *fakeSink {
	s := &fakeSink{token: "secret-token"}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.Header.Get("Authorization") != "Bearer "+s.token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.got, s.header = b, r.Header.Clone()
		if s.status != 0 {
			w.WriteHeader(s.status)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *fakeSink) received() ([]byte, http.Header) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.got, s.header
}

func (s *fakeSink) answer(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = status
}

func (s *fakeSink) spec() map[string]any {
	return map[string]any{
		"kind":     "http",
		"url":      s.srv.URL + "/in/abc",
		"headers":  map[string]string{"Authorization": "Bearer " + s.token},
		"max_size": 1 << 30,
	}
}

// fakeHost drives a plugin over a real JSON-RPC connection, the way Orbuzo does.
type fakeHost struct {
	t      *testing.T
	in     *io.PipeWriter
	nextID int

	mu       sync.Mutex
	waiting  map[int]chan map[string]any
	notified []map[string]any
}

func startPlugin(t *testing.T, n Network) *fakeHost {
	t.Helper()
	p := NewWithNetwork("1.2.3", n)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	conn := jsonrpc.NewConn(inR, outW, p.Handle)
	p.SetNotifier(conn)
	go func() { _ = conn.Serve(context.Background()); outW.Close() }()

	h := &fakeHost{t: t, in: inW, waiting: map[int]chan map[string]any{}}
	go func() {
		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 64*1024), jsonrpc.MaxMessage+1)
		for sc.Scan() {
			var m map[string]any
			if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
				t.Errorf("plugin wrote a line that is not JSON: %q", sc.Text())
				continue
			}
			h.mu.Lock()
			if id, ok := m["id"].(float64); ok {
				if ch := h.waiting[int(id)]; ch != nil {
					ch <- m
				}
			} else {
				h.notified = append(h.notified, m)
			}
			h.mu.Unlock()
		}
	}()
	t.Cleanup(func() { inW.Close() })
	return h
}

// send sends a request and returns its id and a channel for the answer.
func (h *fakeHost) send(method string, params any) (int, chan map[string]any) {
	h.t.Helper()
	h.mu.Lock()
	h.nextID++
	id := h.nextID
	ch := make(chan map[string]any, 1)
	h.waiting[id] = ch
	h.mu.Unlock()
	msg := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	line, _ := json.Marshal(msg)
	if _, err := h.in.Write(append(line, '\n')); err != nil {
		h.t.Fatal(err)
	}
	return id, ch
}

func (h *fakeHost) notify(method string, params any) {
	line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	_, _ = h.in.Write(append(line, '\n'))
}

func (h *fakeHost) wait(ch chan map[string]any) map[string]any {
	h.t.Helper()
	select {
	case m := <-ch:
		return m
	case <-time.After(20 * time.Second):
		h.t.Fatal("no answer from the plugin")
	}
	return nil
}

// call sends a request and decodes its result into out. It fails the test on an error answer.
func (h *fakeHost) call(method string, params, out any) {
	h.t.Helper()
	_, ch := h.send(method, params)
	m := h.wait(ch)
	if e, ok := m["error"]; ok {
		h.t.Fatalf("%s: error %v", method, e)
	}
	if out != nil {
		raw, _ := json.Marshal(m["result"])
		if err := json.Unmarshal(raw, out); err != nil {
			h.t.Fatalf("%s: decoding result: %v", method, err)
		}
	}
}

// callErr sends a request that must fail, and returns the error's code and message.
func (h *fakeHost) callErr(method string, params any) (int, string, map[string]any) {
	h.t.Helper()
	_, ch := h.send(method, params)
	m := h.wait(ch)
	e, ok := m["error"].(map[string]any)
	if !ok {
		h.t.Fatalf("%s: expected an error, got %v", method, m)
	}
	data, _ := e["data"].(map[string]any)
	return int(e["code"].(float64)), e["message"].(string), data
}

func (h *fakeHost) notifications(method string) []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []map[string]any
	for _, n := range h.notified {
		if n["method"] == method {
			out = append(out, n)
		}
	}
	return out
}
