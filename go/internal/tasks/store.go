package tasks

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// Store is one workspace's `tasks/` folder.
type Store struct {
	Dir  string
	Wait time.Duration // how long a write waits for a card's lock; 0: two seconds
}

// Entry is a card as a list or a reader sees it: its card, or why kb can't read it or refuses it, by its id alone.
type Entry struct {
	ID          string
	Card        *Card
	Problem     string       // "": none; else "unreadable: …" or "refused: …"
	Text        string       // the card's file as read, normalized, where it passed the check; only from Get
	Attachments []Attachment // only from Get
	// AttachmentsProblem is why Attachments may not be all of them: the folder couldn't be listed whole.
	AttachmentsProblem string
}

// Attachment is a file beside a card, with why kb refuses it, if it does.
type Attachment struct {
	Name, Problem string
}

// Version names the card's text as Get read it, for a move of the card as it was then (MoveFrom).
func (e Entry) Version() string { return version(e.Text) }

// Lane is the entry's lane: its card's, or Unsorted where it has none.
func (e Entry) Lane() string {
	if e.Card == nil {
		return Unsorted
	}
	return e.Card.Lane()
}

const (
	cardFile = "card.md"
	lockFile = ".lock"
)

// ErrNoCard is a card id with no folder in the workspace's tasks.
var ErrNoCard = errors.New("no such card in this workspace")

// notAnID is a name that can't be a card's id, so no card of the workspace has it: ErrNoCard too.
type notAnID string

func (e notAnID) Error() string {
	return fmt.Sprintf("%q is no card id: t and 6 hex digits", string(e))
}

func (e notAnID) Is(target error) bool { return target == ErrNoCard }

// attachmentName is a plain name: no dotfile, no folder, no space (docs/design.md §4.12).
var attachmentName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// ValidAttachment says whether a name passes the attachment check.
func ValidAttachment(name string) bool { return attachmentName.MatchString(name) && name != cardFile }

// List reads every card in the folder, in lane order, then by created; an id it can't read comes last, in
// Unsorted, by its id. A folder not named as a card's is passed over, and a folder that isn't there has no cards;
// one kb refuses or can't open is an error.
func (s Store) List() ([]Entry, error) {
	root, err := s.root()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	names, err := root.Readdirnames(-1)
	if err != nil {
		return nil, fmt.Errorf("can't list the tasks folder: %w", err)
	}
	var entries []Entry
	for _, name := range names {
		if !ValidID(name) {
			continue
		}
		entry, err := s.entry(root, name, false)
		if errors.Is(err, ErrNoCard) {
			continue // a file of that name, not a folder
		}
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b Entry) int {
		if d := laneIndex(a.Lane()) - laneIndex(b.Lane()); d != 0 {
			return d
		}
		if (a.Card == nil) != (b.Card == nil) { // one kb can't read comes after every card it can
			if a.Card == nil {
				return 1
			}
			return -1
		}
		if a.Card != nil {
			if c := a.Card.Created.Compare(b.Card.Created); c != 0 {
				return c
			}
		}
		return strings.Compare(a.ID, b.ID)
	})
	return entries, nil
}

func laneIndex(lane string) int {
	if i := slices.Index(Lanes, lane); i >= 0 {
		return i
	}
	return len(Lanes)
}

// Get reads one card by its id.
func (s Store) Get(id string) (Entry, error) {
	if !ValidID(id) {
		return Entry{}, notAnID(id)
	}
	root, err := s.root()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Entry{}, fmt.Errorf("%s: %w", id, ErrNoCard)
		}
		return Entry{}, err
	}
	defer root.Close()
	entry, err := s.entry(root, id, true)
	if err != nil {
		return Entry{}, fmt.Errorf("%s: %w", id, err)
	}
	return entry, nil
}

// entry reads a card, and with whole its file's text and its attachments, which only a reader of one card shows.
func (s Store) entry(root *os.File, id string, whole bool) (Entry, error) {
	entry := Entry{ID: id}
	folder, err := openDir(root, id)
	if errors.Is(err, ErrNoCard) {
		return entry, err
	}
	if err != nil { // refused, or one kb can't open: listed with why
		entry.Problem = problem(err)
		return entry, nil
	}
	defer folder.Close()
	card, text, err := readCard(folder, id)
	if err != nil {
		entry.Problem = problem(err)
		return entry, nil
	}
	entry.Card = &card
	if whole {
		entry.Text = text
		entry.Attachments, entry.AttachmentsProblem = attachments(folder)
	}
	return entry, nil
}

func problem(err error) string {
	var refused *Refused
	if errors.As(err, &refused) {
		return "refused: " + refused.Reason
	}
	if errors.Is(err, errUnreadable) {
		return err.Error()
	}
	return "unreadable: " + err.Error()
}

