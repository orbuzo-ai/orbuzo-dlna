package plugin

import (
	"net"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/orbuzo-ai/orbuzo-dlna/internal/protocol"
	"github.com/orbuzo-ai/orbuzo-dlna/internal/upnp"
)

// This file decides which of an item's <res> elements to use: the media file to download, and
// the subtitle tracks to offer.

// isMediaMime reports whether a resource of this type has sound Orbuzo can transcribe.
func isMediaMime(m string) bool {
	return strings.HasPrefix(m, "audio/") || strings.HasPrefix(m, "video/") ||
		m == "application/ogg" || m == "application/vnd.rn-realmedia"
}

// downloadable reports whether the plugin may fetch r: over plain HTTP GET, from an address that is
// not this computer unless the server itself is on this computer.
//
// The second rule stops a hostile device on the network from pointing a <res> at a service on the
// user's own computer (http://127.0.0.1:…), which the plugin would then fetch and hand to Orbuzo.
func downloadable(s *upnp.Server, r upnp.Resource) bool {
	if r.ProtocolInfo.Protocol != "http-get" {
		return false
	}
	return allowedURL(s, r.URL)
}

func allowedURL(s *upnp.Server, raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, s.Host()) {
		return true
	}
	if strings.EqualFold(host, "localhost") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil && (ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast()) {
		return false
	}
	return true
}

// bestMedia picks the resource to download: the smallest one that is enough. Orbuzo needs speech,
// not pictures, so audio-only beats video. Among those, an original file beats a transcoded one —
// a transcode is made on the fly, may be slow, and usually has no size — and a smaller file beats a
// larger one.
func bestMedia(s *upnp.Server, o *upnp.Object) (upnp.Resource, bool) {
	var candidates []upnp.Resource
	for _, r := range o.Resources {
		if downloadable(s, r) && isMediaMime(r.ProtocolInfo.Mime) {
			candidates = append(candidates, r)
		}
	}
	if len(candidates) == 0 {
		return upnp.Resource{}, false
	}
	rank := func(r upnp.Resource) [3]int64 {
		var audio, converted int64 = 1, 0
		if strings.HasPrefix(r.ProtocolInfo.Mime, "audio/") {
			audio = 0
		}
		if r.ProtocolInfo.Converted() {
			converted = 1
		}
		size := int64(1 << 62) // unknown sizes last
		if r.Size != nil {
			size = *r.Size
		}
		return [3]int64{audio, converted, size}
	}
	return slices.MinFunc(candidates, func(a, b upnp.Resource) int {
		ra, rb := rank(a), rank(b)
		return slices.Compare(ra[:], rb[:])
	}), true
}

// original returns the item's original file: the first media resource not marked as transcoded.
func original(s *upnp.Server, o *upnp.Object) (upnp.Resource, bool) {
	for _, r := range o.Resources {
		if downloadable(s, r) && isMediaMime(r.ProtocolInfo.Mime) && !r.ProtocolInfo.Converted() {
			return r, true
		}
	}
	return upnp.Resource{}, false
}

// captionFormats maps the subtitle types servers use — MIME types in <res>, and the sec:type of
// Samsung's caption elements — to the protocol's formats. Image subtitles and SAMI are not text
// Orbuzo reads, and are left out.
var captionFormats = map[string]string{
	"text/srt":             "srt",
	"text/x-srt":           "srt",
	"application/x-subrip": "srt",
	"application/srt":      "srt",
	"srt":                  "srt",
	"text/vtt":             "vtt",
	"vtt":                  "vtt",
	"text/x-ass":           "ass",
	"text/ass":             "ass",
	"ass":                  "ass",
	"text/x-ssa":           "ssa",
	"text/ssa":             "ssa",
	"ssa":                  "ssa",
	"application/ttml+xml": "ttml",
	"text/ttml":            "ttml",
	"ttml":                 "ttml",
	"dfxp":                 "dfxp",
}

// track is a caption track and where to get it.
type track struct {
	protocol.CaptionTrack
	url string
}

