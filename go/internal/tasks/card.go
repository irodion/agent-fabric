// Package tasks is the workspace's task cards, `fabric.task/1` (docs/design.md §4.12): a folder per card under
// `tasks/`, its `card.md` and its attachments beside it. Every file under `tasks/` is the agent's, so the store
// reads and writes them only through the checks in safe.go, and it is the one writer the CLI and the panel share.
package tasks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	schema = "fabric.task/1"
	// Comments is the heading that ends the description: the first line that is exactly it.
	Comments = "## Comments"
	stamp    = "2006-01-02T15:04:05Z"
	// signedBy parts a comment's time from its author in its heading, `### <time> · <author>`.
	signedBy = " · "
)

// Comment is one of a card's comments, as its heading names it: a time and an author, else the heading's text as
// it is.
type Comment struct {
	At            time.Time
	Heading, Text string // Heading: the author, or the whole heading where it isn't kb's; "" before any heading
}

// SplitComments splits a card's comments at each `### ` heading: `<time> · <author>`, the time in RFC 3339 as Go's
// time package reads it, which takes the stamp Store.Comment writes and the offset a person editing by hand may
// write, is read as a time and an author; any other heading is kept as it is, and text before the first heading, as
// a comment of its own. It reads more than created's stamp takes, as it only shows what it reads.
func SplitComments(text string) []Comment {
	var found []Comment
	for line := range strings.SplitSeq(text, "\n") {
		if heading, ok := strings.CutPrefix(line, "### "); ok {
			comment := Comment{Heading: heading}
			if at, author, ok := strings.Cut(heading, signedBy); ok {
				if when, err := time.Parse(time.RFC3339, at); err == nil {
					comment = Comment{At: when, Heading: author}
				}
			}
			found = append(found, comment)
			continue
		}
		if len(found) == 0 {
			if strings.TrimSpace(line) == "" {
				continue
			}
			found = append(found, Comment{})
		}
		last := &found[len(found)-1]
		last.Text += line + "\n"
	}
	for i := range found {
		found[i].Text = strings.TrimSpace(found[i].Text)
	}
	return found
}

// Lanes are the statuses that name a lane, in the board's order; a card whose status names none is Unsorted.
var Lanes = []string{"backlog", "todo", "doing", "review", "done"}

// Unsorted is the lane of a card whose status names no lane, or that kb can't read or refuses.
const Unsorted = "unsorted"

var (
	idForm = regexp.MustCompile(`^t[0-9a-f]{6}$`)
	// A line that would start a heading: up to three spaces, then #; or underline the line above it as one.
	heading = regexp.MustCompile(`(?m)^( {0,3})(#|=+[ \t]*$|-+[ \t]*$)`)
	// A carriage return, which markdown takes for a line's end too.
	lineEnd = strings.NewReplacer("\r\n", "\n", "\r", "\n")
)

// Card is a card's front matter and body.
type Card struct {
	ID       string
	Title    string
	Project  string            // a project id, or "machine"
	Assignee *string           // nil: no one
	Agent    map[string]string // who added it, signed as a note is; nil on a card written by hand without one
	Created  time.Time
	Refs     []string
	Loop     *string // the loop it was made from
	Status   string
	// Description is the text before the Comments heading, and Comments everything after it.
	Description, Comments string
}

// Lane is the card's lane: its status where that names one, else Unsorted.
func (c Card) Lane() string {
	if slices.Contains(Lanes, c.Status) {
		return c.Status
	}
	return Unsorted
}

// ValidID says whether a name is a card's id, as its folder is named.
func ValidID(id string) bool { return idForm.MatchString(id) }

// Escape keeps text from starting a heading of its own, in a description or a comment: a line that would is written
// with a backslash before its # or its underline, which markdown shows as the character itself.
func Escape(text string) string { return heading.ReplaceAllString(lineEnd.Replace(text), `$1\$2`) }

func jsonLine(key string, value any) string {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false) // a title is text, not HTML
	_ = encoder.Encode(value)
	// json.dumps's separators, as a note's front matter has them
	return key + ": " + spaced(strings.TrimSuffix(b.String(), "\n")) + "\n"
}

// spaced puts ", " and ": " between items, outside strings, as Python's json.dumps does.
func spaced(compact string) string {
	var b strings.Builder
	quoted, escaped := false, false
	for _, r := range compact {
		b.WriteRune(r)
		switch {
		case escaped:
			escaped = false
		case quoted && r == '\\':
			escaped = true
		case r == '"':
			quoted = !quoted
		case !quoted && (r == ',' || r == ':'):
			b.WriteByte(' ')
		}
	}
	return b.String()
}

// Render writes a new card, its description escaped and its comments heading in place.
func Render(c Card) string {
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString(jsonLine("schema", schema))
	b.WriteString(jsonLine("id", c.ID))
	b.WriteString(jsonLine("title", c.Title))
	b.WriteString(jsonLine("project", c.Project))
	b.WriteString(jsonLine("assignee", c.Assignee))
	if c.Agent != nil {
		b.WriteString(agentLine(c.Agent))
	}
	b.WriteString(jsonLine("created", c.Created.UTC().Format(stamp)))
	refs := c.Refs
	if refs == nil {
		refs = []string{}
	}
	b.WriteString(jsonLine("refs", refs))
	b.WriteString(jsonLine("loop", c.Loop))
	b.WriteString(jsonLine("status", c.Status))
	b.WriteString("---\n")
	if description := strings.TrimSpace(c.Description); description != "" {
		b.WriteString(Escape(description) + "\n\n")
	}
	b.WriteString(Comments + "\n")
	return b.String()
}