// readCard reads and checks a card's file, giving its text too, normalized as Parse reads it.
func readCard(folder *os.File, id string) (Card, string, error) {
	file, err := openFile(folder, cardFile, unix.O_RDONLY, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return Card{}, "", unreadable("no %s", cardFile)
	}
	if err != nil {
		return Card{}, "", err
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		return Card{}, "", err
	}
	text := normalize(string(data))
	card, err := Parse(id, text)
	return card, text, err
}

// attachments are the files beside the card whose names pass the check, each with why kb refuses it, if it does;
// a folder, a dotfile and any other name aren't attachments. A listing that failed says why, so a short list
// doesn't pass for the whole one.
func attachments(folder *os.File) ([]Attachment, string) {
	names, err := folder.Readdirnames(-1)
	slices.Sort(names)
	var found []Attachment
	problem := ""
	if err != nil {
		problem = "can't list them all: " + err.Error()
	}
	for _, name := range names {
		if !ValidAttachment(name) {
			continue
		}
		attachment := Attachment{Name: name}
		file, err := openFile(folder, name, unix.O_RDONLY, 0)
		var refused *Refused
		switch {
		case err == nil:
			file.Close()
		case errors.As(err, &refused) && refused.Folder:
			continue
		case errors.As(err, &refused):
			attachment.Problem = "refused: " + refused.Reason
		default:
			continue // gone since it was listed, or one kb can't open at all
		}
		found = append(found, attachment)
	}
	return found, problem
}

// Add writes a new card in a folder of its own, created exclusively, drawing a new id where one is taken.
func (s Store) Add(card Card, now time.Time) (Card, error) {
	root, err := s.root()
	if err != nil {
		return Card{}, err
	}
	defer root.Close()
	card.Created = now.UTC().Truncate(time.Second)
	for range 20 {
		card.ID = newID()
		err = unix.Mkdirat(int(root.Fd()), card.ID, 0o755)
		if errors.Is(err, unix.EEXIST) {
			continue
		}
		if err != nil {
			return Card{}, fmt.Errorf("can't create the card's folder: %w", err)
		}
		folder, err := openDir(root, card.ID)
		if err == nil {
			err = replace(folder, Render(card))
			folder.Close()
		}
		if err != nil { // an empty folder would show as an unreadable card
			_ = unix.Unlinkat(int(root.Fd()), card.ID, unix.AT_REMOVEDIR)
			return Card{}, err
		}
		return card, nil
	}
	return Card{}, errors.New("no free card id after 20 draws")
}

func newID() string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return "t" + hex.EncodeToString(b)
}

// ErrChanged is a move of a card as it was read, which has changed since.
var ErrChanged = errors.New("the card has changed since it was read")

// version names a card's text, normalized, as a reader and a writer both read it.
func version(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// Move rewrites the card's status line and nothing else, and gives the lane the card was in: a lane's name, never
// the status's own text, which an agent can write.
func (s Store) Move(id, status string) (string, error) { return s.move(id, status, nil) }

// MoveFrom moves the card only where it is still as it was read, by the Version Get gave, and is ErrChanged where
// not, so that a page left open can't undo a newer move or skip a newer comment (docs/design.md §4.12).
func (s Store) MoveFrom(id, status, read string) (string, error) { return s.move(id, status, &read) }

func (s Store) move(id, status string, read *string) (string, error) {
	if !slices.Contains(Lanes, status) {
		return "", fmt.Errorf("%q is no lane: %s", status, strings.Join(Lanes, ", "))
	}
	var from string
	err := s.update(id, func(text string) (string, error) {
		if read != nil && version(text) != *read { // under the card's lock: no write comes between
			return "", ErrChanged
		}
		card, _ := Parse(id, text) // it passed when update read it
		from = card.Lane()
		head, rest, _ := split(text) // the card passed Parse, so it has front matter
		var lines []string
		for line := range strings.SplitSeq(strings.TrimSuffix(head, "\n"), "\n") {
			if strings.HasPrefix(line, "status: ") {
				line = strings.TrimSuffix(jsonLine("status", status), "\n")
			}
			lines = append(lines, line)
		}
		return "---\n" + strings.Join(lines, "\n") + "\n---\n" + rest, nil
	})
	return from, err
}

// MaxComment is a comment's length at most, in characters: a note's (docs/design.md §4.10).
const MaxComment = 500

// ErrEmpty is a comment with nothing but space, which each writer answers in its own way.
var ErrEmpty = errors.New("the comment is empty")

// CommentText is a comment's text as kb writes it, its line ends LF and its ends trimmed, or why it can't be one:
// what every writer checks, the command and the board alike, so a line break counts once whoever sent it.
func CommentText(text string) (string, error) {
	if !utf8.ValidString(text) { // JSON and the page would show U+FFFD, another text than the one given
		return "", errors.New("the comment isn't UTF-8")
	}
	text = strings.TrimSpace(lineEnd.Replace(text))
	if text == "" {
		return "", ErrEmpty
	}
	if n := utf8.RuneCountInString(text); n > MaxComment {
		return "", fmt.Errorf("the comment is %d characters; keep it to %d characters", n, MaxComment)
	}
	return text, nil
}

// Comment adds a comment at the end, as CommentText gives it: a heading with its time and author, then its text,
// escaped.
func (s Store) Comment(id, author, text string, now time.Time) error {
	if author == "" || strings.ContainsFunc(author, isControl) || strings.Contains(author, "·") {
		return fmt.Errorf("%q can't sign a comment's heading", author)
	}
	text, err := CommentText(text)
	if err != nil {
		return err
	}
	return s.update(id, func(card string) (string, error) {
		if !strings.HasSuffix(card, "\n") {
			card += "\n"
		}
		if _, rest, _ := split(card); !hasComments(rest) {
			card += "\n" + Comments + "\n"
		}
		heading := "### " + now.UTC().Format(stamp) + signedBy + author
		return card + "\n" + heading + "\n" + Escape(text) + "\n", nil
	})
}

func hasComments(rest string) bool {
	_, _, found := body(rest)
	return found
}

func isControl(r rune) bool {
	return r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == 0x2028 || r == 0x2029
}

// update rewrites a card under its lock, as change gives it: a card kb can't read or refuses isn't written.
func (s Store) update(id string, change func(string) (string, error)) error {
	return s.locked(id, func(folder *os.File) error {
		_, before, err := readCard(folder, id)
		if err != nil {
			return writeRefused(id, err)
		}
		text, err := change(before) // normalized by readCard, so a hand edit's CRLF is written back as LF

		if err != nil {
			return err
		}
		return replace(folder, text)
	})
}

func writeRefused(id string, err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		err = unreadable("no %s", cardFile)
	}
	return fmt.Errorf("%s is %s; mend it by hand first", id, problem(err))
}

