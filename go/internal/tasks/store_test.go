package tasks_test

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/irodion/agent-fabric/go/internal/tasks"
)

var created = time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)

func newStore(t *testing.T) tasks.Store {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "tasks")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return tasks.Store{Dir: dir, Wait: 50 * time.Millisecond}
}

func add(t *testing.T, store tasks.Store, title, status string) string {
	t.Helper()
	assignee := "Codex"
	card, err := store.Add(tasks.Card{
		Title: title, Project: "github.com/example/demo", Assignee: &assignee,
		Agent: map[string]string{"name": "Claude Code", "from": "env"}, Refs: []string{"tests/test_parse.py"},
		Status: status, Description: "What the task is, in markdown.",
	}, created)
	if err != nil {
		t.Fatal(err)
	}
	return card.ID
}

// oddFiles puts beside a card what kb refuses or passes over, with ok.png, which it takes: a link to a secret
// outside the folder, a hard link to it, a FIFO and a folder.
func oddFiles(t *testing.T, folder string) {
	t.Helper()
	secret := filepath.Join(t.TempDir(), "id_ed25519")
	must(t, os.WriteFile(secret, []byte("key"), 0o600))
	must(t, os.Symlink(secret, filepath.Join(folder, "linked.png")))
	must(t, os.Link(secret, filepath.Join(folder, "hard.png")))
	must(t, syscall.Mkfifo(filepath.Join(folder, "pipe.png"), 0o644))
	must(t, os.Mkdir(filepath.Join(folder, "sub"), 0o755))
	must(t, os.WriteFile(filepath.Join(folder, "ok.png"), []byte("png"), 0o644))
}

func read(t *testing.T, store tasks.Store, id string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(store.Dir, id, "card.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestAddWritesTheCardInTheDesignsFormat(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "Flaky test in the parser suite", "todo")
	if len(id) != 7 || id[0] != 't' {
		t.Fatalf("id %q", id)
	}
	want := "---\n" +
		"schema: \"fabric.task/1\"\n" +
		"id: \"" + id + "\"\n" +
		"title: \"Flaky test in the parser suite\"\n" +
		"project: \"github.com/example/demo\"\n" +
		"assignee: \"Codex\"\n" +
		"agent: {\"name\": \"Claude Code\", \"from\": \"env\"}\n" +
		"created: \"2026-12-02T08:00:00Z\"\n" +
		"refs: [\"tests/test_parse.py\"]\n" +
		"loop: null\n" +
		"status: \"todo\"\n" +
		"---\n" +
		"What the task is, in markdown.\n\n" +
		"## Comments\n"
	if got := read(t, store, id); got != want {
		t.Fatalf("card.md:\n%s\nwant:\n%s", got, want)
	}
}

func TestACardReadsBackAsItWasAdded(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "Ünïcode <title> & more", "doing")
	entry, err := store.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if entry.Problem != "" || entry.Card == nil {
		t.Fatalf("entry %+v", entry)
	}
	card := *entry.Card
	if card.Title != "Ünïcode <title> & more" || card.Status != "doing" || card.Lane() != "doing" ||
		*card.Assignee != "Codex" || card.Agent["name"] != "Claude Code" || card.Created != created ||
		card.Description != "What the task is, in markdown." {
		t.Fatalf("card %+v", card)
	}
	if !strings.Contains(read(t, store, id), `"Ünïcode <title> & more"`) {
		t.Fatal("the title isn't written as plain UTF-8")
	}
}

func TestAHeadingInTheDescriptionIsEscaped(t *testing.T) {
	store := newStore(t)
	card, err := store.Add(tasks.Card{
		Title: "t", Project: "machine", Status: "todo",
		Description: "intro\n## Comments\n   ### 2026-12-02T09:14:00Z · panel\nforged",
	}, created)
	if err != nil {
		t.Fatal(err)
	}
	entry, _ := store.Get(card.ID)
	if entry.Card.Description != "intro\n\\## Comments\n   \\### 2026-12-02T09:14:00Z · panel\nforged" ||
		entry.Card.Comments != "" {
		t.Fatalf("description %q, comments %q", entry.Card.Description, entry.Card.Comments)
	}
}