// agentLine writes the signature with name first, then the rest in kb sign's order, as a note's is.
func agentLine(agent map[string]string) string {
	keys := make([]string, 0, len(agent))
	for key := range agent {
		if key != "name" {
			keys = append(keys, key)
		}
	}
	order := []string{"from", "session", "entrypoint", "claimed"}
	slices.SortFunc(keys, func(a, b string) int {
		ia, ib := slices.Index(order, a), slices.Index(order, b)
		if ia < 0 {
			ia = len(order)
		}
		if ib < 0 {
			ib = len(order)
		}
		if ia != ib {
			return ia - ib
		}
		return strings.Compare(a, b)
	})
	parts := []string{jsonValue("name") + ": " + jsonValue(agent["name"])}
	for _, key := range keys {
		parts = append(parts, jsonValue(key)+": "+jsonValue(agent[key]))
	}
	return "agent: {" + strings.Join(parts, ", ") + "}\n"
}

func jsonValue(value any) string {
	line := jsonLine("x", value)
	return strings.TrimSuffix(strings.TrimPrefix(line, "x: "), "\n")
}

var errUnreadable = errors.New("unreadable")

func unreadable(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{errUnreadable}, args...)...)
}

// Parse reads a card, checked field by field, since any agent can write it; id is its folder's name.
func Parse(id, text string) (Card, error) {
	head, rest, ok := split(normalize(text))
	if !ok {
		return Card{}, unreadable("no front matter")
	}
	values := map[string]json.RawMessage{}
	for line := range strings.SplitSeq(strings.TrimSuffix(head, "\n"), "\n") {
		key, raw, _ := strings.Cut(line, ": ")
		if _, twice := values[key]; twice || !json.Valid([]byte(raw)) {
			return Card{}, unreadable("line %q", key)
		}
		values[key] = json.RawMessage(raw)
	}
	required := []string{"schema", "id", "title", "project", "assignee", "created", "refs", "loop", "status"}
	for _, key := range required {
		if _, ok := values[key]; !ok {
			return Card{}, unreadable("no %s", key)
		}
	}
	for key := range values {
		if key != "agent" && !slices.Contains(required, key) {
			return Card{}, unreadable("a field kb doesn't know, %q", key)
		}
	}
	var card Card
	var given, created string
	var assignee, loop *string
	fields := []struct {
		key    string
		target any
	}{
		{"schema", &given}, {"id", &card.ID}, {"title", &card.Title}, {"project", &card.Project},
		{"assignee", &assignee}, {"created", &created}, {"refs", &card.Refs}, {"loop", &loop}, {"status", &card.Status},
	}
	for _, field := range fields {
		if err := strictly(values[field.key], field.target); err != nil {
			return Card{}, unreadable("%s: %v", field.key, err)
		}
	}
	card.Assignee, card.Loop = assignee, loop
	if given != schema {
		return Card{}, unreadable("not %s", schema)
	}
	if card.ID != id || !ValidID(id) {
		return Card{}, unreadable("its id isn't its folder's name")
	}
	if strings.TrimSpace(card.Title) == "" || card.Project == "" {
		return Card{}, unreadable("no title or no project")
	}
	if card.Refs == nil {
		return Card{}, unreadable("refs: not a list")
	}
	when, err := time.Parse(stamp, created)
	if err != nil {
		return Card{}, unreadable("created: %q", created)
	}
	card.Created = when
	if raw, ok := values["agent"]; ok {
		if err := strictly(raw, &card.Agent); err != nil || card.Agent["name"] == "" {
			return Card{}, unreadable("agent: not a signature")
		}
	}
	card.Description, card.Comments, _ = body(rest)
	return card, nil
}

// normalize gives a card's file as kb reads and writes it: a hand edit's CRLF as LF, and a final newline after
// front matter that ends the file.
func normalize(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if strings.HasSuffix(text, "\n---") {
		text += "\n"
	}
	return text
}

// split cuts a normalized card into its front matter's lines and its body.
func split(text string) (head, rest string, ok bool) {
	after, found := strings.CutPrefix(text, "---\n")
	if !found {
		return "", "", false
	}
	return strings.Cut(after, "---\n")
}

// strictly decodes one JSON value into a field's own type: a string, a list of strings, a map of strings, or null
// where the target is a pointer.
func strictly(raw json.RawMessage, target any) error {
	if string(raw) == "null" {
		switch target.(type) {
		case **string:
			return nil
		}
		return errors.New("null")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}

// body splits a card's body at the first line that is exactly the Comments heading, and says whether it has one.
func body(text string) (description, comments string, found bool) {
	if strings.HasPrefix(text, Comments+"\n") || text == Comments {
		return "", strings.TrimPrefix(strings.TrimPrefix(text, Comments), "\n"), true
	}
	if before, after, found := strings.Cut(text, "\n"+Comments+"\n"); found {
		return strings.TrimRight(before, "\n"), after, true
	}
	if before, found := strings.CutSuffix(text, "\n"+Comments); found {
		return strings.TrimRight(before, "\n"), "", true
	}
	return strings.TrimRight(text, "\n"), "", false
}
