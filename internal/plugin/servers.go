package plugin

import (
	"context"
	"errors"
	"log"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/orbuzo-ai/orbuzo-dlna/internal/upnp"
)

// How long a discovery's result is trusted before the top of the source triggers a new one.
const discoveryTTL = 30 * time.Second

// How long one discovery listens for answers.
const discoveryWait = 2 * time.Second

// Network finds media servers. The plugin uses upnpNetwork; tests use a fake.
type Network interface {
	// Search returns the description URLs of the media servers that answer an SSDP search.
	// unicast, if not nil, is also asked directly.
	Search(ctx context.Context, unicast net.IP) ([]string, error)
	// Describe fetches one device description.
	Describe(ctx context.Context, location string) (*upnp.Server, error)
	// Client is used for ContentDirectory calls.
	Client() *upnp.Client
}

type upnpNetwork struct{ client *upnp.Client }

func (n upnpNetwork) Search(ctx context.Context, unicast net.IP) ([]string, error) {
	answers, err := upnp.Search(ctx, upnp.SearchOptions{Wait: discoveryWait, Unicast: unicast})
	locations := make([]string, 0, len(answers))
	for _, a := range answers {
		locations = append(locations, a.Location)
	}
	return locations, err
}

func (n upnpNetwork) Describe(ctx context.Context, location string) (*upnp.Server, error) {
	return n.client.Describe(ctx, location)
}

func (n upnpNetwork) Client() *upnp.Client { return n.client }

// serverFilter is the user's "Media server" setting, parsed.
type serverFilter struct {
	raw string // as typed, trimmed; empty = every server
	url string // set when raw is a description URL: no discovery needed
}

func parseServerFilter(s string) (serverFilter, bool) {
	s = strings.TrimSpace(s)
	f := serverFilter{raw: s}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		u, err := url.Parse(s)
		if err != nil || u.Host == "" {
			return f, false
		}
		f.url = u.String()
	}
	return f, true
}

func (f serverFilter) all() bool { return f.raw == "" }

// matches reports whether s is the server the user named: by its name, its UDN, or its address.
// ips are the addresses the typed name resolved to, if it is a host name.
func (f serverFilter) matches(s *upnp.Server, ips []net.IP) bool {
	if f.all() || f.url != "" {
		return true
	}
	want := strings.ToLower(f.raw)
	if strings.EqualFold(s.FriendlyName, f.raw) ||
		strings.EqualFold(s.UDN, f.raw) || strings.EqualFold(strings.TrimPrefix(s.UDN, "uuid:"), f.raw) {
		return true
	}
	u, err := url.Parse(s.Location)
	if err != nil {
		return false
	}
	if strings.EqualFold(u.Host, want) || strings.EqualFold(u.Hostname(), want) {
		return true
	}
	host := net.ParseIP(u.Hostname())
	for _, ip := range ips {
		if host != nil && host.Equal(ip) {
			return true
		}
	}
	return false
}

// directory is what the plugin knows about the servers on the network.
type directory struct {
	net    Network
	filter serverFilter

	refreshMu sync.Mutex // one discovery at a time

	mu      sync.Mutex
	servers []*upnp.Server // sorted by name, then UDN; only those the filter matches
	byUDN   map[string]*upnp.Server
	lastRun time.Time
}

func newDirectory(n Network, f serverFilter) *directory {
	return &directory{net: n, filter: f, byUDN: map[string]*upnp.Server{}}
}

// list returns the known servers, discovering again if the last discovery is older than maxAge
// or found nothing.
func (d *directory) list(ctx context.Context, maxAge time.Duration) ([]*upnp.Server, error) {
	d.mu.Lock()
	fresh := len(d.servers) > 0 && time.Since(d.lastRun) < maxAge
	servers := slices.Clone(d.servers)
	d.mu.Unlock()
	if fresh {
		return servers, nil
	}
	return d.refresh(ctx)
}

// lookup returns the server with this UDN, discovering again if it is not known — the process may
// have just started, or the server may have moved to a new address.
func (d *directory) lookup(ctx context.Context, udn string) (*upnp.Server, error) {
	d.mu.Lock()
	s := d.byUDN[udn]
	d.mu.Unlock()
	if s != nil {
		return s, nil
	}
	if _, err := d.refresh(ctx); err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if s := d.byUDN[udn]; s != nil {
		return s, nil
	}
	return nil, errServerGone
}

