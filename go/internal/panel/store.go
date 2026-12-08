package panel

import (
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver

	"github.com/irodion/agent-fabric/go/internal/paths"
	"github.com/irodion/agent-fabric/go/internal/pyjson"
	"github.com/irodion/agent-fabric/go/internal/tasks"
)

// Session is one of the tracker's, as the panel lists it.
type Session struct {
	ID, Agent, Project string
	Live               bool
	Started, Last      time.Time
	Turns              int
}

// Loop is an open loop (docs/design.md §4.8), with where it was first seen and its latest evidence.
type Loop struct {
	ID        int
	Workspace string // as state.db names it: its root, "" for the default
	Rule      string
	Detail    string // its latest flag's: a file and line with the line's text, or the command
	Agent     string // who raised its first flag
	Opened    time.Time
	Cards     []Marked // its workspace's cards made from it (docs/design.md §4.12)
}

// Marked is a card made from a loop, as the loop shows it.
type Marked struct {
	ID, Lane, Link string
}

// Flag is what a rule that opens no loop found in a session.
type Flag struct {
	Rule, Detail string
	Ordinal      int // its evidence, in the session
	At           time.Time
}

// Draft is a session's draft digest at its last turn end, with its summary (docs/design.md §4.8).
type Draft struct {
	At          time.Time
	Goal, Tests string
	Sections    []Section
}

// Section is one of a digest's, shown as plain text.
type Section struct {
	Title string
	Body  []string
}

// Text is the section's body as one text.
func (s Section) Text() string { return strings.Trim(strings.Join(s.Body, "\n"), "\n") }

// Event is one of the feed's: a session's turn end, or a flag.
type Event struct {
	At                      time.Time
	TurnEnd                 bool
	Session, Agent, Project string
	Rule, Detail            string // a flag's
	Loop                    int    // the loop a flag is evidence of, 0 for a rule that opens none
	Goal, Tests             string // a session's latest turn end's, from its draft
}

// View is what one page shows.
type View struct {
	Now            time.Time
	Version        string         // of `state.db` when it was read, for the page's event stream
	Counts         map[string]int // each listed session's flags whose loop is open or that open none
	Feed           []Event        // every project's, newest first
	Live, Finished []Session
	Selected       *Session
	Own, Carried   []Loop // the selected session's open loops, and its project's from other sessions
	Flags          []Flag // the selected session's flags that open no loop
	Draft          *Draft // the selected session's, nil without one
}

// Store reads the panel's view from fabricd's `state.db`, whose tables the Python fabricd writes, and the board's
// from each workspace's `tasks/`, as kb's config names them in Env.
type Store struct {
	Path string
	Env  paths.Env
	// What the /waiting page asks (docs/design.md §4.8): GitHub's CLI and ship-flow, "" where one isn't installed,
	// and the clock, which tests fix (nil: time.Now).
	GH, ShipFlow string
	Now          func() time.Time
}

// View reads the page's view, with `selected` the session it shows, else the latest live one. With no `state.db`
// yet, as before fabricd's first run, or without a table an older fabricd hasn't made, that part is empty.
func (s Store) View(selected string, now time.Time) (View, error) {
	view := View{Now: now, Counts: map[string]int{}}
	if _, err := os.Stat(s.Path); errors.Is(err, fs.ErrNotExist) {
		return view, nil
	}
	db, err := sql.Open("sqlite", paths.SQLiteFile(s.Path)+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return view, err
	}
	defer db.Close()
	has, err := tables(db)
	if err != nil || !has["sessions"] || !has["changes"] {
		return view, err
	}
	if err := sessions(db, &view, now); err != nil {
		return view, err
	}
	if view.Feed, err = feed(db, has); err != nil {
		return view, err
	}
	if has["flags"] && has["loops"] {
		if err := counts(db, view.Counts); err != nil {
			return view, err
		}
	}
	if view.Selected, err = pick(db, view, selected); err != nil || view.Selected == nil {
		return view, err
	}
	if has["drafts"] {
		if view.Draft, err = draft(db, view.Selected.ID); err != nil {
			return view, err
		}
	}
	if !has["loops"] || !has["flags"] {
		return view, nil
	}
	workspace := ""
	if has["digests"] {
		if err := db.QueryRow(`SELECT COALESCE((SELECT workspace FROM digests WHERE session_id = ?),
			(SELECT workspace FROM flags WHERE session_id = ? LIMIT 1), '')`,
			view.Selected.ID, view.Selected.ID).Scan(&workspace); err != nil {
			return view, err
		}
	}
	if view.Own, err = loops(db, `EXISTS (`+itsFlag+`)`, view.Selected.ID); err != nil {
		return view, err
	}
	view.Carried, err = loops(db, `l.workspace = ? AND l.project = ? AND NOT EXISTS (`+itsFlag+`)`,
		workspace, view.Selected.Project, view.Selected.ID)
	if err != nil {
		return view, err
	}
	s.mark(view.Own, view.Carried)
	view.Flags, err = flags(db, view.Selected.ID)
	return view, err
}

