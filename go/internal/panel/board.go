package panel

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/irodion/agent-fabric/go/internal/paths"
	"github.com/irodion/agent-fabric/go/internal/tasks"
	"github.com/irodion/agent-fabric/go/internal/workspace"
)

// Board is what the /tasks page shows (docs/design.md §4.12): every workspace, one of them at a time, a lane of its
// cards, and the card asked for.
type Board struct {
	Now    time.Time
	Spaces []Space
	Space  *Space // the one shown
	Lane   string
	Lanes  []Lane
	Cards  []tasks.Entry // the lane's
	Card   *Shown        // the card asked for, nil for none
	Said   string        // what a write from the page said, where it went back to the page
}

// notices are what a write can say on the page it goes back to, by a word in its query: the page shows only these,
// so a link can't put words of its own there.
var notices = map[string]string{
	"changed": "This card changed after you opened it, so it wasn't moved. Here it is as it is now.",
	"empty":   "The comment was empty, so nothing was added.",
}

// Shown is a card on its page: as read, with its comments one by one.
type Shown struct {
	tasks.Entry
	Comments []Comment
}

// Comment is one of a card's, as its heading names it: a time and an author, else the heading's text as it is.
type Comment struct {
	At            time.Time
	Heading, Text string // Heading: the author, or the whole heading where it isn't kb's; "" before any heading
}

