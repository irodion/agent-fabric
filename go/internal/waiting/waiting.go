// Package waiting is what waits on the user, in one list (docs/design.md §4.8): ingest branches to review,
// quarantined digests, green pull requests nobody reviewed, paused flows and old status notes, each with its age and
// the one command or link that clears it. It only reads: the panel's /waiting page and kb catchup show it.
package waiting

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/irodion/agent-fabric/go/internal/notes"
	"github.com/irodion/agent-fabric/go/internal/paths"
	"github.com/irodion/agent-fabric/go/internal/workspace"
)

// The parts of the list, in its order.
const (
	IngestBranches    = "Ingest branches to review"
	Quarantined       = "Quarantined digests"
	OldStatusNotes    = "Status notes open over 14 days"
	PausedFlows       = "Paused flows"
	GreenPullRequests = "Green pull requests you haven't reviewed"
)

// Sources are where the list is read from: the workspaces it covers, and the clock, which tests fix.
type Sources struct {
	Env        paths.Env
	Workspaces []workspace.Workspace // each root resolved, as Every and `kb paths` give it
	Unlisted   error                 // why the workspaces couldn't be listed: the parts read by workspace then say so
	Now        func() time.Time      // nil: time.Now
	ShipFlow   string                // the program, "" where it isn't installed
	GH         string                // GitHub's CLI, likewise
	Wait       time.Duration         // how long a program may take; 0: 20 s

	roots []string // kb's `[[workspace]]` roots, read once a list
}

// Part is one kind of waiting item, oldest first, or why it couldn't be read.
type Part struct {
	Title   string
	Items   []Item
	Problem string
}

// Item is one thing waiting: in which workspace, what it is, the text it carries (someone else's: untrusted), since
// when, and the command or link that clears it.
type Item struct {
	Workspace string
	What      string
	Detail    string
	Since     time.Time
	Clear     string
}

// List reads every part, all at once, as each waits on its own programs; a part that can't be read says why, and the
// others still come. The clock is read once, for the whole list: give the same clock to Age.
func List(call context.Context, sources Sources) []Part {
	sources.roots, _ = workspace.Roots(sources.Env)
	now := sources.Clock()
	sources.Now = func() time.Time { return now }
	reads := []struct {
		title string
		read  func() Part
	}{
		{IngestBranches, func() Part { return sources.ingestBranches(call) }},
		{Quarantined, sources.quarantined},
		{GreenPullRequests, func() Part { return sources.greenPullRequests(call) }},
		{PausedFlows, func() Part { return sources.pausedFlows(call) }},
		{OldStatusNotes, sources.oldStatusNotes},
	}
	parts := make([]Part, len(reads))
	var group sync.WaitGroup
	for i, each := range reads {
		group.Go(func() {
			defer func() { // a part that fails so says, where a server's own recovery doesn't reach
				if failed := recover(); failed != nil {
					fmt.Fprintf(os.Stderr, "kb-go: reading %s: %v\n%s", each.title, failed, debug.Stack())
					parts[i] = Part{Title: each.title, Problem: fmt.Sprintf("failed reading it: %v", failed)}
				}
			}()
			parts[i] = each.read()
			slices.SortStableFunc(parts[i].Items, func(a, b Item) int { return a.Since.Compare(b.Since) })
		})
	}
	group.Wait()
	return parts
}

// name is how the list names a workspace: "default", or its root as the list shows a path.
func (s Sources) name(space workspace.Workspace) string {
	if space.Root == "" {
		return "default"
	}
	return s.shown(space.Root)
}

// unlisted is a part that reads by workspace when the workspaces couldn't be listed: that, not "none waiting".
func (s Sources) unlisted(title string) (Part, bool) {
	if s.Unlisted == nil {
		return Part{}, false
	}
	return Part{Title: title, Problem: "the workspaces can't be listed"}, true
}

// ingestBranches are each wiki's `ingest/` branches not merged into main (§4.7), waiting since their first commit
// not on main: a branch's tip moves with each run that adds to it.
func (s Sources) ingestBranches(call context.Context) Part {
	return s.each(IngestBranches, func(space workspace.Workspace) ([]Item, error) {
		dir, err := space.Wiki(s.Env)
		if err != nil {
			return nil, err
		}
		if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
			return nil, nil // no wiki yet: nothing ingested to review
		}
		branches, err := s.git(call, dir, "for-each-ref", "--no-merged=main", "--format=%(refname:short)",
			"refs/heads/ingest/")
		if err != nil {
			return nil, err
		}
		shown := s.shown(dir)
		var items []Item
		for branch := range strings.Lines(branches) {
			branch = strings.TrimSuffix(branch, "\n")
			first, err := s.git(call, dir, "log", "--reverse", "--format=%cI", "main.."+branch, "--")
			if err != nil {
				return items, err
			}
			since, err := time.Parse(time.RFC3339, strings.TrimSpace(strings.SplitN(first, "\n", 2)[0]))
			if err != nil {
				return items, fmt.Errorf("%s: %w", branch, err)
			}
			items = append(items, Item{
				Workspace: s.name(space), What: branch, Since: since.UTC(),
				Clear: "git -C " + quote(shown) + " merge " + quote(branch),
			})
		}
		return items, nil
	})
}