// mark gives each loop the cards made from it: its own workspace's cards whose `loop` names it, as a card and the
// loop it was made from share a workspace (docs/design.md §4.12). Loops have the board's reads alone to show them, so
// a config or a tasks folder the board can't read leaves them unmarked, as the board says why.
func (s Store) mark(lists ...[]Loop) {
	if !slices.ContainsFunc(lists, func(loops []Loop) bool { return len(loops) > 0 }) {
		return // no loops: not even the config to read, on each reload
	}
	spaces, err := s.spaces()
	if err != nil {
		return
	}
	listed := map[string][]tasks.Entry{}
	for _, loops := range lists {
		for i := range loops {
			loop := &loops[i]
			cards, ok := listed[loop.Workspace]
			if !ok {
				if found, err := space(spaces, loop.Workspace); err == nil {
					cards, _ = found.Store.List()
				}
				listed[loop.Workspace] = cards
			}
			for _, entry := range cards {
				if entry.Card != nil && entry.Card.Loop != nil && *entry.Card.Loop == strconv.Itoa(loop.ID) {
					loop.Cards = append(loop.Cards, Marked{ID: entry.ID, Lane: laneLabels[entry.Lane()],
						Link: link(loop.Workspace, "", entry.ID)})
				}
			}
		}
	}
}

