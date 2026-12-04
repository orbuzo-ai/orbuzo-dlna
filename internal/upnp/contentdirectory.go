package upnp

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// UPnP error codes a ContentDirectory may return (ContentDirectory:1, section 2.5).
const (
	ErrCodeNoSuchObject    = 701
	ErrCodeInvalidCurrent  = 702
	ErrCodeInvalidSort     = 709
	ErrCodeNoSuchContainer = 710
	ErrCodeCannotProcess   = 720
)

// SOAPError is a UPnP error a server answered with.
type SOAPError struct {
	Code        int
	Description string
}

func (e *SOAPError) Error() string {
	return fmt.Sprintf("UPnP error %d: %s", e.Code, e.Description)
}

// IsNoSuchObject reports whether err says the object or container does not exist.
func IsNoSuchObject(err error) bool {
	var se *SOAPError
	return errors.As(err, &se) && (se.Code == ErrCodeNoSuchObject || se.Code == ErrCodeNoSuchContainer)
}

// BrowseFlag says what Browse returns.
type BrowseFlag string

const (
	BrowseMetadata       BrowseFlag = "BrowseMetadata"       // the object itself
	BrowseDirectChildren BrowseFlag = "BrowseDirectChildren" // the container's children
)

// Page is one answer of Browse or Search.
type Page struct {
	Objects        []Object
	NumberReturned int
	TotalMatches   int // 0 when the server does not know; see ContentDirectory:1, 2.7.4.2
}

// Browse calls ContentDirectory Browse. start and count select a page of the children; count 0
// means "all", which servers may cap.
func (c *Client) Browse(ctx context.Context, s *Server, objectID string, flag BrowseFlag, start, count int) (*Page, error) {
	return c.list(ctx, s, "Browse", [][2]string{
		{"ObjectID", objectID},
		{"BrowseFlag", string(flag)},
		{"Filter", "*"},
		{"StartingIndex", strconv.Itoa(start)},
		{"RequestedCount", strconv.Itoa(count)},
		{"SortCriteria", ""},
	})
}

// Search calls ContentDirectory Search below containerID. criteria uses the ContentDirectory
// search grammar; build it with SearchCriteria.
func (c *Client) Search(ctx context.Context, s *Server, containerID, criteria string, start, count int) (*Page, error) {
	return c.list(ctx, s, "Search", [][2]string{
		{"ContainerID", containerID},
		{"SearchCriteria", criteria},
		{"Filter", "*"},
		{"StartingIndex", strconv.Itoa(start)},
		{"RequestedCount", strconv.Itoa(count)},
		{"SortCriteria", ""},
	})
}

// SearchCapabilities returns the properties the server can search by, such as "dc:title" — or
// "*" for all of them. An empty list means the server cannot search.
func (c *Client) SearchCapabilities(ctx context.Context, s *Server) ([]string, error) {
	out, err := c.call(ctx, s, "GetSearchCapabilities", nil)
	if err != nil {
		return nil, err
	}
	var caps []string
	for _, p := range strings.Split(out["SearchCaps"], ",") {
		if p = strings.TrimSpace(p); p != "" {
			caps = append(caps, p)
		}
	}
	return caps, nil
}

// SearchCriteria returns a criteria string that finds audio and video items whose title contains
// text. The text is quoted as the grammar requires, so any input is safe.
func SearchCriteria(text string) string {
	return `(upnp:class derivedfrom "object.item.audioItem" or upnp:class derivedfrom "object.item.videoItem")` +
		` and ` + TitleCriteria(text)
}

// TitleCriteria returns a criteria string that finds objects whose title contains text, for
// servers that can search by title but not by class.
func TitleCriteria(text string) string {
	quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(text)
	return `dc:title contains "` + quoted + `"`
}