// captionTracks lists an item's subtitle files, in the order the server gives them. Ids are
// "<format>-<n>", numbered in that order, so they are the same on every call as long as the
// server's answer is.
func captionTracks(s *upnp.Server, o *upnp.Object) []track {
	type found struct{ url, format string }
	var all []found
	seen := map[string]bool{}
	add := func(u, kind string) {
		format, ok := captionFormats[kind]
		if !ok || seen[u] || !allowedURL(s, u) {
			return
		}
		seen[u] = true
		all = append(all, found{u, format})
	}
	for _, r := range o.Resources {
		if r.ProtocolInfo.Protocol == "http-get" {
			add(r.URL, r.ProtocolInfo.Mime)
		}
	}
	for _, c := range o.Captions {
		add(c.URL, c.Type)
	}

	tracks := make([]track, 0, len(all))
	for i, f := range all {
		t := track{url: f.url}
		t.ID = f.format + "-" + strconv.Itoa(i+1)
		t.Format = f.format
		t.Label = "Subtitles (" + strings.ToUpper(f.format) + ")"
		if lang := languageFromURL(f.url); lang != "" {
			t.Language = &lang
			t.Label = "Subtitles, " + lang + " (" + strings.ToUpper(f.format) + ")"
		}
		tracks = append(tracks, t)
	}
	return tracks
}

// languageFromURL reads the language from a subtitle file named the common way,
// "Lecture 2.en.srt" or "Lecture 2.pt-BR.srt". Anything else is unknown: a guess would be worse
// than nothing.
func languageFromURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	name := path.Base(u.Path)
	name = strings.TrimSuffix(name, path.Ext(name))
	lang := path.Ext(name)
	if lang == "" {
		return ""
	}
	lang = lang[1:]
	if !isLanguageTag(lang) {
		return ""
	}
	if l, r, ok := strings.Cut(lang, "-"); ok {
		return strings.ToLower(l) + "-" + strings.ToUpper(r)
	}
	return strings.ToLower(lang)
}

// extensions gives a file name its extension when the URL has none.
var extensions = map[string]string{
	"audio/mpeg":              ".mp3",
	"audio/mp3":               ".mp3",
	"audio/mp4":               ".m4a",
	"audio/x-m4a":             ".m4a",
	"audio/aac":               ".aac",
	"audio/flac":              ".flac",
	"audio/x-flac":            ".flac",
	"audio/ogg":               ".ogg",
	"audio/opus":              ".opus",
	"audio/wav":               ".wav",
	"audio/x-wav":             ".wav",
	"audio/l16":               ".wav",
	"audio/x-ms-wma":          ".wma",
	"audio/webm":              ".webm",
	"video/mp4":               ".mp4",
	"video/x-matroska":        ".mkv",
	"video/webm":              ".webm",
	"video/quicktime":         ".mov",
	"video/x-msvideo":         ".avi",
	"video/avi":               ".avi",
	"video/mpeg":              ".mpg",
	"video/mp2t":              ".ts",
	"video/vnd.dlna.mpeg-tts": ".ts",
	"video/x-ms-wmv":          ".wmv",
	"video/x-flv":             ".flv",
	"video/3gpp":              ".3gp",
	"application/ogg":         ".ogg",
	"text/vtt":                ".vtt",
	"text/srt":                ".srt",
	"application/x-subrip":    ".srt",
}

// fileName names a downloaded file the way the user saw it in the tree, with an extension.
func fileName(label, rawURL, mime string) string {
	ext := ""
	if u, err := url.Parse(rawURL); err == nil {
		e := strings.ToLower(path.Ext(u.Path))
		if len(e) >= 2 && len(e) <= 6 && isAlnum(e[1:]) {
			ext = e
		}
	}
	if ext == "" {
		ext = extensions[mime]
	}
	if ext != "" && strings.HasSuffix(strings.ToLower(label), ext) {
		return label
	}
	return label + ext
}

func isAlnum(s string) bool {
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}
	return s != ""
}
