// Package notes reads the inbox's `fabric.note/1` files as the Python kb's notes and inbox do (docs/design.md
// §4.10): a note it can't read, field by field, is left out.
package notes

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Machine is the project of a note that holds on this machine in every project (`kb note --machine`).
const Machine = "machine"

const schema = "fabric.note/1"

var (
	kinds = []string{"status", "gotcha", "fix", "decision", "idea"}
	id    = regexp.MustCompile(`^n[0-9a-f]{6}$`)
	// The fields of a note, as Note(**fields) takes them; schema comes off first, and text is the body.
	fields = []string{"id", "kind", "agent", "project", "cwd", "branch", "commit", "time", "refs", "resolves"}
	// strptime's "%Y-%m-%dT%H:%M:%SZ", which takes one digit where two would do, and any case.
	stamp = regexp.MustCompile(`^(?i)(\d{4})-(1[0-2]|0[1-9]|[1-9])-(3[01]|[12]\d|0[1-9]|[1-9]| [1-9])T` +
		`(2[0-3]|[01]\d|\d):([0-5]\d|\d):(6[01]|[0-5]\d|\d)Z$`)
)

// Note is what kb-go reads of a note so far: what the hooks count by, and when it was written and what it says, which
// the waiting list shows of an old status note.
type Note struct {
	ID, Kind string
	Project  *string // nil: outside git, where Cwd names the note's folder
	Cwd      string
	Resolves string // "": resolves none
	Time     time.Time
	Text     string // the note's own words: untrusted
}

// Scope is the project a note belongs to: its project id, or outside git the folder it was written in.
func (n Note) Scope() string {
	if n.Project != nil && *n.Project != "" {
		return *n.Project
	}
	return n.Cwd
}

var errNote = errors.New("not a fabric.note/1 note")

// Parse reads a note as Python's notes.parse does, and fails where it would.
func Parse(text string) (Note, error) {
	split := strings.SplitN(text, "---\n", 3)
	if len(split) != 3 {
		return Note{}, errNote
	}
	values := map[string]any{}
	for line := range strings.SplitSeq(strings.TrimSuffix(split[1], "\n"), "\n") {
		key, raw, _ := strings.Cut(line, ": ")
		var value any
		if err := json.Unmarshal([]byte(raw), &value); err != nil {
			return Note{}, errNote
		}
		values[key] = value
	}
	if values["schema"] != schema {
		return Note{}, errNote
	}
	delete(values, "schema")
	if len(values) != len(fields) {
		return Note{}, errNote
	}
	for _, field := range fields {
		if _, ok := values[field]; !ok {
			return Note{}, errNote
		}
	}
	var note Note
	var ok bool
	if note.ID, ok = values["id"].(string); !ok || !id.MatchString(note.ID) {
		return Note{}, errNote
	}
	if note.Kind, ok = values["kind"].(string); !ok || !slices.Contains(kinds, note.Kind) {
		return Note{}, errNote
	}
	if note.Cwd, ok = values["cwd"].(string); !ok {
		return Note{}, errNote
	}
	agent, ok := values["agent"].(map[string]any)
	if _, named := agent["name"].(string); !ok || !named {
		return Note{}, errNote
	}
	for _, value := range agent {
		if _, ok := value.(string); !ok {
			return Note{}, errNote
		}
	}
	for _, field := range []string{"project", "branch", "commit"} {
		if _, ok := values[field].(string); !ok && values[field] != nil {
			return Note{}, errNote
		}
	}
	if project, ok := values["project"].(string); ok {
		note.Project = &project
	}
	refs, ok := values["refs"].([]any)
	if !ok {
		return Note{}, errNote
	}
	for _, ref := range refs {
		if _, ok := ref.(string); !ok {
			return Note{}, errNote
		}
	}
	if values["resolves"] != nil {
		if note.Resolves, ok = values["resolves"].(string); !ok || !id.MatchString(note.Resolves) {
			return Note{}, errNote
		}
	}
	when, ok := values["time"].(string)
	if note.Time, ok = parseStamp(when); !ok {
		return Note{}, errNote
	}
	note.Text = strings.TrimSuffix(split[2], "\n")
	return note, nil
}

// parseStamp is a note's time, UTC, and whether it is one.
func parseStamp(when string) (time.Time, bool) {
	found := stamp.FindStringSubmatch(when)
	if found == nil {
		return time.Time{}, false
	}
	var n [6]int
	for i := range n {
		n[i], _ = strconv.Atoi(strings.TrimSpace(found[i+1]))
	}
	if n[0] < 1 || n[5] > 59 { // datetime's range: no year 0, no leap second
		return time.Time{}, false
	}
	t := time.Date(n[0], time.Month(n[1]), n[2], n[3], n[4], n[5], 0, time.UTC)
	return t, t.Day() == n[2] // no 31 November
}

// Open reads the inbox's notes still to act on: not a resolution, and not resolved by a later note. A file it can't
// read is left out, as is a folder that isn't there.
func Open(inbox string) []Note {
	entries, _ := os.ReadDir(inbox)
	var all []Note
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(inbox, entry.Name()))
		if err != nil || !utf8.Valid(raw) {
			continue
		}
		// Python reads the file as text, with universal newlines.
		text := strings.ReplaceAll(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\r", "\n")
		if note, err := Parse(text); err == nil {
			all = append(all, note)
		}
	}
	resolved := map[string]bool{}
	for _, note := range all {
		if note.Resolves != "" {
			resolved[note.Resolves] = true
		}
	}
	var open []Note
	for _, note := range all {
		if note.Resolves == "" && !resolved[note.ID] {
			open = append(open, note)
		}
	}
	return open
}