func (c *Client) list(ctx context.Context, s *Server, action string, args [][2]string) (*Page, error) {
	out, err := c.call(ctx, s, action, args)
	if err != nil {
		return nil, err
	}
	objects, err := ParseDIDL(out["Result"])
	if err != nil {
		return nil, err
	}
	p := &Page{Objects: objects}
	p.NumberReturned, _ = strconv.Atoi(strings.TrimSpace(out["NumberReturned"]))
	p.TotalMatches, _ = strconv.Atoi(strings.TrimSpace(out["TotalMatches"]))
	if p.NumberReturned == 0 {
		// Some servers leave it out; the DIDL itself is the truth.
		p.NumberReturned = len(objects)
	}
	return p, nil
}

// call POSTs one SOAP action to the server's ContentDirectory and returns the output arguments by
// name.
func (c *Client) call(ctx context.Context, s *Server, action string, args [][2]string) (map[string]string, error) {
	svc := s.ContentDirectory
	var body bytes.Buffer
	body.WriteString(`<?xml version="1.0" encoding="utf-8"?>` +
		`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/">` +
		`<s:Body><u:` + action + ` xmlns:u="`)
	xmlEscape(&body, svc.Type)
	body.WriteString(`">`)
	for _, a := range args {
		body.WriteString("<" + a[0] + ">")
		xmlEscape(&body, a[1])
		body.WriteString("</" + a[0] + ">")
	}
	body.WriteString(`</u:` + action + `></s:Body></s:Envelope>`)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, svc.ControlURL, &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
	// Set directly rather than with Set, which would send "Soapaction": a few embedded servers
	// match header names case-sensitively.
	req.Header["SOAPACTION"] = []string{`"` + svc.Type + "#" + action + `"`}
	req.Header.Set("User-Agent", userAgent)

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSOAPAnswer+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxSOAPAnswer {
		return nil, fmt.Errorf("%s: answer larger than %d bytes", action, maxSOAPAnswer)
	}
	if resp.StatusCode != http.StatusOK {
		// UPnP errors come as HTTP 500 with a SOAP fault in the body.
		if fault := parseFault(data); fault != nil {
			return nil, fault
		}
		return nil, fmt.Errorf("%s: HTTP %d", action, resp.StatusCode)
	}
	return parseActionResponse(data, action+"Response")
}

// parseActionResponse returns the children of the <actionResponse> element in a SOAP envelope, by
// local name.
func parseActionResponse(data []byte, element string) (map[string]string, error) {
	d := newDecoder(bytes.NewReader(data))
	out := map[string]string{}
	depth := -1 // depth inside the response element; -1 until it is found
	var name string
	var text strings.Builder
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("SOAP answer: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch {
			case depth < 0 && t.Name.Local == element:
				depth = 0
			case depth == 0:
				depth, name = 1, t.Name.Local
				text.Reset()
			case depth > 0:
				depth++
			}
		case xml.CharData:
			if depth == 1 {
				text.Write(t)
			}
		case xml.EndElement:
			switch {
			case depth == 1:
				out[name] = text.String()
				depth = 0
			case depth > 1:
				depth--
			case depth == 0 && t.Name.Local == element:
				return out, nil
			}
		}
	}
	if depth < 0 {
		return nil, fmt.Errorf("SOAP answer has no %s", element)
	}
	return out, nil
}

// parseFault reads the UPnPError in a SOAP fault, or returns nil if there is none.
func parseFault(data []byte) *SOAPError {
	var env struct {
		Body struct {
			Fault struct {
				Detail struct {
					UPnPError struct {
						Code        string `xml:"errorCode"`
						Description string `xml:"errorDescription"`
					} `xml:"UPnPError"`
				} `xml:"detail"`
			} `xml:"Fault"`
		} `xml:"Body"`
	}
	if newDecoder(bytes.NewReader(data)).Decode(&env) != nil {
		return nil
	}
	e := env.Body.Fault.Detail.UPnPError
	code, err := strconv.Atoi(strings.TrimSpace(e.Code))
	if err != nil {
		return nil
	}
	return &SOAPError{Code: code, Description: strings.TrimSpace(e.Description)}
}

func xmlEscape(b *bytes.Buffer, s string) {
	_ = xml.EscapeText(b, []byte(s))
}