// counts are each session's flags still worth a look: those whose loop is open, and those of rules that open none.
func counts(db *sql.DB, into map[string]int) error {
	rows, err := db.Query(`SELECT f.session_id, COUNT(*) FROM flags f LEFT JOIN loops l ON l.workspace = f.workspace
		AND l.project = f.project AND l.rule = f.rule AND l.subject = f.subject
		WHERE l.id IS NULL OR l.status = 'open' GROUP BY f.session_id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var session string
		var count int
		if err := rows.Scan(&session, &count); err != nil {
			return err
		}
		into[session] = count
	}
	return rows.Err()
}

// feedSize is how many events the feed shows.
const feedSize = 40

// feed is every project's latest turn ends and flags, newest first; a turn end before the flags read with it.
func feed(db *sql.DB, has map[string]bool) ([]Event, error) {
	// Each part's newest first, then merged: the work stays the feed's size however long the history is.
	summary, drafts := `'', ''`, ""
	if has["drafts"] { // the turn end whose draft the session keeps has its summary: the latest one written
		summary = `d.goal, d.tests`
		drafts = ` LEFT JOIN drafts d ON d.session_id = c.session_id AND d.at = c.at`
	}
	query := `SELECT c.at, 0, c.id, c.session_id, c.agent, c.project, '', '', 0, ` + summary + `
		FROM (SELECT c.id, c.at, c.session_id, s.agent, s.project FROM changes c JOIN sessions s ON s.id = c.session_id
			WHERE c.kind = 'turn_end' AND s.headless = 0 ORDER BY c.at DESC, c.id DESC LIMIT ?1) c` + drafts
	if has["flags"] && has["loops"] {
		query += ` UNION ALL SELECT f.at, 1, f.id, f.session_id, f.agent, f.project, f.rule, f.detail,
			COALESCE((SELECT l.id FROM loops l WHERE l.workspace = f.workspace AND l.project = f.project
				AND l.rule = f.rule AND l.subject = f.subject), 0), '', ''
			FROM (SELECT f.* FROM flags f JOIN sessions s ON s.id = f.session_id WHERE s.headless = 0
				ORDER BY f.at DESC, f.id DESC LIMIT ?1) f`
	}
	rows, err := db.Query(query+` ORDER BY 1 DESC, 2, 3 DESC LIMIT ?1`, feedSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []Event
	for rows.Next() {
		var event Event
		var at string
		var kind, id int
		var goal, tests sql.NullString
		if err := rows.Scan(&at, &kind, &id, &event.Session, &event.Agent, &event.Project, &event.Rule,
			&event.Detail, &event.Loop, &goal, &tests); err != nil {
			return nil, err
		}
		event.At, event.TurnEnd, event.Goal, event.Tests = stamp(at), kind == 0, goal.String, tests.String
		found = append(found, event)
	}
	return found, rows.Err()
}

// flags are the session's flags of the rules that open no loop: those whose key has no loop, as each flag of a rule
// that opens one has its loop.
func flags(db *sql.DB, session string) ([]Flag, error) {
	rows, err := db.Query(`SELECT f.rule, f.detail, f.ordinal, f.at FROM flags f WHERE f.session_id = ?
		AND NOT EXISTS (SELECT 1 FROM loops l WHERE l.workspace = f.workspace AND l.project = f.project
			AND l.rule = f.rule AND l.subject = f.subject)
		ORDER BY f.at, f.id`, session)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []Flag
	for rows.Next() {
		var flag Flag
		var at string
		if err := rows.Scan(&flag.Rule, &flag.Detail, &flag.Ordinal, &at); err != nil {
			return nil, err
		}
		flag.At = stamp(at)
		found = append(found, flag)
	}
	return found, rows.Err()
}

func tables(db *sql.DB) (map[string]bool, error) {
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		found[name] = true
	}
	return found, rows.Err()
}

const sessionRows = `SELECT s.id, s.agent, s.project, s.state, MIN(c.at), MAX(c.at), SUM(c.kind = 'turn_end')
	FROM sessions s JOIN changes c ON c.session_id = s.id`

// listed is how long the list keeps a finished session after its last change.
const listed = 24 * time.Hour

// sessions lists the live sessions and those finished in the last day, newest first. Headless runs are left out:
// their digests stay local (§4.3), and scripts make them in bulk. Only the sessions with a change in the last day,
// found through `changes`' index by kind and time, and the live ones are added up, rather than all of history.
func sessions(db *sql.DB, view *View, now time.Time) error {
	found, err := scanSessions(db.Query(sessionRows+` WHERE s.headless = 0 AND (s.state = 'active' OR s.id IN
		(SELECT session_id FROM changes WHERE kind IN ('started', 'turn_end', 'finalized', 'reopened') AND at >= ?))
		GROUP BY s.id ORDER BY MAX(c.at) DESC`, pyjson.Isoformat(now.Add(-listed))))
	for _, session := range found {
		if session.Live {
			view.Live = append(view.Live, session)
		} else if now.Sub(session.Last) < listed {
			view.Finished = append(view.Finished, session)
		}
	}
	return err
}

func scanSessions(rows *sql.Rows, err error) ([]Session, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []Session
	for rows.Next() {
		var session Session
		var state, started, last string
		if err := rows.Scan(&session.ID, &session.Agent, &session.Project, &state, &started, &last,
			&session.Turns); err != nil {
			return nil, err
		}
		session.Live = state == "active"
		session.Started, session.Last = stamp(started), stamp(last)
		found = append(found, session)
	}
	return found, rows.Err()
}

// pick is the session the page shows: the one asked for, listed or older, else the latest live one.
func pick(db *sql.DB, view View, selected string) (*Session, error) {
	if selected != "" {
		found, err := scanSessions(db.Query(sessionRows+` WHERE s.id = ? GROUP BY s.id`, selected))
		if err != nil || len(found) > 0 {
			return first(found), err
		}
	}
	return first(view.Live), nil
}

func first(sessions []Session) *Session {
	if len(sessions) == 0 {
		return nil
	}
	return &sessions[0]
}

// draft is the session's draft digest at its last turn end, which the Python digester renders and redacts.
func draft(db *sql.DB, session string) (*Draft, error) {
	var found Draft
	var at, text string
	err := db.QueryRow(`SELECT at, goal, tests, text FROM drafts WHERE session_id = ?`, session).
		Scan(&at, &found.Goal, &found.Tests, &text)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	found.At, found.Sections = stamp(at), sections(text)
	return &found, err
}

// sections cuts a digest's Markdown at its `## ` headings, for the page to show each as plain text: its front
// matter first, titled as such.
func sections(text string) []Section {
	found := []Section{{Title: "Front matter"}}
	for line := range strings.SplitSeq(strings.TrimSuffix(text, "\n"), "\n") {
		if title, ok := strings.CutPrefix(line, "## "); ok {
			found = append(found, Section{Title: title})
			continue
		}
		last := &found[len(found)-1]
		last.Body = append(last.Body, line)
	}
	return found
}

// itsFlag holds where the session given last raised a flag of the loop `l`: a loop's evidence is its key's flags.
const itsFlag = `SELECT 1 FROM flags f WHERE f.session_id = ? AND f.workspace = l.workspace AND f.project = l.project
	AND f.rule = l.rule AND f.subject = l.subject`

const evidence = `FROM flags f WHERE f.workspace = l.workspace AND f.project = l.project AND f.rule = l.rule
	AND f.subject = l.subject`

func loops(db *sql.DB, where string, args ...any) ([]Loop, error) {
	rows, err := db.Query(`SELECT l.id, l.workspace, l.rule,
		COALESCE((SELECT f.detail `+evidence+` ORDER BY f.at DESC, f.id DESC LIMIT 1), ''),
		COALESCE((SELECT f.agent `+evidence+` ORDER BY f.at, f.id LIMIT 1), ''),
		COALESCE((SELECT f.at `+evidence+` ORDER BY f.at, f.id LIMIT 1), l.changed_at)
		FROM loops l WHERE l.status = 'open' AND `+where+` ORDER BY l.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []Loop
	for rows.Next() {
		var loop Loop
		var opened string
		if err := rows.Scan(&loop.ID, &loop.Workspace, &loop.Rule, &loop.Detail, &loop.Agent, &opened); err != nil {
			return nil, err
		}
		loop.Opened = stamp(opened)
		found = append(found, loop)
	}
	return found, rows.Err()
}

// ErrNoLoop is a dismiss of a loop state.db doesn't have.
var ErrNoLoop = errors.New("no such loop")

// Dismiss marks a loop dismissed by a person, whatever its state, as `kb loop close` does (docs/design.md §4.8).
func (s Store) Dismiss(id int, now time.Time) error {
	if _, err := os.Stat(s.Path); errors.Is(err, fs.ErrNotExist) {
		return ErrNoLoop
	}
	db, err := sql.Open("sqlite", paths.SQLiteFile(s.Path)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer db.Close()
	done, err := db.Exec(`UPDATE loops SET status = 'dismissed', changed_at = ? WHERE id = ?`,
		pyjson.Isoformat(now), id)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return ErrNoLoop
		}
		return err
	}
	if changed, _ := done.RowsAffected(); changed != 1 { // modernc's never fails: it returns the count Exec kept
		return ErrNoLoop
	}
	return nil
}

// stamp reads a time as Python's isoformat writes it.
func stamp(text string) time.Time {
	at, _ := time.Parse(time.RFC3339Nano, text)
	return at
}
