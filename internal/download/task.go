// Package download implements Segra's segmented HTTP download engine.
package download

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

// Status is the lifecycle state of a task.
type Status string

const (
	StatusQueued      Status = "queued"
	StatusDownloading Status = "downloading"
	StatusPaused      Status = "paused"
	StatusCompleted   Status = "completed"
	StatusFailed      Status = "failed"
)

// Task is one download. The manager owns the authoritative copy; List and
// Get return snapshots.
type Task struct {
	ID           string    `json:"id"`
	URL          string    `json:"url"`
	FinalURL     string    `json:"finalUrl,omitempty"`
	FileName     string    `json:"fileName"`
	Dir          string    `json:"dir"`
	Size         int64     `json:"size"` // -1 when the server does not say
	Downloaded   int64     `json:"downloaded"`
	Status       Status    `json:"status"`
	Error        string    `json:"error,omitempty"`
	Connections  int       `json:"connections"`
	Resumable    bool      `json:"resumable"`
	ETag         string    `json:"etag,omitempty"`
	LastModified string    `json:"lastModified,omitempty"`
	ContentType  string    `json:"contentType,omitempty"`
	Referer      string    `json:"referer,omitempty"`
	UserAgent    string    `json:"userAgent,omitempty"`
	Cookie       string    `json:"-"`
	CreatedAt    time.Time `json:"createdAt"`
	StartedAt    time.Time `json:"startedAt,omitempty"`
	CompletedAt  time.Time `json:"completedAt,omitempty"`

	// Speed is bytes per second, filled in by the manager while running.
	Speed int64 `json:"-"`

	// Interrupted says the task was on its way when the app last quit, and
	// not paused by the user: only these continue on launch. Load sets it;
	// resuming the task clears it, and it never reaches tasks.json, where
	// the status the task had when it ran says it for the next launch.
	Interrupted bool `json:"-"`

	// Segments is the live progress of the byte ranges, one per block the
	// panel draws. The manager rewrites the slice on every tick, so a
	// snapshot never sees it change under it. The .part metadata, not this
	// field, is what survives a restart.
	Segments []SegmentProgress `json:"-"`
}

// SegmentProgress is how much of one byte range is on disk.
type SegmentProgress struct {
	Start int64 `json:"start"`
	Done  int64 `json:"done"`
	Total int64 `json:"total"` // -1 when the server gave no length
}

// Path is the final path of the task's file.
func (t Task) Path() string { return filepath.Join(t.Dir, t.FileName) }

// DisplayName is what the list calls the task: the name its file lands under,
// or, until a server has said it, the most the URL can tell. A queued task
// that has never been probed has no file name yet, and a row with no name on
// it tells the user nothing; the link's own file, or the site it points at,
// does.
func (t Task) DisplayName() string {
	if name := strings.TrimSpace(t.FileName); name != "" {
		return name
	}
	u, err := url.Parse(t.URL)
	if err != nil {
		return "download"
	}
	host := strings.TrimPrefix(u.Host, "www.")
	tail := strings.TrimSpace(filepath.Base(u.Path))
	if unescaped, err := url.PathUnescape(tail); err == nil {
		tail = unescaped
	}
	switch {
	case namesFile(tail):
		return Sanitize(tail)
	case tail != "" && tail != "/" && tail != "." && host != "":
		// Not a file name, so not sanitized as one: a page's address keeps
		// its slash, and a long one is cut for the row rather than mangled.
		// Its escapes are decoded by now, though, so a %0A would break the
		// row (and the tray's one-per-line tip) in two.
		return clip(cleanDisplay(host+"/"+tail), 120)
	case host != "":
		return clip(cleanDisplay(host), 120)
	default:
		return "download"
	}
}

// cleanDisplay drops the control characters a row cannot show: a name they
// reach is painted on one line, and the tray tip is one line per task.
func cleanDisplay(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

// clip cuts s to at most n bytes, at a rune boundary, and marks the cut.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	keep := n
	for keep > 0 && !utf8Start(s[keep]) {
		keep--
	}
	return s[:keep] + "…"
}

