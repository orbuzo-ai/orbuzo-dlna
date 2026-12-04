package upnp

import (
	"encoding/xml"
	"fmt"
	"mime"
	"strconv"
	"strings"
	"time"
)

// Object is one container or item of a DIDL-Lite document (ContentDirectory:1, appendix C), with
// the properties this plugin uses.
type Object struct {
	ID          string
	ParentID    string
	IsContainer bool
	ChildCount  *int // containers only, when the server says

	Title       string
	Class       string // upnp:class, "object.item.videoItem.movie"
	Creator     string // dc:creator
	Artist      string // upnp:artist
	Date        string // dc:date, as the server wrote it
	Description string // dc:description, or upnp:longDescription
	Language    string // dc:language

	Resources []Resource
	Captions  []Caption // from Samsung's sec:CaptionInfo / sec:CaptionInfoEx
}

// Resource is one <res>: one way to get the item, often with several per item (the original,
// transcoded versions, thumbnails, subtitles).
type Resource struct {
	URL          string
	ProtocolInfo ProtocolInfo
	Size         *int64 // bytes
	Duration     *time.Duration
}

// Caption is a subtitle file a server links to an item.
type Caption struct {
	URL  string
	Type string // "srt", "smi", …: the file's format as the server names it
}

// ProtocolInfo is the four fields of a res@protocolInfo: "http-get:*:video/mp4:DLNA.ORG_PN=…".
type ProtocolInfo struct {
	Protocol string // "http-get" is the only one this plugin can download
	Network  string
	Mime     string // lower case, without parameters
	Extra    string // the DLNA fourth field: DLNA.ORG_PN, DLNA.ORG_CI, …
}

// ParseProtocolInfo splits a protocolInfo attribute. Missing fields are empty.
func ParseProtocolInfo(s string) ProtocolInfo {
	parts := strings.SplitN(strings.TrimSpace(s), ":", 4)
	for len(parts) < 4 {
		parts = append(parts, "")
	}
	m := strings.ToLower(strings.TrimSpace(parts[2]))
	if mt, _, err := mime.ParseMediaType(m); err == nil {
		m = mt
	}
	return ProtocolInfo{
		Protocol: strings.ToLower(strings.TrimSpace(parts[0])),
		Network:  parts[1],
		Mime:     m,
		Extra:    parts[3],
	}
}

// Converted reports whether the server marks this resource as a transcoded version
// (DLNA.ORG_CI=1), rather than the original file.
func (p ProtocolInfo) Converted() bool {
	for _, f := range strings.Split(p.Extra, ";") {
		if strings.EqualFold(strings.TrimSpace(f), "DLNA.ORG_CI=1") {
			return true
		}
	}
	return false
}

// The XML shape of DIDL-Lite. encoding/xml matches on local names when a tag has no namespace,
// which is what we want: servers disagree on prefixes, rarely on names.
type didlXML struct {
	Entries []entryXML `xml:",any"`
}

type entryXML struct {
	XMLName     xml.Name
	ID          string       `xml:"id,attr"`
	ParentID    string       `xml:"parentID,attr"`
	ChildCount  string       `xml:"childCount,attr"`
	Title       string       `xml:"title"`
	Class       string       `xml:"class"`
	Creator     string       `xml:"creator"`
	Artist      []string     `xml:"artist"`
	Date        string       `xml:"date"`
	Description string       `xml:"description"`
	LongDesc    string       `xml:"longDescription"`
	Language    string       `xml:"language"`
	Res         []resXML     `xml:"res"`
	CaptionEx   []captionXML `xml:"CaptionInfoEx"`
	Caption     []captionXML `xml:"CaptionInfo"`
}

type resXML struct {
	ProtocolInfo string `xml:"protocolInfo,attr"`
	Size         string `xml:"size,attr"`
	Duration     string `xml:"duration,attr"`
	URL          string `xml:",chardata"`
}

type captionXML struct {
	Type string `xml:"type,attr"`
	URL  string `xml:",chardata"`
}

// ParseDIDL reads a DIDL-Lite document, as found in the Result argument of Browse and Search. An
// empty document is an empty list.
func ParseDIDL(doc string) ([]Object, error) {
	if strings.TrimSpace(doc) == "" {
		return nil, nil
	}
	var d didlXML
	if err := newDecoder(strings.NewReader(doc)).Decode(&d); err != nil {
		return nil, fmt.Errorf("DIDL-Lite: %w", err)
	}
	out := make([]Object, 0, len(d.Entries))
	for _, e := range d.Entries {
		var o Object
		switch e.XMLName.Local {
		case "container":
			o.IsContainer = true
		case "item":
		default:
			continue // <desc> and anything else at the top level
		}
		o.ID = e.ID
		o.ParentID = e.ParentID
		if o.ID == "" {
			continue
		}
		if n, err := strconv.Atoi(strings.TrimSpace(e.ChildCount)); err == nil && n >= 0 {
			o.ChildCount = &n
		}
		o.Title = strings.TrimSpace(e.Title)
		o.Class = strings.TrimSpace(e.Class)
		o.Creator = strings.TrimSpace(e.Creator)
		if len(e.Artist) > 0 {
			o.Artist = strings.TrimSpace(e.Artist[0])
		}
		o.Date = strings.TrimSpace(e.Date)
		o.Description = strings.TrimSpace(e.Description)
		if o.Description == "" {
			o.Description = strings.TrimSpace(e.LongDesc)
		}
		o.Language = strings.TrimSpace(e.Language)

		for _, r := range e.Res {
			res := Resource{
				URL:          strings.TrimSpace(r.URL),
				ProtocolInfo: ParseProtocolInfo(r.ProtocolInfo),
			}
			if res.URL == "" {
				continue
			}
			if n, err := strconv.ParseInt(strings.TrimSpace(r.Size), 10, 64); err == nil && n >= 0 {
				res.Size = &n
			}
			if d, ok := ParseDuration(r.Duration); ok {
				res.Duration = &d
			}
			o.Resources = append(o.Resources, res)
		}
		for _, c := range append(e.CaptionEx, e.Caption...) {
			if u := strings.TrimSpace(c.URL); u != "" {
				o.Captions = append(o.Captions, Caption{URL: u, Type: strings.ToLower(strings.TrimSpace(c.Type))})
			}
		}
		out = append(out, o)
	}
	return out, nil
}

// ParseDuration reads a res@duration: "H+:MM:SS[.F+]" or "H+:MM:SS[.F0/F1]" (ContentDirectory:1,
// appendix B.2).
func ParseDuration(s string) (time.Duration, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	parts := strings.Split(s, ":")
	if len(parts) != 3 {
		return 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || m < 0 || m > 59 {
		return 0, false
	}
	secPart := parts[2]
	var frac float64
	if i := strings.IndexByte(secPart, '.'); i >= 0 {
		f := secPart[i+1:]
		secPart = secPart[:i]
		if num, den, ok := strings.Cut(f, "/"); ok {
			n, e1 := strconv.Atoi(num)
			d, e2 := strconv.Atoi(den)
			if e1 == nil && e2 == nil && d > 0 {
				frac = float64(n) / float64(d)
			}
		} else if v, err := strconv.ParseFloat("0."+f, 64); err == nil {
			frac = v
		}
	}
	sec, err := strconv.Atoi(secPart)
	if err != nil || sec < 0 || sec > 59 {
		return 0, false
	}
	d := time.Duration(h)*time.Hour + time.Duration(m)*time.Minute + time.Duration(sec)*time.Second +
		time.Duration(frac*float64(time.Second))
	return d, true
}