// comments splits a card's comments at each heading kb writes, `### <time> · <author>`; a heading written another
// way is kept as it is, and text before the first, as a comment of its own.
func comments(text string) []Comment {
	var found []Comment
	for line := range strings.SplitSeq(text, "\n") {
		if heading, ok := strings.CutPrefix(line, "### "); ok {
			comment := Comment{Heading: heading}
			if at, author, ok := strings.Cut(heading, " · "); ok {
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

// Space is a workspace on the board, with its cards.
type Space struct {
	Key     string // as state.db names it: its root, "" for the default
	Name    string // as the page shows it
	Store   tasks.Store
	Entries []tasks.Entry
	Problem string // why its cards can't be listed
}

// Lane is a lane on the board, with how many of the workspace's cards are in it.
type Lane struct {
	Name, Label string
	Count       int
}

var laneLabels = map[string]string{
	"backlog": "Backlog", "todo": "To do", "doing": "Doing", "review": "Review", "done": "Done",
	tasks.Unsorted: "Unsorted",
}

// boardLanes are the lanes the board shows, in its order: each status's, then Unsorted.
var boardLanes = append(slices.Clone(tasks.Lanes), tasks.Unsorted)

// firstLane is the lane the board opens on: the work under way.
const firstLane = "doing"

// notFound is a workspace, lane or card the board doesn't have: the request's fault.
type notFound struct{ what string }

func (e notFound) Error() string { return e.what }

// spaces are every workspace, as kb's config gives them, read again on each request, without their cards.
func (s Store) spaces() ([]Space, error) {
	every, err := workspace.Every(s.Env)
	if err != nil {
		return nil, fmt.Errorf("the board can't list the workspaces: %w; kb doctor says why", err)
	}
	spaces := make([]Space, 0, len(every))
	for _, each := range every {
		dir, err := each.Tasks(s.Env)
		if err != nil {
			return nil, err
		}
		space := Space{Key: each.Root, Name: "Default", Store: tasks.Store{Dir: dir}}
		if each.Root != "" {
			space.Name, _ = paths.Tilde(each.Root, s.Env)
		}
		spaces = append(spaces, space)
	}
	return spaces, nil
}

// space is the workspace a request names by its key, the default where it names none: matched against kb's config,
// never taken for a path.
func space(spaces []Space, key string) (*Space, error) {
	for i := range spaces {
		if spaces[i].Key == key {
			return &spaces[i], nil
		}
	}
	return nil, notFound{"no such workspace"}
}

// Board reads the board for a request's query: `w` the workspace, `lane` the lane, `card` the card, `said` what a
// write said.
func (s Store) Board(query url.Values, now time.Time) (Board, error) {
	spaces, err := s.spaces()
	if err != nil {
		return Board{}, err
	}
	for i := range spaces {
		if spaces[i].Entries, err = spaces[i].Store.List(); err != nil {
			spaces[i].Problem = err.Error()
		}
	}
	shown, err := space(spaces, query.Get("w"))
	if err != nil {
		return Board{}, err
	}
	board := Board{Now: now, Spaces: spaces, Space: shown, Lane: query.Get("lane"), Said: notices[query.Get("said")]}
	if id := query.Get("card"); id != "" {
		if !tasks.ValidID(id) {
			return Board{}, notFound{"no such card in this workspace"}
		}
		entry, err := shown.Store.Get(id)
		if errors.Is(err, tasks.ErrNoCard) {
			return Board{}, notFound{"no such card in this workspace"}
		}
		if err != nil {
			return Board{}, err
		}
		board.Card = &Shown{Entry: entry}
		if entry.Card != nil {
			board.Card.Comments = comments(entry.Card.Comments)
		}
		if board.Lane == "" {
			board.Lane = entry.Lane()
		}
	}
	if board.Lane == "" {
		board.Lane = firstLane
	}
	if !slices.Contains(boardLanes, board.Lane) {
		return Board{}, notFound{"no such lane"}
	}
	for _, name := range boardLanes {
		lane := Lane{Name: name, Label: laneLabels[name]}
		for _, entry := range shown.Entries {
			if entry.Lane() == name {
				lane.Count++
				if name == board.Lane {
					board.Cards = append(board.Cards, entry)
				}
			}
		}
		board.Lanes = append(board.Lanes, lane)
	}
	return board, nil
}

// maxForm is the most a form from the board may send: a comment of 500 characters, each up to 4 bytes, escaped.
const maxForm = 64 << 10

// boardRoutes serves the board: its page, and a move or comment from it, through the writer `kb task` uses.
func boardRoutes(mux *http.ServeMux, store Store) {
	mux.HandleFunc("GET /tasks", func(w http.ResponseWriter, r *http.Request) {
		board, err := store.Board(r.URL.Query(), time.Now())
		if err != nil {
			unserved(w, err, http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		render(w, boardTemplate, board)
	})
	mux.HandleFunc("POST /tasks/{id}/move", func(w http.ResponseWriter, r *http.Request) {
		key, cards, ok := form(w, r, store, "a move")
		if !ok {
			return
		}
		id, status := r.PathValue("id"), r.PostFormValue("status")
		if !slices.Contains(tasks.Lanes, status) {
			http.Error(w, "kb panel: no such lane", http.StatusBadRequest)
			return
		}
		err := cards.MoveFrom(id, status, r.PostFormValue("version"))
		if errors.Is(err, tasks.ErrChanged) {
			http.Redirect(w, r, pageURL(key, "", id, "changed"), http.StatusSeeOther)
			return
		}
		if err != nil { // a card kb can't read or refuses, a held lock: the card's state, not the request
			unserved(w, err, http.StatusConflict)
			return
		}
		http.Redirect(w, r, pageURL(key, status, id, ""), http.StatusSeeOther)
	})
	mux.HandleFunc("GET /tasks/{id}/files/{name}", attachment(store))
	mux.HandleFunc("POST /tasks/{id}/comment", func(w http.ResponseWriter, r *http.Request) {
		key, cards, ok := form(w, r, store, "a comment")
		if !ok {
			return
		}
		id := r.PathValue("id")
		text, err := tasks.CommentText(r.PostFormValue("text"))
		if errors.Is(err, tasks.ErrEmpty) { // only space, which the page's own `required` lets through
			if _, err := cards.Get(id); err != nil { // back to the card only where there is one
				unserved(w, err, http.StatusConflict)
				return
			}
			http.Redirect(w, r, pageURL(key, "", id, "empty"), http.StatusSeeOther)
			return
		}
		if err != nil { // too long or not UTF-8: past the page's own checks, so no page of its own
			http.Error(w, "kb panel: "+err.Error(), http.StatusBadRequest)
			return
		}
		// The page has no login: whoever typed it, it's the panel's, a name kb refuses an agent (§4.12).
		if err := cards.Comment(id, "panel", text, time.Now()); err != nil {
			unserved(w, err, http.StatusConflict)
			return
		}
		http.Redirect(w, r, pageURL(key, "", id, ""), http.StatusSeeOther)
	})
}

// form reads a write's form from the board's own page, and the cards of the workspace it names, or answers it.
func form(w http.ResponseWriter, r *http.Request, store Store, what string) (string, tasks.Store, bool) {
	if !ownPage(r) {
		http.Error(w, "kb panel: "+what+" comes from the panel's own page", http.StatusForbidden)
		return "", tasks.Store{}, false
	}
	if !tasks.ValidID(r.PathValue("id")) {
		http.Error(w, "kb panel: no such card in this workspace", http.StatusNotFound)
		return "", tasks.Store{}, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "kb panel: "+err.Error(), http.StatusBadRequest)
		return "", tasks.Store{}, false
	}
	key := r.PostFormValue("w")
	spaces, err := store.spaces()
	var shown *Space
	if err == nil {
		shown, err = space(spaces, key)
	}
	if err != nil {
		unserved(w, err, http.StatusInternalServerError)
		return "", tasks.Store{}, false
	}
	return key, shown.Store, true
}

// unserved answers a request the board couldn't serve: 404 for what it doesn't have, else `status`.
func unserved(w http.ResponseWriter, err error, status int) {
	var missing notFound
	if errors.As(err, &missing) || errors.Is(err, tasks.ErrNoCard) {
		status = http.StatusNotFound
	}
	http.Error(w, "kb panel: "+err.Error(), status)
}

// link is a page of the board: a workspace, a lane and a card, each left out where it's "".
func link(key, lane, card string) string { return pageURL(key, lane, card, "") }

// pageURL is a page of the board, with what a write said there.
func pageURL(key, lane, card, said string) string {
	query := url.Values{}
	for name, value := range map[string]string{"w": key, "lane": lane, "card": card, "said": said} {
		if value != "" {
			query.Set(name, value)
		}
	}
	if len(query) == 0 {
		return "/tasks"
	}
	return "/tasks?" + query.Encode()
}

// fileLink is where the board serves a card's attachment.
func fileLink(key, card, name string) string {
	path := "/tasks/" + url.PathEscape(card) + "/files/" + url.PathEscape(name)
	if key == "" {
		return path
	}
	return path + "?" + url.Values{"w": {key}}.Encode()
}

// inline says whether the board shows an attachment as an image: by its name, as the file it serves is checked again.
func inline(name string) bool {
	_, ok := imageTypes[strings.ToLower(path.Ext(name))]
	return ok
}