// namesFile says whether a URL's last segment is a file's name rather than a
// page's: its extension is letters, or letters and digits ("mp4", "7z"), and
// not the digits a version ends on ("v1.6.0" ends in ".0", a page).
func namesFile(tail string) bool {
	ext := filepath.Ext(tail)
	if len(ext) < 2 {
		return false
	}
	letter := false
	for _, r := range ext[1:] {
		switch {
		case unicode.IsLetter(r):
			letter = true
		case !unicode.IsDigit(r):
			return false
		}
	}
	return letter
}

// FinishedAt is when the download ended, which is what the history ages a
// finished record by: the moment it landed, or, for a task that failed, when
// it last started, or when it was created if it never did.
func (t Task) FinishedAt() time.Time {
	switch {
	case !t.CompletedAt.IsZero():
		return t.CompletedAt
	case !t.StartedAt.IsZero():
		return t.StartedAt
	default:
		return t.CreatedAt
	}
}

// Percent is the completed fraction in [0, 1], or 0 when the size is not
// known yet.
func (t Task) Percent() float64 {
	if t.Size <= 0 {
		return 0
	}
	p := float64(t.Downloaded) / float64(t.Size)
	if p < 0 {
		return 0
	}
	if p > 1 {
		return 1
	}
	return p
}

// Remaining is the number of bytes left, or -1 when unknown.
func (t Task) Remaining() int64 {
	if t.Size < 0 {
		return -1
	}
	if r := t.Size - t.Downloaded; r > 0 {
		return r
	}
	return 0
}

// Active reports whether the task holds a download slot or waits for one.
func (s Status) Active() bool {
	return s == StatusQueued || s == StatusDownloading
}

// Complete reports whether the task is done.
func (s Status) Complete() bool { return s == StatusCompleted }

// Finished reports whether the task is over: it either landed or failed.
// These are the records the history holds, and the only ones it may drop; a
// paused task is work not yet done.
func (s Status) Finished() bool { return s == StatusCompleted || s == StatusFailed }

// CreateRequest is what a caller asks the manager to download.
type CreateRequest struct {
	URL         string `json:"url"`
	FileName    string `json:"fileName,omitempty"`
	Dir         string `json:"dir,omitempty"`
	Referer     string `json:"referer,omitempty"`
	UserAgent   string `json:"userAgent,omitempty"`
	Cookie      string `json:"cookie,omitempty"`
	Connections int    `json:"connections,omitempty"`
}

// Config is the manager's runtime configuration.
type Config struct {
	// Dir is the default download directory.
	Dir string
	// Connections is the default number of connections per task.
	Connections int
	// MaxConcurrent is the number of tasks that download at once.
	MaxConcurrent int
}

func (c Config) withDefaults() Config {
	if c.Connections <= 0 {
		c.Connections = 32
	}
	if c.Connections > 64 {
		c.Connections = 64
	}
	if c.MaxConcurrent <= 0 {
		c.MaxConcurrent = 3
	}
	if c.MaxConcurrent > 16 {
		c.MaxConcurrent = 16
	}
	return c
}

// EventKind tells what happened to a task.
type EventKind string

const (
	EventCreated   EventKind = "created"
	EventCompleted EventKind = "completed"
	EventFailed    EventKind = "failed"
)

// Event is delivered to the manager's event listener.
type Event struct {
	Kind EventKind
	Task Task
}

func newID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

func normalizeRequest(req CreateRequest, cfg Config) (CreateRequest, error) {
	raw := strings.TrimSpace(req.URL)
	if raw == "" {
		return req, fmt.Errorf("URL is required")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return req, fmt.Errorf("invalid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return req, fmt.Errorf("only http and https URLs are supported")
	}
	if u.Host == "" {
		return req, fmt.Errorf("invalid URL: missing host")
	}
	req.URL = u.String()
	if strings.TrimSpace(req.Dir) == "" {
		req.Dir = cfg.Dir
	}
	if req.Connections <= 0 {
		req.Connections = cfg.Connections
	}
	if req.Connections > 64 {
		req.Connections = 64
	}
	return req, nil
}
