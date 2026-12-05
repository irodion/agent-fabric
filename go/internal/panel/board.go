package panel

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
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

// spaces are every workspace, as kb's config gives them, each with its cards read again.
func (s Store) spaces() ([]Space, error) {
	every, err := workspace.Every(s.Env)
	if err != nil {
		return nil, fmt.Errorf("can't read kb's config: %w", err)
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
		if space.Entries, err = space.Store.List(); err != nil {
			space.Problem = err.Error()
		}
		spaces = append(spaces, space)
	}
	return spaces, nil
}

// space is the workspace a request names by its key, the default where it names none.
func space(spaces []Space, key string) (*Space, error) {
	for i := range spaces {
		if spaces[i].Key == key {
			return &spaces[i], nil
		}
	}
	return nil, notFound{"no such workspace"}
}

// Board reads the board for a request's query: `w` the workspace, `lane` the lane.
func (s Store) Board(query url.Values, now time.Time) (Board, error) {
	spaces, err := s.spaces()
	if err != nil {
		return Board{}, err
	}
	shown, err := space(spaces, query.Get("w"))
	if err != nil {
		return Board{}, err
	}
	board := Board{Now: now, Spaces: spaces, Space: shown, Lane: query.Get("lane")}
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

// boardPage serves the /tasks page.
func boardPage(store Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		board, err := store.Board(r.URL.Query(), time.Now())
		var missing notFound
		switch {
		case errors.As(err, &missing):
			http.Error(w, "kb panel: "+err.Error(), http.StatusNotFound)
			return
		case err != nil:
			http.Error(w, "kb panel: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		render(w, boardTemplate, board)
	}
}

// link is a page of the board: a workspace, a lane and a card, each left out where it's "".
func link(key, lane, card string) string {
	query := url.Values{}
	for name, value := range map[string]string{"w": key, "lane": lane, "card": card} {
		if value != "" {
			query.Set(name, value)
		}
	}
	if len(query) == 0 {
		return "/tasks"
	}
	return "/tasks?" + query.Encode()
}
