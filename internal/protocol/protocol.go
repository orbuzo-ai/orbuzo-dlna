// Package protocol holds the message types of the Orbuzo source protocol, version 1.0, as Go
// structs. Field names and meanings come from the protocol reference
// (https://orbuzo.ai/docs/developers/protocol); the comments here only add what matters for
// writing a plugin in Go.
//
// All JSON field names are snake_case, times are RFC 3339 in UTC, sizes are bytes and durations are
// milliseconds.
package protocol

// Version is the highest protocol version this plugin speaks.
const Version = "1.0"

// SourceTypeInfo is the answer to getSourceTypeInfo.
type SourceTypeInfo struct {
	Versions Versions     `json:"versions"`
	About    About        `json:"about"`
	Features []string     `json:"features"` // never null: an empty list is []
	Options  []OptionSpec `json:"options"`  // in the order the form shows them
}

// Versions says which protocol the plugin speaks, and its own version.
type Versions struct {
	Protocol   string `json:"protocol"`
	SourceType string `json:"source_type"`
}

// About describes the plugin. ID never changes between versions: saved sources are linked to it.
type About struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Author      string `json:"author"`
	Description string `json:"description,omitempty"`
	URL         string `json:"url,omitempty"` // only https://github.com/… is shown
}

// Features a plugin may declare.
const (
	FeatureSearch = "search" // answers `search`
	FeatureWatch  = "watch"  // sends `itemsChanged`
)

// OptionSpec is one field of the "add a source" form.
type OptionSpec struct {
	Name        string   `json:"name"`
	Label       string   `json:"label"`
	Description string   `json:"description,omitempty"`
	Type        string   `json:"type"`
	Value       any      `json:"value,omitempty"`
	Required    bool     `json:"required,omitempty"`
	Min         *float64 `json:"min,omitempty"`
	Max         *float64 `json:"max,omitempty"`
	Choices     []Choice `json:"choices,omitempty"`
}

// Option types.
const (
	TypeString   = "string"
	TypePassword = "password"
	TypeInt      = "int"
	TypeFloat    = "float"
	TypeBool     = "bool"
	TypeSelect   = "select"
)

// Choice is one entry of a `select` option.
type Choice struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Status is a source's health: the answer to setOptions and ping, and the params of statusChanged.
type Status struct {
	Status  string `json:"status"`
	Message string `json:"message,omitempty"` // a plain sentence shown to the user
	URL     string `json:"url,omitempty"`
}

// Status values.
const (
	StatusNotConfigured = "not_configured"
	StatusReady         = "ready"
	StatusUnavailable   = "unavailable"
	StatusAuthRequired  = "auth_required"
)

// Item is one row of the tree: a folder or a file.
type Item struct {
	ID         string   `json:"id"`        // opaque, stable across restarts, ≤ 1024 characters
	ParentID   *string  `json:"parent_id"` // null at the top of the source, so no omitempty
	Label      string   `json:"label"`
	Type       string   `json:"type"`
	ItemsCount *int     `json:"items_count,omitempty"`
	Size       *int64   `json:"size,omitempty"`
	Mime       string   `json:"mime,omitempty"`
	ModifiedAt string   `json:"modified_at,omitempty"`
	DurationMS *int64   `json:"duration_ms,omitempty"`
	Caps       []string `json:"caps,omitempty"`
	Meta       *Meta    `json:"meta,omitempty"`
}

// Item types.
const (
	TypeFolder = "folder"
	TypeFile   = "file"
)

// Caps: what Orbuzo can do with a file.
const (
	CapCaptions   = "cc"  // caption tracks are available from getCaptions
	CapTranscribe = "stt" // the file has speech in an audio track
)

// Meta is an item's optional details, shown by getItem. Unknown values are left out, not guessed.
type Meta struct {
	Title       string `json:"title,omitempty"`
	Author      string `json:"author,omitempty"`
	Language    string `json:"language,omitempty"`
	PublishedAt string `json:"published_at,omitempty"`
	Description string `json:"description,omitempty"`
}

// ItemPage is one page of getItems or search.
type ItemPage struct {
	Items      []Item  `json:"items"`       // never null
	NextCursor *string `json:"next_cursor"` // null on the last page
}

// CaptionTrack is one subtitle track of a file.
type CaptionTrack struct {
	ID        string  `json:"id"`
	Language  *string `json:"language"` // BCP 47, or null when unknown
	Label     string  `json:"label,omitempty"`
	Format    string  `json:"format"` // srt | vtt | ass | ssa | ttml | dfxp
	Generated bool    `json:"generated"`
}

// Captions is the answer to getCaptions.
type Captions struct {
	Tracks []CaptionTrack `json:"tracks"` // never null
}

// Sink is where download sends a file: a one-time address on this computer. Its URL and headers are
// secret, and must never be logged.
type Sink struct {
	Kind    string            `json:"kind"` // "http" in protocol 1.0
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	MaxSize int64             `json:"max_size"`
}

// Downloaded is the answer to download, sent only after the sink accepted the file.
type Downloaded struct {
	FileName string `json:"file_name"`
	Mime     string `json:"mime,omitempty"`
	Size     int64  `json:"size,omitempty"`
}

// Progress is the params of a `progress` notification.
type Progress struct {
	RequestID any    `json:"request_id"`
	Percent   *int   `json:"percent,omitempty"`
	Message   string `json:"message,omitempty"`
}