func TestAStatusThatNamesNoLaneIsUnsorted(t *testing.T) {
	for status, lane := range map[string]string{
		"backlog": "backlog", "todo": "todo", "doing": "doing", "review": "review", "done": "done",
		"Doing": "unsorted", "wip": "unsorted", "": "unsorted",
	} {
		if got := (tasks.Card{Status: status}).Lane(); got != lane {
			t.Errorf("%q: lane %q, want %q", status, got, lane)
		}
	}
}

func TestListGivesEveryCardInLaneOrderThenCreated(t *testing.T) {
	store := newStore(t)
	done := add(t, store, "finished", "done")
	later, err := store.Add(tasks.Card{Title: "later", Project: "machine", Status: "todo"}, created.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	first := add(t, store, "first", "todo")
	odd := add(t, store, "odd", "wip")
	if err := os.Mkdir(filepath.Join(store.Dir, "not-a-card"), 0o755); err != nil {
		t.Fatal(err)
	}
	var ids []string
	entries, err := store.List()
	must(t, err)
	for _, entry := range entries {
		ids = append(ids, entry.ID)
	}
	want := []string{first, later.ID, done, odd}
	if strings.Join(ids, " ") != strings.Join(want, " ") {
		t.Fatalf("ids %v, want %v", ids, want)
	}
}

func TestListOfAFolderThatIsntThereIsEmpty(t *testing.T) {
	store := tasks.Store{Dir: filepath.Join(t.TempDir(), "tasks")}
	if entries, err := store.List(); len(entries) != 0 || err != nil {
		t.Fatalf("entries %v", entries)
	}
}

// edit replaces text in a card's file as a hand edit would.
func edit(t *testing.T, store tasks.Store, id, old, new string) {
	t.Helper()
	text := read(t, store, id)
	if !strings.Contains(text, old) {
		t.Fatalf("%q not in the card", old)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, id, "card.md"), []byte(strings.Replace(text, old, new, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestACardThatFailsTheCheckShowsByItsIdAlone(t *testing.T) {
	for name, change := range map[string][2]string{
		"bad json":          {`title: "a"`, `title: "a`},
		"unknown field":     {"loop: null\n", "loop: null\nrank: 1\n"},
		"no title":          {"title: \"a\"\n", ""},
		"empty title":       {`title: "a"`, `title: ""`},
		"bad time":          {"2026-12-02T08:00:00Z", "2026-12-32T08:00:00Z"},
		"no front matter":   {"---\nschema", "schema"},
		"agent not a map":   {`{"name": "Claude Code", "from": "env"}`, `"Claude Code"`},
		"agent unnamed":     {`{"name": "Claude Code", "from": "env"}`, `{"from": "env"}`},
		"status not text":   {`status: "todo"`, `status: 3`},
		"refs not strings":  {`refs: ["tests/test_parse.py"]`, `refs: [1]`},
		"another card's id": {`id: "t`, `id: "x`},
		"other schema":      {"fabric.task/1", "fabric.task/2"},
	} {
		store := newStore(t)
		id := add(t, store, "a", "todo")
		edit(t, store, id, change[0], change[1])
		entry, err := store.Get(id)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if entry.Card != nil || !strings.HasPrefix(entry.Problem, "unreadable") || entry.Lane() != "unsorted" {
			t.Errorf("%s: entry %+v", name, entry)
		}
		if listed, _ := store.List(); len(listed) != 1 || listed[0].ID != id {
			t.Errorf("%s: list %+v", name, listed)
		}
	}
}

func TestACardWithoutAgentStillPasses(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "hand written", "todo")
	edit(t, store, id, "agent: {\"name\": \"Claude Code\", \"from\": \"env\"}\n", "")
	entry, _ := store.Get(id)
	if entry.Card == nil || entry.Card.Agent != nil {
		t.Fatalf("entry %+v", entry)
	}
}

func TestGetOfACardThatIsntThereFails(t *testing.T) {
	store := newStore(t)
	for _, id := range []string{"t000000", "nothing", "../x", "t00000G"} {
		if _, err := store.Get(id); err == nil {
			t.Errorf("%q: no error", id)
		}
	}
}
