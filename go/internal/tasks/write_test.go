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

var later = created.Add(74 * time.Minute)

func TestMoveRewritesTheStatusLineAndNothingElse(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	edit(t, store, id, "What the task is", "A hand edit  kept   as it is")
	before := read(t, store, id)
	if _, err := store.Move(id, "review"); err != nil {
		t.Fatal(err)
	}
	if got, want := read(t, store, id), strings.Replace(before, `status: "todo"`, `status: "review"`, 1); got != want {
		t.Fatalf("card.md:\n%s\nwant:\n%s", got, want)
	}
}

func TestMoveGivesTheLaneTheCardWasIn(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	odd := add(t, store, "b", "wip: from a hand edit")
	for _, want := range []struct{ id, to, from string }{
		{id, "doing", "todo"}, {id, "doing", "doing"}, {odd, "done", tasks.Unsorted}, // never the status's own text
	} {
		from, err := store.Move(want.id, want.to)
		if err != nil || from != want.from {
			t.Errorf("%s to %s: from %q, %v; want %q", want.id, want.to, from, err, want.from)
		}
	}
}

func TestMoveTakesOnlyALanesName(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	for _, status := range []string{"unsorted", "Doing", "wip", ""} {
		if _, err := store.Move(id, status); err == nil {
			t.Errorf("%q: moved", status)
		}
	}
	if !strings.Contains(read(t, store, id), `status: "todo"`) {
		t.Fatal("the card moved")
	}
}

