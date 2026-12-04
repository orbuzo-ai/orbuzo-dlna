package upnp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestParseActionResponseAndDIDL(t *testing.T) {
	data, err := os.ReadFile("testdata/minidlna-browse.xml")
	if err != nil {
		t.Fatal(err)
	}
	out, err := parseActionResponse(data, "BrowseResponse")
	if err != nil {
		t.Fatal(err)
	}
	if out["NumberReturned"] != "4" || out["TotalMatches"] != "9" {
		t.Fatalf("counts: %q %q", out["NumberReturned"], out["TotalMatches"])
	}

	objects, err := ParseDIDL(out["Result"])
	if err != nil {
		t.Fatal(err)
	}
	if len(objects) != 4 {
		t.Fatalf("got %d objects, want 4", len(objects))
	}

	folder := objects[0]
	if !folder.IsContainer || folder.ID != "64$0" || folder.Title != "Lectures & talks" {
		t.Errorf("folder: %+v", folder)
	}
	if folder.ChildCount == nil || *folder.ChildCount != 3 {
		t.Errorf("folder child count: %v", folder.ChildCount)
	}

	video := objects[1]
	if video.IsContainer || video.Title != "Lecture 2 — Query planning" || video.Creator != "Dr. A. Stone" {
		t.Errorf("video: %+v", video)
	}
	if len(video.Resources) != 2 {
		t.Fatalf("video resources: %+v", video.Resources)
	}
	r := video.Resources[0]
	if r.ProtocolInfo.Mime != "video/mp4" || r.ProtocolInfo.Protocol != "http-get" || r.ProtocolInfo.Converted() {
		t.Errorf("video protocolInfo: %+v", r.ProtocolInfo)
	}
	if r.Size == nil || *r.Size != 41943040 {
		t.Errorf("video size: %v", r.Size)
	}
	if r.Duration == nil || *r.Duration != time.Hour+2*time.Minute+5*time.Second {
		t.Errorf("video duration: %v", r.Duration)
	}
	if len(video.Captions) != 1 || video.Captions[0].Type != "srt" {
		t.Errorf("video captions: %+v", video.Captions)
	}

	// &nbsp; is not an XML entity, but servers send it.
	audio := objects[3]
	if audio.Title != "Interview\u00a01" || audio.Artist != "Two Readers" {
		t.Errorf("audio: %+v", audio)
	}
}

func TestParseFault(t *testing.T) {
	body := `<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><s:Fault>
<faultcode>s:Client</faultcode><faultstring>UPnPError</faultstring><detail>
<UPnPError xmlns="urn:schemas-upnp-org:control-1-0"><errorCode>701</errorCode><errorDescription>No such object</errorDescription></UPnPError>
</detail></s:Fault></s:Body></s:Envelope>`
	f := parseFault([]byte(body))
	if f == nil || f.Code != 701 {
		t.Fatalf("fault: %+v", f)
	}
	if !IsNoSuchObject(f) {
		t.Error("701 should be IsNoSuchObject")
	}
	if parseFault([]byte("<html>oops</html>")) != nil {
		t.Error("an HTML page is not a fault")
	}
}

func TestParseDuration(t *testing.T) {
	tests := []struct {
		in   string
		want time.Duration
		ok   bool
	}{
		{"0:00:05", 5 * time.Second, true},
		{"1:02:05.000", time.Hour + 2*time.Minute + 5*time.Second, true},
		{"0:05:20.5", 5*time.Minute + 20*time.Second + 500*time.Millisecond, true},
		{"0:00:01.1/4", time.Second + 250*time.Millisecond, true},
		{"12:00:00", 12 * time.Hour, true},
		{"", 0, false},
		{"5", 0, false},
		{"0:61:00", 0, false},
		{"a:b:c", 0, false},
	}
	for _, tt := range tests {
		got, ok := ParseDuration(tt.in)
		if ok != tt.ok || got != tt.want {
			t.Errorf("ParseDuration(%q) = %v, %v; want %v, %v", tt.in, got, ok, tt.want, tt.ok)
		}
	}
}

func TestParseProtocolInfo(t *testing.T) {
	p := ParseProtocolInfo("http-get:*:Audio/MPEG; charset=x:DLNA.ORG_PN=MP3;DLNA.ORG_CI=1")
	if p.Protocol != "http-get" || p.Mime != "audio/mpeg" || !p.Converted() {
		t.Errorf("got %+v", p)
	}
	if p := ParseProtocolInfo("garbage"); p.Mime != "" || p.Protocol != "garbage" {
		t.Errorf("garbage: %+v", p)
	}
}

func TestSearchCriteriaQuotes(t *testing.T) {
	got := TitleCriteria(`say "hi" \ bye`)
	want := `dc:title contains "say \"hi\" \\ bye"`
	if got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	if !strings.HasSuffix(SearchCriteria("x"), ` and dc:title contains "x"`) {
		t.Errorf("SearchCriteria: %s", SearchCriteria("x"))
	}
}