// forget drops a server that stopped answering, so the next lookup discovers it again.
func (d *directory) forget(udn string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.byUDN, udn)
	d.servers = slices.DeleteFunc(d.servers, func(s *upnp.Server) bool { return s.UDN == udn })
}

// errServerGone means the server an item belongs to did not answer the discovery.
var errServerGone = errors.New("media server not found on the network")

// refresh runs a discovery and replaces what is known. Calls that arrive while one is running wait
// for it and share its result.
func (d *directory) refresh(ctx context.Context) ([]*upnp.Server, error) {
	started := time.Now()
	d.refreshMu.Lock()
	defer d.refreshMu.Unlock()

	// Another call finished a discovery while we waited: use it.
	d.mu.Lock()
	if d.lastRun.After(started) {
		servers := slices.Clone(d.servers)
		d.mu.Unlock()
		return servers, nil
	}
	d.mu.Unlock()

	found, err := d.discover(ctx)
	if err != nil && len(found) == 0 {
		return nil, err
	}

	slices.SortFunc(found, func(a, b *upnp.Server) int {
		if c := strings.Compare(strings.ToLower(a.FriendlyName), strings.ToLower(b.FriendlyName)); c != 0 {
			return c
		}
		return strings.Compare(a.UDN, b.UDN)
	})
	d.mu.Lock()
	d.servers = found
	d.byUDN = map[string]*upnp.Server{}
	for _, s := range found {
		d.byUDN[s.UDN] = s
	}
	d.lastRun = time.Now()
	d.mu.Unlock()
	log.Printf("found %d media server(s)", len(found))
	return slices.Clone(found), nil
}

func (d *directory) discover(ctx context.Context) ([]*upnp.Server, error) {
	if d.filter.url != "" {
		s, err := d.net.Describe(ctx, d.filter.url)
		if err != nil {
			log.Printf("reading the description at the address in the settings: %v", redact(err))
			return nil, err
		}
		return []*upnp.Server{s}, nil
	}

	// A typed host name or address is also asked directly, for networks where multicast does not
	// reach the server.
	var ips []net.IP
	var unicast net.IP
	if !d.filter.all() {
		if ip := net.ParseIP(d.filter.raw); ip != nil {
			ips = []net.IP{ip}
		} else if host := hostPart(d.filter.raw); host != "" {
			lctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			addrs, err := net.DefaultResolver.LookupIPAddr(lctx, host)
			cancel()
			if err == nil {
				for _, a := range addrs {
					ips = append(ips, a.IP)
				}
			}
		}
		for _, ip := range ips {
			if ip.To4() != nil {
				unicast = ip.To4()
				break
			}
		}
	}

	locations, err := d.net.Search(ctx, unicast)
	if err != nil && len(locations) == 0 {
		log.Printf("SSDP search: %v", err)
		return nil, err
	}

	// Read every description at once: a slow device must not hold up the others.
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		found []*upnp.Server
		seen  = map[string]bool{}
	)
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, loc := range locations {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := d.net.Describe(dctx, loc)
			if err != nil {
				if !errors.Is(err, upnp.ErrNotMediaServer) {
					log.Printf("reading a device description: %v", redact(err))
				}
				return
			}
			if !d.filter.matches(s, ips) {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			// One server can answer on several interfaces, with one location each.
			if !seen[s.UDN] {
				seen[s.UDN] = true
				found = append(found, s)
			}
		}()
	}
	wg.Wait()
	return found, nil
}

// hostPart returns the host of "host" or "host:port", or "" if s does not look like one.
func hostPart(s string) string {
	if h, _, err := net.SplitHostPort(s); err == nil {
		return h
	}
	if strings.ContainsAny(s, " /\\") {
		return "" // a friendly name such as "Living room NAS", not a host
	}
	return s
}

// redact turns an error into something safe to log: a *url.Error's URL can contain a file's name,
// and file names are titles. It keeps the host and the underlying error.
func redact(err error) error {
	var uerr *url.Error
	if errors.As(err, &uerr) {
		host := ""
		if u, perr := url.Parse(uerr.URL); perr == nil {
			host = u.Host
		}
		return &redactedError{op: uerr.Op, host: host, err: uerr.Err}
	}
	return err
}

type redactedError struct {
	op, host string
	err      error
}

func (e *redactedError) Error() string { return e.op + " " + e.host + ": " + e.err.Error() }
func (e *redactedError) Unwrap() error { return e.err }