// each is a part read workspace by workspace: one that can't be read is named in the part's problem, and the others'
// items stay.
func (s Sources) each(title string, read func(workspace.Workspace) ([]Item, error)) Part {
	if unlisted, ok := s.unlisted(title); ok {
		return unlisted
	}
	part := Part{Title: title}
	var problems []string
	for _, space := range s.Workspaces {
		items, err := read(space)
		part.Items = append(part.Items, items...)
		if err != nil {
			problems = append(problems, s.name(space)+": "+err.Error())
		}
	}
	part.Problem = strings.Join(problems, "; ")
	return part
}

// quarantined are each workspace's digests gitleaks stopped (§4.5), since they were written, by their path alone: their
// text is what gitleaks flagged. Nothing in kb lets one out, so what clears it is removing it once read.
func (s Sources) quarantined() Part {
	return s.each(Quarantined, func(space workspace.Workspace) ([]Item, error) {
		dir, err := space.Quarantine(s.Env)
		if err != nil {
			return nil, err
		}
		var items []Item
		err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !entry.Type().IsRegular() || !strings.HasSuffix(path, ".md") { // a link is no digest kb wrote
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			relative, _ := filepath.Rel(dir, path)
			items = append(items, Item{
				Workspace: s.name(space), What: relative, Since: info.ModTime().UTC(), Clear: "rm " + quote(s.shown(path)),
			})
			return nil
		})
		if errors.Is(err, fs.ErrNotExist) {
			err = nil // no quarantine yet
		}
		return items, err
	})
}

// staleAfter is how long a status note stays open before it waits on the user: a status that old has likely changed.
const staleAfter = 14 * 24 * time.Hour

// oldStatusNotes are the open status notes written over staleAfter ago, each once, though a machine note has a copy
// in each workspace that shares them, since resolving it in one resolves every copy still open (§4.10).
func (s Sources) oldStatusNotes() Part {
	seen := map[string]bool{}
	// kb resolves a note in the workspace of the folder it runs in: a root's, or for the default the home's, unless a
	// root holds the home, which leaves no folder to name
	defaultFrom := ""
	if home, ok := s.Env["HOME"]; ok {
		if covered, _ := s.covers(home); covered.Root == "" {
			defaultFrom = "cd ~ && "
		}
	}
	return s.each(OldStatusNotes, func(space workspace.Workspace) ([]Item, error) {
		inbox, err := space.Inbox(s.Env)
		if err != nil {
			return nil, err
		}
		var items []Item
		for _, open := range notes.Open(inbox) {
			if open.Kind != "status" || s.Clock().Sub(open.Time) <= staleAfter || seen[open.ID] {
				continue
			}
			seen[open.ID] = true
			from := defaultFrom
			if space.Root != "" {
				from = "cd " + quote(s.shown(space.Root)) + " && "
			}
			first, _, _ := strings.Cut(open.Text, "\n")
			items = append(items, Item{
				Workspace: s.name(space), What: open.ID + ", " + open.Scope(), Detail: first, Since: open.Time,
				Clear: from + "kb note --resolve " + open.ID,
			})
		}
		return items, nil
	})
}

// run is what the waiting list reads of one of `ship-flow runs --json`'s runs.
type run struct {
	Repo   string `json:"repo"`
	Path   string `json:"path"`
	Task   string `json:"task"`
	LastAt string `json:"last_at"`
	PR     string `json:"pr"` // null: none yet
	Error  string `json:"error"`
	Pauses struct {
		Open       bool   `json:"open"`
		LastReason string `json:"last_reason"`
	} `json:"pauses"`
}