func TestParseDescription(t *testing.T) {
	// A NAS whose media server is an embedded device, with a URLBase and a relative control URL.
	doc := `<?xml version="1.0" encoding="ISO-8859-1"?>
<root xmlns="urn:schemas-upnp-org:device-1-0">
  <URLBase>http://192.168.1.20:9000/</URLBase>
  <device>
    <deviceType>urn:schemas-upnp-org:device:Basic:1</deviceType>
    <friendlyName>NAS</friendlyName>
    <UDN>uuid:root</UDN>
    <deviceList><device>
      <deviceType>urn:schemas-upnp-org:device:MediaServer:1</deviceType>
      <friendlyName>Caf` + "\xe9" + ` media</friendlyName>
      <manufacturer>Example</manufacturer>
      <UDN>uuid:media-1</UDN>
      <serviceList>
        <service><serviceType>urn:schemas-upnp-org:service:ConnectionManager:1</serviceType><controlURL>/cm</controlURL></service>
        <service><serviceType>urn:schemas-upnp-org:service:ContentDirectory:2</serviceType><controlURL>cd/control</controlURL></service>
      </serviceList>
    </device></deviceList>
  </device>
</root>`
	loc, _ := url.Parse("http://192.168.1.20:5000/desc.xml")
	s, err := parseDescription(strings.NewReader(doc), loc)
	if err != nil {
		t.Fatal(err)
	}
	if s.UDN != "uuid:media-1" || s.FriendlyName != "Café media" {
		t.Errorf("server: %+v", s)
	}
	if s.ContentDirectory.ControlURL != "http://192.168.1.20:9000/cd/control" {
		t.Errorf("control URL: %s", s.ContentDirectory.ControlURL)
	}
	if s.ContentDirectory.Type != "urn:schemas-upnp-org:service:ContentDirectory:2" {
		t.Errorf("service type: %s", s.ContentDirectory.Type)
	}
	if s.Host() != "192.168.1.20" {
		t.Errorf("host: %s", s.Host())
	}

	_, err = parseDescription(strings.NewReader(`<root><device><UDN>uuid:x</UDN></device></root>`), loc)
	if err != ErrNotMediaServer {
		t.Errorf("a device without ContentDirectory: err = %v", err)
	}
}

func TestSSDPResponse(t *testing.T) {
	msg := "HTTP/1.1 200 OK\r\nCACHE-CONTROL: max-age=1800\r\nEXT:\r\n" +
		"LOCATION: http://192.168.1.20:8200/rootDesc.xml\r\nSERVER: Linux UPnP/1.0 MiniDLNA/1.3\r\n" +
		"ST: urn:schemas-upnp-org:device:MediaServer:1\r\nUSN: uuid:4d696e69::urn:schemas-upnp-org:device:MediaServer:1\r\n\r\n"
	r, ok := parseResponse([]byte(msg))
	if !ok || r.Location != "http://192.168.1.20:8200/rootDesc.xml" || !strings.HasPrefix(r.USN, "uuid:4d696e69") {
		t.Fatalf("got %+v, %v", r, ok)
	}
	if _, ok := parseResponse([]byte("NOTIFY * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\n\r\n")); ok {
		t.Error("a NOTIFY is not a search answer")
	}
	if _, ok := parseResponse([]byte("HTTP/1.1 200 OK\r\nLOCATION: file:///etc/passwd\r\n\r\n")); ok {
		t.Error("a non-HTTP location must be refused")
	}

	req := string(msearch("239.255.255.250:1900", MediaServerType, 2))
	for _, want := range []string{"M-SEARCH * HTTP/1.1\r\n", "MAN: \"ssdp:discover\"\r\n", "MX: 2\r\n", "ST: " + MediaServerType + "\r\n"} {
		if !strings.Contains(req, want) {
			t.Errorf("M-SEARCH lacks %q:\n%s", want, req)
		}
	}
	if !strings.HasSuffix(req, "\r\n\r\n") {
		t.Error("M-SEARCH must end with an empty line")
	}
}

func TestClientBrowseAgainstServer(t *testing.T) {
	data, err := os.ReadFile("testdata/minidlna-browse.xml")
	if err != nil {
		t.Fatal(err)
	}
	var gotAction, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAction = r.Header.Get("Soapaction")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", `text/xml; charset="utf-8"`)
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	s := &Server{UDN: "uuid:x", ContentDirectory: Service{
		Type:       "urn:schemas-upnp-org:service:ContentDirectory:1",
		ControlURL: srv.URL + "/ctl",
	}}
	page, err := NewClient(5*time.Second).Browse(context.Background(), s, "64", BrowseDirectChildren, 0, 4)
	if err != nil {
		t.Fatal(err)
	}
	if page.NumberReturned != 4 || page.TotalMatches != 9 || len(page.Objects) != 4 {
		t.Errorf("page: %d %d %d", page.NumberReturned, page.TotalMatches, len(page.Objects))
	}
	if gotAction != `"urn:schemas-upnp-org:service:ContentDirectory:1#Browse"` {
		t.Errorf("SOAPACTION: %s", gotAction)
	}
	for _, want := range []string{"<ObjectID>64</ObjectID>", "<BrowseFlag>BrowseDirectChildren</BrowseFlag>", "<RequestedCount>4</RequestedCount>"} {
		if !strings.Contains(gotBody, want) {
			t.Errorf("request lacks %s:\n%s", want, gotBody)
		}
	}
}
