package tasks_test

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/irodion/agent-fabric/go/internal/tasks"
)

// What the board needs of the store (docs/design.md §4.12): a move for the card as the page showed it.

func TestAMoveForACardThatChangedSinceItWasReadIsRefused(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	shown, err := store.Get(id)
	must(t, err)
	must(t, store.Comment(id, "Codex", "A newer comment the page didn't show.", later))

	if err := store.MoveFrom(id, "doing", shown.Version); !errors.Is(err, tasks.ErrChanged) {
		t.Fatalf("err %v, want ErrChanged", err)
	}
	if !strings.Contains(read(t, store, id), `status: "todo"`) {
		t.Fatal("the card moved")
	}
	now, err := store.Get(id)
	must(t, err)
	must(t, store.MoveFrom(id, "doing", now.Version))
	if !strings.Contains(read(t, store, id), `status: "doing"`) {
		t.Fatal("the card didn't move")
	}
}

func TestAMoveForACardAsReadWithWindowsLineEndingsGoesThrough(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	path := filepath.Join(store.Dir, id, "card.md")
	must(t, os.WriteFile(path, []byte(strings.ReplaceAll(read(t, store, id), "\n", "\r\n")), 0o644))
	shown, err := store.Get(id)
	must(t, err)

	must(t, store.MoveFrom(id, "review", shown.Version))

	if !strings.Contains(read(t, store, id), `status: "review"`) {
		t.Fatal("the card didn't move")
	}
}

func TestOpenGivesAnAttachmentThatPassesTheChecksAndRefusesEveryOther(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	folder := filepath.Join(store.Dir, id)
	secret := filepath.Join(t.TempDir(), "id_ed25519")
	must(t, os.WriteFile(secret, []byte("key"), 0o600))
	must(t, os.Symlink(secret, filepath.Join(folder, "linked.png")))
	must(t, os.Link(secret, filepath.Join(folder, "hard.png")))
	must(t, syscall.Mkfifo(filepath.Join(folder, "pipe.png"), 0o644))
	must(t, os.Mkdir(filepath.Join(folder, "sub"), 0o755))
	must(t, os.WriteFile(filepath.Join(folder, ".hidden.png"), []byte("x"), 0o644))
	must(t, os.WriteFile(filepath.Join(folder, "ok.png"), []byte("png"), 0o644))

	file, err := store.Open(id, "ok.png")
	must(t, err)
	data, err := io.ReadAll(file)
	file.Close()
	if string(data) != "png" || err != nil {
		t.Fatalf("read %q, %v", data, err)
	}
	opened := make(chan error, 1)
	go func() {
		for _, name := range []string{"linked.png", "hard.png", "pipe.png", "sub"} {
			var refused *tasks.Refused
			if file, err := store.Open(id, name); !errors.As(err, &refused) {
				if file != nil {
					file.Close()
				}
				opened <- fmt.Errorf("%s: err %v, want refused", name, err)
				return
			}
		}
		opened <- nil
	}()
	select {
	case err := <-opened:
		must(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("opening a FIFO blocked")
	}
	for _, name := range []string{".hidden.png", "card.md", "../" + id + "/ok.png", "sub/x"} {
		var bad *tasks.BadName
		if _, err := store.Open(id, name); !errors.As(err, &bad) {
			t.Errorf("%s: err %v, want BadName", name, err)
		}
	}
	if _, err := store.Open(id, "gone.png"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("gone.png: err %v", err)
	}
	if _, err := store.Open("t000000", "ok.png"); !errors.Is(err, tasks.ErrNoCard) {
		t.Errorf("no card: err %v", err)
	}
}

func TestACommentIsHeldToANotesLengthWithItsLineEndsAsLF(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	// as a browser sends a textarea's line breaks: CRLF, one character each as the page counted them; 501 as sent
	fits := strings.Repeat("ab\r\n", 125) + "x"
	must(t, store.Comment(id, "panel", fits, later))
	if !strings.HasSuffix(read(t, store, id), " · panel\n"+strings.Repeat("ab\n", 125)+"x\n") {
		t.Fatalf("card:\n%s", read(t, store, id))
	}
	before := read(t, store, id)
	for text, why := range map[string]string{
		strings.Repeat("é", 501): "the comment is 501 characters; keep it to 500 characters",
		"bad\xff":                "the comment isn't UTF-8",
		" \r\n\t":                "the comment is empty",
	} {
		if err := store.Comment(id, "panel", text, later); err == nil || err.Error() != why {
			t.Errorf("%q: err %v, want %q", text, err, why)
		}
		if _, err := tasks.CommentText(text); err == nil || err.Error() != why {
			t.Errorf("CommentText(%q): err %v, want %q", text, err, why)
		}
	}
	if read(t, store, id) != before {
		t.Fatal("a refused comment was written")
	}
}

func TestAMoveForAVersionThatIsntOneIsRefused(t *testing.T) {
	store := newStore(t)
	id := add(t, store, "a", "todo")
	for _, version := range []string{"", "0", strings.Repeat("0", 64)} {
		if err := store.MoveFrom(id, "doing", version); !errors.Is(err, tasks.ErrChanged) {
			t.Errorf("%q: err %v, want ErrChanged", version, err)
		}
	}
}
