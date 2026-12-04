// Package upnp is a minimal UPnP AV control point: enough to find media servers on the local
// network and read their ContentDirectory service.
//
//   - Discovery: SSDP M-SEARCH, sent to the multicast group on every usable network interface, and
//     optionally to one host directly (unicast M-SEARCH, UPnP Device Architecture 1.1).
//   - Description: the device description XML each server points to with its LOCATION header.
//   - Content: ContentDirectory Browse, Search and GetSearchCapabilities over SOAP, and parsing of
//     the DIDL-Lite they return.
//
// It never listens for connections. Discovery uses one UDP socket on an ephemeral port that lives
// only as long as a search, and there are no GENA event subscriptions.
package upnp

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"golang.org/x/net/ipv4"
)

// SSDP's multicast group and port (UPnP Device Architecture, section 1).
var ssdpGroup = &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 1900}

// MediaServerType is the search target for media servers. Version 1 matches every version: a
// device must answer a search for an older version of its type.
const MediaServerType = "urn:schemas-upnp-org:device:MediaServer:1"

// Response is one answer to an M-SEARCH.
type Response struct {
	Location string // the device description URL
	USN      string // unique service name, "uuid:…::urn:…"
	ST       string // the search target it answered
	Server   string // the SERVER header: OS, UPnP version, product
}

// SearchOptions controls a search.
type SearchOptions struct {
	// Target is the ST header. Empty means MediaServerType.
	Target string
	// Wait is how long to collect answers. Empty means 2 seconds.
	Wait time.Duration
	// Unicast, if set, is also asked directly, at port 1900. Use it for a server whose address the
	// user typed, in case multicast does not reach it (VPNs, some Wi-Fi access points).
	Unicast net.IP
}

// Search sends an SSDP M-SEARCH and returns the distinct answers that arrive within the wait. It
// returns an error only if nothing could be sent at all; an empty network is not an error.
func Search(ctx context.Context, opts SearchOptions) ([]Response, error) {
	if opts.Target == "" {
		opts.Target = MediaServerType
	}
	if opts.Wait <= 0 {
		opts.Wait = 2 * time.Second
	}
	mx := max(1, int(opts.Wait/time.Second)) // devices answer within MX seconds

	// One socket, on an ephemeral port, for sending and for the unicast answers.
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		return nil, fmt.Errorf("opening a UDP socket: %w", err)
	}
	defer conn.Close()
	pc := ipv4.NewPacketConn(conn)
	_ = pc.SetMulticastTTL(2)
	_ = pc.SetMulticastLoopback(true) // a media server on this same computer must answer too

	deadline := time.Now().Add(opts.Wait)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetReadDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.SetReadDeadline(time.Now()) })
	defer stop()

	multicast := msearch(ssdpGroup.String(), opts.Target, mx)
	// send asks every network once, and returns how many requests went out.
	send := func() (sent int) {
		// A computer often has several networks — Wi-Fi, Ethernet, a VPN, virtual adapters — and
		// the default route may lead to the wrong one. Ask on each of them.
		for _, ifi := range multicastInterfaces() {
			if pc.SetMulticastInterface(&ifi) != nil {
				continue
			}
			if _, err := conn.WriteToUDP(multicast, ssdpGroup); err == nil {
				sent++
			}
		}
		// And once more on whatever the system picks, which covers systems that list no
		// interfaces to us.
		_ = pc.SetMulticastInterface(nil)
		if _, err := conn.WriteToUDP(multicast, ssdpGroup); err == nil {
			sent++
		}
		if opts.Unicast != nil {
			to := &net.UDPAddr{IP: opts.Unicast, Port: 1900}
			if _, err := conn.WriteToUDP(msearch(to.String(), opts.Target, mx), to); err == nil {
				sent++
			}
		}
		return sent
	}

	if send() == 0 {
		return nil, errors.New("no network interface could send an SSDP search")
	}
	// UDP can drop packets, so ask a second time, a moment later.
	resend := time.AfterFunc(300*time.Millisecond, func() { send() })
	defer resend.Stop()

	seen := map[string]bool{}
	var found []Response
	buf := make([]byte, 8192)
	for {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			var nerr net.Error
			if errors.As(err, &nerr) && nerr.Timeout() {
				break
			}
			if ctx.Err() != nil {
				return found, ctx.Err()
			}
			break
		}
		r, ok := parseResponse(buf[:n])
		if !ok || seen[r.Location] {
			continue
		}
		seen[r.Location] = true
		found = append(found, r)
	}
	return found, ctx.Err()
}

// msearch builds an M-SEARCH request. host is the HOST header: the multicast group, or the target
// host for a unicast search.
func msearch(host, target string, mx int) []byte {
	var b bytes.Buffer
	b.WriteString("M-SEARCH * HTTP/1.1\r\n")
	fmt.Fprintf(&b, "HOST: %s\r\n", host)
	b.WriteString("MAN: \"ssdp:discover\"\r\n")
	fmt.Fprintf(&b, "MX: %d\r\n", mx)
	fmt.Fprintf(&b, "ST: %s\r\n", target)
	b.WriteString("USER-AGENT: " + userAgent + "\r\n")
	b.WriteString("\r\n")
	return b.Bytes()
}

// parseResponse reads one M-SEARCH answer: an HTTP/1.1 200 response with no body.
func parseResponse(data []byte) (Response, bool) {
	resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(data)), nil)
	if err != nil {
		return Response{}, false
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Response{}, false
	}
	r := Response{
		Location: strings.TrimSpace(resp.Header.Get("Location")),
		USN:      strings.TrimSpace(resp.Header.Get("Usn")),
		ST:       strings.TrimSpace(resp.Header.Get("St")),
		Server:   strings.TrimSpace(resp.Header.Get("Server")),
	}
	if !strings.HasPrefix(r.Location, "http://") && !strings.HasPrefix(r.Location, "https://") {
		return Response{}, false
	}
	return r, true
}

// multicastInterfaces lists the interfaces an M-SEARCH can go out on: up, multicast-capable, not
// loopback, with an IPv4 address.
func multicastInterfaces() []net.Interface {
	all, err := net.Interfaces()
	if err != nil {
		log.Printf("listing network interfaces: %v", err)
		return nil
	}
	var out []net.Interface
	for _, ifi := range all {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifi.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ipnet, ok := a.(*net.IPNet); ok && ipnet.IP.To4() != nil {
				out = append(out, ifi)
				break
			}
		}
	}
	return out
}