// pausedFlows are the ship-flow runs, as `ship-flow runs` lists them, whose ledger ends on a pause while their branch
// is still in the repo: a run whose branch went, merged or dropped, is over whatever its ledger says.
func (s Sources) pausedFlows(call context.Context) Part {
	if unlisted, ok := s.unlisted(PausedFlows); ok {
		return unlisted
	}
	if s.ShipFlow == "" {
		return Part{Title: PausedFlows, Problem: "ship-flow isn't installed"}
	}
	out, err := s.run(call, s.ShipFlow, "runs", "--json")
	if err != nil {
		return Part{Title: PausedFlows, Problem: err.Error()}
	}
	var runs []run
	if err := json.Unmarshal(out, &runs); err != nil {
		return Part{Title: PausedFlows, Problem: "ship-flow runs: " + err.Error()}
	}
	part := Part{Title: PausedFlows}
	for _, each := range runs {
		if each.Error != "" || !each.Pauses.Open {
			continue
		}
		space, ok := s.covers(each.Path)
		if !ok {
			continue
		}
		var started flowStart
		raw, err := os.ReadFile(filepath.Join(each.Path, ".flow", each.Task, "flow.json"))
		if err != nil || json.Unmarshal(raw, &started) != nil || started.Branch == "" {
			continue // an older run that named no branch, or one gone since
		}
		if _, err := s.git(call, each.Path, "rev-parse", "--verify", "-q", "refs/heads/"+started.Branch); err != nil {
			continue
		}
		if s.landed(call, each.Path, started) {
			continue
		}
		since, err := time.Parse(time.RFC3339, each.LastAt)
		if err != nil {
			continue
		}
		shown := s.shown(each.Path)
		clear := "cd " + quote(shown) + " && git switch " + quote(started.Branch)
		switch {
		case started.Session != "":
			clear = "cd " + quote(shown) + " && claude --resume " + quote(started.Session)
		case each.PR != "":
			clear = each.PR
		}
		part.Items = append(part.Items, Item{
			Workspace: s.name(space), What: each.Repo + ": " + each.Task,
			Detail: each.Pauses.LastReason, Since: since.UTC(), Clear: clear,
		})
	}
	return part
}

// landed says whether a run's branch was rebase-merged into its own base while its local branch stayed: `git cherry`
// lists the run's own commits, those since its base, and marks each `-`, as its patch is there. Only that, so that the
// list never hides a run still waiting (Rodion's pick, 2026-12-08): patches on the main line don't say the run merged,
// as a backport's are there before it lands, so a run whose base is a fixed commit, merged on GitHub, stays listed
// until its branch goes, as does one with no commit of its own or no base, one merged by a merge commit or a
// fast-forward, and one where git can't tell.
func (s Sources) landed(call context.Context, repo string, started flowStart) bool {
	base := started.Base
	if base == "" || strings.HasPrefix(base, "-") { // a base an agent wrote that git would read as an option
		return false
	}
	out, err := s.git(call, repo, "cherry", base, "refs/heads/"+started.Branch)
	if err != nil || strings.TrimSpace(out) == "" {
		return false
	}
	for line := range strings.Lines(out) {
		if !strings.HasPrefix(line, "-") {
			return false
		}
	}
	return true
}

// flowStart is what a run's `.flow/<task>/flow.json` says of where it began, as `ship-flow start` wrote it.
type flowStart struct {
	Base    string `json:"base"`
	Branch  string `json:"branch"`
	Session string `json:"session"`
}