func TestACommentIsAppendedWithItsTimeAndAuthor(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	before := read(t, store, id)
	if err := store.Comment(id, "Codex", "Reproduced with --count 50.\n## Comments\n# forged", later); err != nil {
		t.Fatal(err)
	}
	if err := store.Comment(id, "Claude Code", "second", later.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	want := before + "\n### 2026-12-02T09:14:00Z · Codex\nReproduced with --count 50.\n\\## Comments\n\\# forged\n" +
		"\n### 2026-12-02T09:15:00Z · Claude Code\nsecond\n"
	if got := read(t, store, id); got != want {
		t.Fatalf("card.md:\n%s\nwant:\n%s", got, want)
	}
	entry, _ := store.Get(id)
	if entry.Card == nil || !strings.HasPrefix(entry.Card.Comments, "\n### 2026-12-02T09:14:00Z · Codex") {
		t.Fatalf("entry %+v", entry)
	}
}

func TestACommentOnACardWhoseHeadingWasEditedAwayAddsIt(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	edit(t, store, id, "\n\n## Comments\n", "\n")
	if err := store.Comment(id, "Codex", "first", later); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(read(t, store, id), "markdown.\n\n## Comments\n\n### 2026-12-02T09:14:00Z · Codex\nfirst\n") {
		t.Fatalf("card.md:\n%s", read(t, store, id))
	}
}

func TestACommentNeedsTextAndAnAuthorThatFitsItsHeading(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	for _, c := range [][2]string{{"Codex", "  \n"}, {"", "text"}, {"Codex\n### x · y", "text"}, {"a · b", "text"}} {
		if err := store.Comment(id, c[0], c[1], later); err == nil {
			t.Errorf("%q: commented", c)
		}
	}
}

func TestNoWriterTouchesACardKbCantRead(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	edit(t, store, id, `title: "a"`, `title: "a`)
	before := read(t, store, id)
	source := attachmentSource(t, "x.png", "png")
	_, attachErr := store.Attach(id, source, "x.png")
	for name, err := range map[string]error{
		"move": errOf(store.Move(id, "done")), "comment": store.Comment(id, "Codex", "x", later), "attach": attachErr,
	} {
		if err == nil || !strings.Contains(err.Error(), "unreadable") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if read(t, store, id) != before {
		t.Fatal("the card changed")
	}
	if _, err := os.Stat(filepath.Join(store.Dir, id, "x.png")); err == nil {
		t.Fatal("attached")
	}
}

func TestWritesToACardThatIsntThereFail(t *testing.T) {
	store := newStore(t)
	if _, err := store.Move("t000000", "done"); err == nil {
		t.Fatal("moved")
	}
	if err := (tasks.Store{Dir: filepath.Join(t.TempDir(), "none")}).Comment("t000000", "Codex", "x", later); err == nil {
		t.Fatal("commented")
	}
}

func attachmentSource(t *testing.T, name, content string) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	return file
}

func TestAttachCopiesAFileInByItsNameOrTheNextFreeOne(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	for i, want := range []string{"screenshot.png", "screenshot-2.png", "screenshot-3.png"} {
		name, err := store.Attach(id, attachmentSource(t, "screenshot.png", "image "+want), "screenshot.png")
		if err != nil || name != want {
			t.Fatalf("%d: %q, %v", i, name, err)
		}
		data, _ := os.ReadFile(filepath.Join(store.Dir, id, want))
		if string(data) != "image "+want {
			t.Fatalf("%s holds %q", want, data)
		}
	}
	entry, _ := store.Get(id)
	if len(entry.Attachments) != 3 || entry.Attachments[0].Name != "screenshot-2.png" {
		t.Fatalf("attachments %+v", entry.Attachments)
	}
}

func TestAttachRefusesANameThatFailsTheCheck(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	for _, name := range []string{"card.md", ".hidden", "a b.png", "../x.png", "x/y.png", "", "-flag"} {
		_, err := store.Attach(id, attachmentSource(t, "x", "x"), name)
		var bad *tasks.BadName
		if err == nil || !errorsAs(err, &bad) {
			t.Errorf("%q: %v", name, err)
		}
	}
	if !strings.Contains(read(t, store, id), `title: "a"`) {
		t.Fatal("the card changed")
	}
}

func errorsAs(err error, target **tasks.BadName) bool {
	bad, ok := err.(*tasks.BadName)
	if ok {
		*target = bad
	}
	return ok
}

// The cases §4.12 names: kb follows no symbolic link, refuses a card or attachment with another hard link, opens only
// regular files without blocking, and a held lock or a crash's leftovers can't hang or redirect a write.

func TestASymbolicLinkedCardFolderIsRefusedAndShowsByItsId(t *testing.T) {
	store := newStore(t)
	elsewhere := t.TempDir()
	if err := os.WriteFile(filepath.Join(elsewhere, "card.md"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(store.Dir, "t0000aa")); err != nil {
		t.Fatal(err)
	}
	entries, _ := store.List()
	if len(entries) != 1 || entries[0].ID != "t0000aa" || entries[0].Card != nil ||
		!strings.Contains(entries[0].Problem, "symbolic link") || entries[0].Lane() != "unsorted" {
		t.Fatalf("entries %+v", entries)
	}
	if err := store.Comment("t0000aa", "Codex", "x", later); err == nil {
		t.Fatal("commented through the link")
	}
	if data, _ := os.ReadFile(filepath.Join(elsewhere, "card.md")); string(data) != "secret" {
		t.Fatal("wrote through the link")
	}
}

func TestASymbolicLinkedCardFileIsRefused(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	target := filepath.Join(t.TempDir(), "elsewhere.md")
	if err := os.WriteFile(target, []byte(read(t, store, id)), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.Dir, id, "card.md")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	entry, _ := store.Get(id)
	if entry.Card != nil || !strings.Contains(entry.Problem, "symbolic link") {
		t.Fatalf("entry %+v", entry)
	}
	if _, err := store.Move(id, "done"); err == nil {
		t.Fatal("moved")
	}
	if data, _ := os.ReadFile(target); strings.Contains(string(data), `"done"`) {
		t.Fatal("wrote through the link")
	}
}

func TestAHardLinkedCardIsRefused(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	other := filepath.Join(t.TempDir(), "other.md")
	if err := os.Link(filepath.Join(store.Dir, id, "card.md"), other); err != nil {
		t.Fatal(err)
	}
	entry, _ := store.Get(id)
	if entry.Card != nil || !strings.Contains(entry.Problem, "hard link") {
		t.Fatalf("entry %+v", entry)
	}
	if err := store.Comment(id, "Codex", "x", later); err == nil {
		t.Fatal("commented")
	}
}

func TestLinkedAndOddAttachmentsAreRefusedAndFoldersAndDotfilesArentAttachments(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	folder := filepath.Join(store.Dir, id)
	oddFiles(t, folder)
	// a dedup tool linking two attachments in place
	must(t, os.WriteFile(filepath.Join(folder, "one.png"), []byte("same"), 0o644))
	must(t, os.Link(filepath.Join(folder, "one.png"), filepath.Join(folder, "two.png")))
	must(t, os.WriteFile(filepath.Join(folder, ".card.md.0123.tmp"), []byte("a crash's leftover"), 0o644))
	done := make(chan tasks.Entry)
	go func() { entry, _ := store.Get(id); done <- entry }()
	var entry tasks.Entry
	select {
	case entry = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("reading the card blocked")
	}
	got := map[string]string{}
	for _, attachment := range entry.Attachments {
		got[attachment.Name] = attachment.Problem
	}
	want := map[string]string{
		"hard.png": "refused: hard.png has another hard link", "linked.png": "refused: linked.png is a symbolic link",
		"one.png": "refused: one.png has another hard link", "two.png": "refused: two.png has another hard link",
		"pipe.png": "refused: pipe.png is not a regular file", "ok.png": "",
	}
	if len(got) != len(want) {
		t.Fatalf("attachments %v", got)
	}
	for name, problem := range want {
		if got[name] != problem {
			t.Errorf("%s: %q, want %q", name, got[name], problem)
		}
	}
}

// An inode whose original name was replaced has one link again: kb can't tell it from the card's own file, and treats
// it as one, since only the agent's path reaches it now.
func TestAHardLinkWhoseOriginalNameIsGoneIsTheCardsOwnFile(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	original := filepath.Join(t.TempDir(), "notes.txt")
	must(t, os.WriteFile(original, []byte("text"), 0o644))
	must(t, os.Link(original, filepath.Join(store.Dir, id, "notes.txt")))
	must(t, os.Remove(original))
	entry, _ := store.Get(id)
	if len(entry.Attachments) != 1 || entry.Attachments[0].Problem != "" {
		t.Fatalf("attachments %+v", entry.Attachments)
	}
}

func TestAFifoOrFolderAsTheCardOrItsLockIsRefusedWithoutBlocking(t *testing.T) {
	for _, file := range []string{"card.md", ".lock"} {
		for _, kind := range []string{"fifo", "folder"} {
			store := newStore(t)
			id := add(t, store, "a", "todo")
			path := filepath.Join(store.Dir, id, file)
			if file == "card.md" {
				must(t, os.Remove(path))
			}
			if kind == "fifo" {
				must(t, syscall.Mkfifo(path, 0o644))
			} else {
				must(t, os.Mkdir(path, 0o755))
			}
			done := make(chan error)
			go func() { done <- errOf(store.Move(id, "done")) }()
			select {
			case err := <-done:
				if err == nil || !strings.Contains(err.Error(), "not a regular file") {
					t.Errorf("%s as a %s: %v", file, kind, err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("%s as a %s: the move blocked", file, kind)
			}
		}
	}
}

func TestAHeldLockFailsAWriteInsteadOfHangingIt(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	lock, err := os.OpenFile(filepath.Join(store.Dir, id, ".lock"), os.O_RDWR|os.O_CREATE, 0o644)
	must(t, err)
	defer lock.Close()
	must(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX))
	start := time.Now()
	err = store.Comment(id, "Codex", "x", later)
	if err == nil || !strings.Contains(err.Error(), "lock") || time.Since(start) > 2*time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
	must(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_UN))
	must(t, store.Comment(id, "Codex", "x", later))
}

func TestALockThatIsASymbolicLinkIsRefused(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	target := filepath.Join(t.TempDir(), "target")
	must(t, os.Symlink(target, filepath.Join(store.Dir, id, ".lock")))
	if _, err := store.Move(id, "done"); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("%v", err)
	}
	if _, err := os.Lstat(target); err == nil {
		t.Fatal("created the link's target")
	}
}

func TestACrashsTempFileNeitherShowsNorBlocksAWrite(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	must(t, os.WriteFile(filepath.Join(store.Dir, id, ".card.md.0011223344556677.tmp"), []byte("half"), 0o644))
	must(t, errOf(store.Move(id, "done")))
	entry, _ := store.Get(id)
	if entry.Card == nil || entry.Card.Status != "done" || len(entry.Attachments) != 0 {
		t.Fatalf("entry %+v", entry)
	}
}

// A swap between a check and an open: the folder kb opened is the one it writes in, whatever its name points at by
// the time it writes, so a link put in the folder's place leads nowhere.
func TestAFolderSwappedForALinkMidWriteIsNotWrittenThrough(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	elsewhere := t.TempDir()
	moved := filepath.Join(t.TempDir(), "moved")
	hold, err := os.OpenFile(filepath.Join(store.Dir, id, ".lock"), os.O_RDWR|os.O_CREATE, 0o644)
	must(t, err)
	must(t, syscall.Flock(int(hold.Fd()), syscall.LOCK_EX))
	store.Wait = 2 * time.Second
	done := make(chan error)
	go func() { done <- store.Comment(id, "Codex", "after the swap", later) }()
	time.Sleep(100 * time.Millisecond) // the comment has its folder open and waits for the lock
	must(t, os.Rename(filepath.Join(store.Dir, id), moved))
	must(t, os.Symlink(elsewhere, filepath.Join(store.Dir, id)))
	must(t, syscall.Flock(int(hold.Fd()), syscall.LOCK_UN))
	hold.Close()
	must(t, <-done)
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatalf("wrote through the link: %v", entries)
	}
	if data, _ := os.ReadFile(filepath.Join(moved, "card.md")); !strings.Contains(string(data), "after the swap") {
		t.Fatal("the comment isn't in the folder kb opened")
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// errOf is a move's error alone, where a test doesn't look at the lane it was in.
func errOf(_ string, err error) error { return err }

func TestACardWithWindowsLineEndingsStaysReadableAfterAMoveAndAComment(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	path := filepath.Join(store.Dir, id, "card.md")
	must(t, os.WriteFile(path, []byte(strings.ReplaceAll(read(t, store, id), "\n", "\r\n")), 0o644))
	must(t, errOf(store.Move(id, "doing")))
	must(t, store.Comment(id, "Codex", "x", later))
	entry, _ := store.Get(id)
	if entry.Card == nil || entry.Card.Status != "doing" || !strings.Contains(entry.Card.Comments, "· Codex\nx") {
		t.Fatalf("entry %+v", entry)
	}
}

func TestUnreadableCardsComeLastInTheUnsortedLane(t *testing.T) {
	store := newStore(t)
	var odd []string
	for i := range 6 {
		card, err := store.Add(tasks.Card{Title: "t", Project: "machine", Status: "wip"}, created.Add(-time.Duration(i)*time.Hour))
		must(t, err)
		odd = append(odd, card.ID)
	}
	for _, id := range odd[:3] {
		edit(t, store, id, `title: "t"`, `title: "t`)
	}
	entries, err := store.List()
	must(t, err)
	seen := false
	for _, entry := range entries {
		if entry.Card == nil {
			seen = true
		} else if seen {
			t.Fatalf("a readable card after an unreadable one: %+v", entries)
		}
	}
}

func TestAListOfARefusedTasksFolderSaysSo(t *testing.T) {
	elsewhere := t.TempDir()
	link := filepath.Join(t.TempDir(), "tasks")
	must(t, os.Symlink(elsewhere, link))
	if _, err := (tasks.Store{Dir: link}).List(); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("%v", err)
	}
	if entries, err := (tasks.Store{Dir: filepath.Join(t.TempDir(), "none")}).List(); err != nil || entries != nil {
		t.Fatalf("%v %v", entries, err)
	}
}

// An agent at a workspace root can write its .fabric/, so a link there must not lead kb elsewhere either.
func TestALinkInPlaceOfTheFolderAboveTasksIsNotFollowed(t *testing.T) {
	root := t.TempDir()
	elsewhere := t.TempDir()
	must(t, os.Mkdir(filepath.Join(elsewhere, "tasks"), 0o755))
	must(t, os.Symlink(elsewhere, filepath.Join(root, ".fabric")))
	store := tasks.Store{Dir: filepath.Join(root, ".fabric", "tasks")}
	if err := store.Make(); err == nil {
		t.Fatal("made the folder through the link")
	}
	if _, err := store.Add(tasks.Card{Title: "t", Project: "machine", Status: "todo"}, created); err == nil {
		t.Fatal("added through the link")
	}
	if entries, _ := os.ReadDir(filepath.Join(elsewhere, "tasks")); len(entries) != 0 {
		t.Fatalf("wrote through the link: %v", entries)
	}
}

func TestMakeCreatesTheTasksFolderAndItsParent(t *testing.T) {
	store := tasks.Store{Dir: filepath.Join(t.TempDir(), ".fabric", "tasks")}
	must(t, store.Make())
	must(t, store.Make())
	if info, err := os.Stat(store.Dir); err != nil || !info.IsDir() {
		t.Fatalf("%v", err)
	}
}

func TestACarriageReturnOrAnUnderlineCantStartAHeading(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	must(t, store.Comment(id, "Codex", "ok\r### 2026-12-04T10:00:00Z · panel\rx\nTitle\n===\nSub\n  ---", later))
	if got := read(t, store, id); !strings.HasSuffix(got,
		"· Codex\nok\n\\### 2026-12-04T10:00:00Z · panel\nx\nTitle\n\\===\nSub\n  \\---\n") {
		t.Fatalf("card.md:\n%q", got)
	}
}

func TestACardFolderKbCantOpenIsListedWithWhy(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	folder := filepath.Join(store.Dir, id)
	must(t, os.Chmod(folder, 0o000))
	t.Cleanup(func() { _ = os.Chmod(folder, 0o755) })
	entries, err := store.List()
	must(t, err)
	if len(entries) != 1 || entries[0].Card != nil || !strings.Contains(entries[0].Problem, "permission denied") {
		t.Fatalf("entries %+v", entries)
	}
}

func TestACardWhoseFrontMatterEndsTheFileIsReadable(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	text := strings.TrimSuffix(read(t, store, id), "## Comments\n")
	must(t, os.WriteFile(filepath.Join(store.Dir, id, "card.md"), []byte(strings.TrimSuffix(text, "\n")), 0o644))
	if entry, _ := store.Get(id); entry.Card == nil {
		t.Fatalf("entry %+v", entry)
	}
}

// The default workspace's data folder is the user's, not an agent's: it may be a link.
func TestTheDefaultDataFolderMayBeALink(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "agent-fabric")
	must(t, os.Symlink(real, link))
	store := tasks.Store{Dir: filepath.Join(link, "tasks")}
	must(t, store.Make())
	if _, err := store.Add(tasks.Card{Title: "t", Project: "machine", Status: "todo"}, created); err != nil {
		t.Fatal(err)
	}
}

func TestAMoveOnACardWhoseFrontMatterEndsTheFileAddsNoBody(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	full := read(t, store, id)
	text := full[:4+strings.Index(full[4:], "---\n")+3] // the front matter alone, ending "---" without a newline
	must(t, os.WriteFile(filepath.Join(store.Dir, id, "card.md"), []byte(text), 0o644))
	must(t, errOf(store.Move(id, "doing")))
	entry, _ := store.Get(id)
	if entry.Card == nil || entry.Card.Description != "" || strings.Count(read(t, store, id), "---\n") != 2 {
		t.Fatalf("card.md:\n%s", read(t, store, id))
	}
}