// Attach copies a file in by its own name, or the next free one, created exclusively under the card's lock, and
// gives the name it took.
func (s Store) Attach(id string, source *os.File, name string) (string, error) {
	if !ValidAttachment(name) {
		return "", &BadName{Name: name}
	}
	var taken string
	err := s.locked(id, func(folder *os.File) error {
		if _, _, err := readCard(folder, id); err != nil {
			return writeRefused(id, err)
		}
		stem, ext := splitExt(name)
		for n := 1; n < 1000; n++ {
			candidate := name
			if n > 1 {
				candidate = stem + "-" + strconv.Itoa(n) + ext
			}
			if !ValidAttachment(candidate) {
				break
			}
			out, err := create(folder, candidate)
			if errors.Is(err, unix.EEXIST) {
				continue
			}
			if err == nil {
				err = write(folder, out, func(f *os.File) error { _, err := io.Copy(f, source); return err })
			}
			if err != nil {
				return err
			}
			taken = candidate
			return nil
		}
		return fmt.Errorf("no free name for %s", name)
	})
	return taken, err
}

// Open opens an attachment to read, as the board serves it: a name that passes the check, and a file that passes
// the rules on links and file types, checked on the file opened (docs/design.md §4.12). *Refused where it doesn't,
// fs.ErrNotExist where there's none of that name, ErrNoCard where there's no card.
func (s Store) Open(id, name string) (*os.File, error) {
	if !ValidAttachment(name) {
		return nil, &BadName{Name: name}
	}
	if !ValidID(id) {
		return nil, notAnID(id)
	}
	root, err := s.root()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoCard
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	folder, err := openDir(root, id)
	if err != nil {
		return nil, err
	}
	defer folder.Close()
	return openFile(folder, name, unix.O_RDONLY, 0)
}

// BadName is an attachment's name that fails the check.
type BadName struct{ Name string }

func (e *BadName) Error() string {
	return fmt.Sprintf("%q isn't an attachment's name: a plain name of letters, digits, '.', '_' and '-', "+
		"not starting with a dot, not card.md", e.Name)
}

func splitExt(name string) (string, string) {
	if i := strings.LastIndex(name, "."); i > 0 {
		return name[:i], name[i:]
	}
	return name, ""
}

// locked runs a write in the card's folder with its lock held, waiting for it no longer than Wait.
func (s Store) locked(id string, write func(*os.File) error) error {
	if !ValidID(id) {
		return notAnID(id)
	}
	root, err := s.root()
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s: %w", id, ErrNoCard)
	}
	if err != nil {
		return err
	}
	defer root.Close()
	folder, err := openDir(root, id)
	if err != nil {
		return fmt.Errorf("%s: %w", id, err)
	}
	defer folder.Close()
	wait := s.Wait
	if wait == 0 {
		wait = 2 * time.Second
	}
	deadline := time.Now().Add(wait)
	held, err := lock(folder, func() bool {
		time.Sleep(10 * time.Millisecond)
		return time.Now().Before(deadline)
	})
	if err != nil {
		return fmt.Errorf("%s: its lock: %w", id, err)
	}
	defer held.Close()
	return write(folder)
}
