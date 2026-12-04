package upnp

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// userAgent is sent with every request. It names the plugin, not the user or their computer.
const userAgent = "UPnP/1.1 OrbuzoDLNA/1"

// Size limits for what a server sends back. A real device description is a few kilobytes, and a
// Browse answer for a page of items well under a megabyte; anything far larger is a broken or
// hostile server.
const (
	maxDescription = 1 << 20  // 1 MiB
	maxSOAPAnswer  = 16 << 20 // 16 MiB
)

// ErrNotMediaServer is returned by Describe for a device that has no ContentDirectory service.
var ErrNotMediaServer = errors.New("the device is not a media server")

// Server is one media server on the network: what its device description says, resolved to
// absolute URLs.
type Server struct {
	UDN          string // unique device name, "uuid:…": stable for the life of the device
	FriendlyName string // the name its owner gave it, "Living room NAS"
	Manufacturer string
	ModelName    string
	Location     string // the device description URL
	// ContentDirectory is the service this package talks to.
	ContentDirectory Service
}

// Host returns the host name or IP address of the server's description URL.
func (s *Server) Host() string {
	u, err := url.Parse(s.Location)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// Service is one UPnP service of a device.
type Service struct {
	Type       string // "urn:schemas-upnp-org:service:ContentDirectory:1"
	ControlURL string // absolute; SOAP actions are POSTed here
}

// Client fetches descriptions and calls services. The zero value is not usable; use NewClient.
type Client struct {
	HTTP *http.Client
}

// NewClient returns a client whose requests time out after timeout. A slow NAS spinning up its
// disks can take several seconds to answer its first request, so do not make it too short.
func NewClient(timeout time.Duration) *Client {
	return &Client{HTTP: &http.Client{
		Timeout: timeout,
		// A media server has no reason to redirect description or SOAP requests anywhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// The parts of a device description (UPnP Device Architecture, section 2.3) this package reads.
type descriptionXML struct {
	URLBase string    `xml:"URLBase"`
	Device  deviceXML `xml:"device"`
}

type deviceXML struct {
	DeviceType   string       `xml:"deviceType"`
	FriendlyName string       `xml:"friendlyName"`
	Manufacturer string       `xml:"manufacturer"`
	ModelName    string       `xml:"modelName"`
	UDN          string       `xml:"UDN"`
	Services     []serviceXML `xml:"serviceList>service"`
	Devices      []deviceXML  `xml:"deviceList>device"`
}

type serviceXML struct {
	ServiceType string `xml:"serviceType"`
	ControlURL  string `xml:"controlURL"`
}

// Describe fetches the device description at location and returns the media server in it. The
// server may be the root device or one embedded in it, as some NAS firmware does.
func (c *Client) Describe(ctx context.Context, location string) (*Server, error) {
	base, err := url.Parse(location)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") {
		return nil, fmt.Errorf("description URL is not http: %q", location)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("description: HTTP %d", resp.StatusCode)
	}
	return parseDescription(io.LimitReader(resp.Body, maxDescription), base)
}

func parseDescription(r io.Reader, location *url.URL) (*Server, error) {
	var d descriptionXML
	if err := newDecoder(r).Decode(&d); err != nil {
		return nil, fmt.Errorf("description: %w", err)
	}

	// Relative URLs are relative to URLBase if there is one (UPnP 1.0), else to the description's
	// own URL.
	base := location
	if b := strings.TrimSpace(d.URLBase); b != "" {
		if u, err := url.Parse(b); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
			base = u
		}
	}

	dev, svc, ok := findContentDirectory(&d.Device)
	if !ok {
		return nil, ErrNotMediaServer
	}
	control, err := base.Parse(strings.TrimSpace(svc.ControlURL))
	if err != nil || (control.Scheme != "http" && control.Scheme != "https") {
		return nil, fmt.Errorf("description: bad controlURL")
	}
	udn := strings.TrimSpace(dev.UDN)
	if udn == "" {
		return nil, errors.New("description: device has no UDN")
	}
	name := strings.TrimSpace(dev.FriendlyName)
	if name == "" {
		name = location.Hostname()
	}
	return &Server{
		UDN:          udn,
		FriendlyName: name,
		Manufacturer: strings.TrimSpace(dev.Manufacturer),
		ModelName:    strings.TrimSpace(dev.ModelName),
		Location:     location.String(),
		ContentDirectory: Service{
			Type:       strings.TrimSpace(svc.ServiceType),
			ControlURL: control.String(),
		},
	}, nil
}

// findContentDirectory looks for a ContentDirectory service in d and its embedded devices,
// depth first.
func findContentDirectory(d *deviceXML) (*deviceXML, *serviceXML, bool) {
	for i := range d.Services {
		if strings.HasPrefix(strings.TrimSpace(d.Services[i].ServiceType), "urn:schemas-upnp-org:service:ContentDirectory:") {
			return d, &d.Services[i], true
		}
	}
	for i := range d.Devices {
		if dev, svc, ok := findContentDirectory(&d.Devices[i]); ok {
			return dev, svc, true
		}
	}
	return nil, nil, false
}

// newDecoder returns an XML decoder that forgives what real devices send: undeclared entities such
// as &nbsp;, unclosed tags, and a Latin-1 encoding declaration.
func newDecoder(r io.Reader) *xml.Decoder {
	d := xml.NewDecoder(r)
	d.Strict = false
	d.AutoClose = xml.HTMLAutoClose
	d.Entity = xml.HTMLEntity
	d.CharsetReader = func(charset string, input io.Reader) (io.Reader, error) {
		switch strings.ToLower(charset) {
		case "iso-8859-1", "latin1", "latin-1", "windows-1252", "cp1252":
			return &latin1Reader{r: input}, nil
		}
		// Anything else is read as UTF-8: devices that declare another encoding almost always
		// send UTF-8 anyway.
		return input, nil
	}
	return d
}

// latin1Reader turns ISO-8859-1 bytes into UTF-8. Each byte is the code point of the same number.
type latin1Reader struct {
	r   io.Reader
	buf []byte // UTF-8 waiting to be read
}

func (l *latin1Reader) Read(p []byte) (int, error) {
	if len(l.buf) == 0 {
		raw := make([]byte, max(1, len(p)/2))
		n, err := l.r.Read(raw)
		for _, b := range raw[:n] {
			l.buf = utf8.AppendRune(l.buf, rune(b))
		}
		if n == 0 {
			return 0, err
		}
	}
	n := copy(p, l.buf)
	l.buf = l.buf[n:]
	return n, nil
}