// greenPullRequests are the open pull requests in the user's repos whose checks passed and that the user hasn't
// reviewed, as GitHub's search finds them: a bot's approval, such as Cursor's, is no review of theirs, so
// `review:none` would leave out the ones a bot approved. They wait since they were opened.
func (s Sources) greenPullRequests(call context.Context) Part {
	if s.GH == "" {
		return Part{Title: GreenPullRequests, Problem: "gh isn't installed"}
	}
	out, err := s.run(call, s.GH, "search", "prs", "--owner", "@me", "--state", "open", "--checks", "success",
		"--draft=false", "--limit", strconv.Itoa(prLimit), "--json", "url,title,createdAt,repository,number", "--",
		"-reviewed-by:@me")
	if err != nil {
		return Part{Title: GreenPullRequests, Problem: err.Error()}
	}
	var found []struct {
		URL        string    `json:"url"`
		Title      string    `json:"title"`
		CreatedAt  time.Time `json:"createdAt"`
		Number     int       `json:"number"`
		Repository struct {
			NameWithOwner string `json:"nameWithOwner"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(out, &found); err != nil {
		return Part{Title: GreenPullRequests, Problem: "gh search prs: " + err.Error()}
	}
	part := Part{Title: GreenPullRequests}
	for _, pr := range found {
		part.Items = append(part.Items, Item{
			What:   fmt.Sprintf("%s#%d", pr.Repository.NameWithOwner, pr.Number),
			Detail: pr.Title, Since: pr.CreatedAt.UTC(), Clear: pr.URL,
		})
	}
	if len(found) >= prLimit {
		part.Problem = fmt.Sprintf("only the first %d GitHub found are shown", prLimit)
	}
	return part
}

// prLimit is how many pull requests the search asks for; gh's own default is 30.
const prLimit = 100

// covers is the workspace a repo is in, as kb names a folder's (§4.11), and whether the list covers it. A workspace's
// root is resolved, by Every and by `kb paths` alike, as are the roots ForHook gives.
func (s Sources) covers(folder string) (workspace.Workspace, bool) {
	in := workspace.ForHook(folder, s.roots)
	return in, slices.ContainsFunc(s.Workspaces, func(space workspace.Workspace) bool { return space.Root == in.Root })
}

// run runs a program and gives what it printed, or an error with the line it said that names the error, or that it
// gave no answer in time: GitHub slow or out of reach mustn't hold up the page or catchup.
func (s Sources) run(call context.Context, program string, args ...string) ([]byte, error) {
	return s.runAs(call, filepath.Base(program), program, args...)
}

// runAs is run, its errors under a label of the caller's.
func (s Sources) runAs(call context.Context, label, program string, args ...string) ([]byte, error) {
	wait := cmp.Or(s.Wait, 20*time.Second)
	bounded, cancel := context.WithTimeout(call, wait)
	defer cancel()
	command := exec.CommandContext(bounded, program, args...)
	command.WaitDelay = time.Second // a child left holding its output can't hold up the answer
	out, err := command.Output()
	if err != nil && call.Err() == nil && errors.Is(bounded.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("%s: no answer in %v", label, wait)
	}
	if exit, ok := err.(*exec.ExitError); ok {
		return nil, fmt.Errorf("%s: %s", label, cmp.Or(said(string(exit.Stderr)), exit.Error()))
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	return out, nil
}

// said is the line of a program's error output that names the error: git's `fatal:` or `error:` line, else the first,
// as a notice of a new release may come before it.
func said(stderr string) string {
	var first string
	for line := range strings.Lines(stderr) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "fatal:") || strings.HasPrefix(line, "error:") {
			return line
		}
		if first == "" {
			first = line
		}
	}
	return first
}

// shown is a path as the list shows it, cleaned as Tilde cleans it, with the home as `~` where the home is known, so
// that an agent reads no more of the machine than that.
func (s Sources) shown(path string) string {
	if shown, err := paths.Tilde(path, s.Env); err == nil {
		return strings.TrimSuffix(shown, "/.") // the home itself: ~
	}
	return paths.Join(path) // as Tilde would have it, but for the home
}

// git runs git in a folder, as run does, naming the folder in its errors.
func (s Sources) git(call context.Context, dir string, args ...string) (string, error) {
	out, err := s.runAs(call, "git in "+s.shown(dir), "git", append([]string{"-C", dir}, args...)...)
	return string(out), err
}

// Find is a program the list asks, on PATH, else beside kb-go, where a service's short PATH still finds one installed
// with it in ~/.local/bin; "" where there's none.
func Find(name string) string {
	if found, err := exec.LookPath(name); err == nil {
		return found
	}
	if self, err := os.Executable(); err == nil {
		beside := filepath.Join(filepath.Dir(self), name)
		if info, err := os.Stat(beside); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return beside
		}
	}
	return ""
}

// Age is how long an item has waited by `now`, roughly: days past two, else hours, else minutes.
func Age(now, since time.Time) string {
	switch gone := now.Sub(since); {
	case gone >= 48*time.Hour:
		return fmt.Sprintf("%d days", int(gone.Hours()/24))
	case gone >= time.Hour:
		return fmt.Sprintf("%d h", int(gone.Hours()))
	default:
		return fmt.Sprintf("%d min", max(0, int(gone.Minutes())))
	}
}

// Clock is the time now, by the sources' clock, for an item's Age.
func (s Sources) Clock() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

// quote is a path as a shell reads it back: as it is where that's safe, else in single quotes. `~/` stays outside them.
func quote(path string) string {
	if safe.MatchString(path) {
		return path
	}
	home, rest := "", path
	if strings.HasPrefix(path, "~/") {
		home, rest = "~/", path[2:]
	}
	return home + "'" + strings.ReplaceAll(rest, "'", `'\''`) + "'"
}

var safe = regexp.MustCompile(`^[A-Za-z0-9_./~@%+=:,-]+$`)
