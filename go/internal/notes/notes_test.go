package notes_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/irodion/agent-fabric/go/internal/notes"
)

type fields struct{ id, time, extra, resolves, project string }

func note(f fields) string {
	if f.time == "" {
		f.time = `"2026-10-31T17:05:12Z"`
	}
	if f.resolves == "" {
		f.resolves = "null"
	}
	if f.project == "" {
		f.project = `"github.com/me/p"`
	}
	return fmt.Sprintf("---\nschema: \"fabric.note/1\"\nid: \"%s\"\nkind: \"status\"\nagent: {\"name\": \"Codex\"}\n"+
		"project: %s\ncwd: \"~/x\"\nbranch: null\ncommit: null\ntime: %s\nrefs: []\nresolves: %s\n%s---\ntext\n",
		f.id, f.project, f.time, f.resolves, f.extra)
}

// The Python kb's Inbox.read().open() takes, of these files, n000002, n000006, n000009, n00000c, n00000d and n000011.
func TestOpenReadsTheNotesThePythonKbReads(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"crlf.md":     strings.ReplaceAll(note(fields{id: "n000001"}), "\n", "\r\n"),
		"short.md":    note(fields{id: "n000002", time: `"2026-1-5t3:4:5z"`}),
		"feb30.md":    note(fields{id: "n000003", time: `"2026-02-30T00:00:00Z"`}),
		"leap.md":     note(fields{id: "n000004", time: `"2026-10-31T17:05:60Z"`}),
		"extra.md":    note(fields{id: "n000005", extra: "more: 1\n"}),
		".md":         note(fields{id: "n000006"}),
		"resolves.md": note(fields{id: "n000007", resolves: `"n000001"`}),
		"badid.md":    note(fields{id: "N000008"}),
		"noproj.md":   note(fields{id: "n000009", project: "null"}),
		"x.txt":       note(fields{id: "n000010"}),
		"space.md":    note(fields{id: "n000011", time: `"2026-10- 1T17:05:12Z"`}),
		"crlf2.md":    strings.ReplaceAll(note(fields{id: "n00000c"}), "\n", "\r\n"),
		"cr.md":       strings.ReplaceAll(note(fields{id: "n00000d"}), "\n", "\r"),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var ids []string
	for _, open := range notes.Open(dir) {
		ids = append(ids, open.ID)
	}
	slices.Sort(ids)
	want := []string{"n000002", "n000006", "n000009", "n00000c", "n00000d", "n000011"}
	if !slices.Equal(ids, want) {
		t.Errorf("Open = %v, want %v", ids, want)
	}
}

func TestANoteOutsideGitBelongsToItsFolder(t *testing.T) {
	note, err := notes.Parse(note(fields{id: "n000001", project: "null"}))
	if err != nil || note.Scope() != "~/x" {
		t.Errorf("Parse = %+v, %v; want the scope ~/x", note, err)
	}
}
