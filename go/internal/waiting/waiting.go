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
	"slices"
	"strings"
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
	Workspaces []workspace.Workspace
	Now        func() time.Time // nil: time.Now
	ShipFlow   string           // the program, "" where it isn't installed
	GH         string           // GitHub's CLI, likewise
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

// List reads every part; a part that can't be read says why, and the others still come.
func List(call context.Context, sources Sources) []Part {
	parts := []Part{
		sources.ingestBranches(call), sources.quarantined(), sources.greenPullRequests(call),
		sources.pausedFlows(call), sources.oldStatusNotes(),
	}
	for _, part := range parts {
		slices.SortStableFunc(part.Items, func(a, b Item) int { return a.Since.Compare(b.Since) })
	}
	return parts
}

// name is how the list names a workspace: by its root, or "default".
func name(space workspace.Workspace) string {
	if space.Root == "" {
		return "default"
	}
	return space.Root
}

// ingestBranches are each wiki's `ingest/` branches not merged into main (§4.7), waiting since their first commit
// not on main: a branch's tip moves with each run that adds to it.
func (s Sources) ingestBranches(call context.Context) Part {
	part := Part{Title: IngestBranches}
	for _, space := range s.Workspaces {
		dir, err := space.Wiki(s.Env)
		if err != nil {
			return Part{Title: part.Title, Problem: err.Error()}
		}
		if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
			continue // no wiki yet: nothing ingested to review
		}
		branches, err := git(call, dir, "for-each-ref", "--no-merged=main", "--format=%(refname:short)",
			"refs/heads/ingest/")
		if err != nil {
			return Part{Title: part.Title, Problem: err.Error()}
		}
		shown, _ := paths.Tilde(dir, s.Env)
		for branch := range strings.Lines(branches) {
			branch = strings.TrimSuffix(branch, "\n")
			first, err := git(call, dir, "log", "--reverse", "--format=%cI", "main.."+branch, "--")
			if err != nil {
				return Part{Title: part.Title, Problem: err.Error()}
			}
			since, err := time.Parse(time.RFC3339, strings.TrimSpace(strings.SplitN(first, "\n", 2)[0]))
			if err != nil {
				return Part{Title: part.Title, Problem: fmt.Sprintf("%s: %v", branch, err)}
			}
			part.Items = append(part.Items, Item{
				Workspace: name(space), What: branch, Since: since.UTC(),
				Clear: "git -C " + shown + " merge " + branch,
			})
		}
	}
	return part
}

// quarantined are each workspace's digests gitleaks stopped (§4.5), since they were written, by their path alone: their
// text is what gitleaks flagged. Nothing in kb lets one out, so what clears it is removing it once read.
func (s Sources) quarantined() Part {
	part := Part{Title: Quarantined}
	for _, space := range s.Workspaces {
		dir, err := space.Quarantine(s.Env)
		if err != nil {
			return Part{Title: part.Title, Problem: err.Error()}
		}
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
			shown, _ := paths.Tilde(path, s.Env)
			part.Items = append(part.Items, Item{
				Workspace: name(space), What: relative, Since: info.ModTime().UTC(), Clear: "rm " + quote(shown),
			})
			return nil
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return Part{Title: part.Title, Problem: err.Error()}
		}
	}
	return part
}

// staleAfter is how long a status note stays open before it waits on the user: a status that old has likely changed.
const staleAfter = 14 * 24 * time.Hour

// oldStatusNotes are the open status notes written over staleAfter ago, each once, though a machine note has a copy
// in each workspace that shares them, since resolving it in one resolves every copy still open (§4.10).
func (s Sources) oldStatusNotes() Part {
	part := Part{Title: OldStatusNotes}
	seen := map[string]bool{}
	for _, space := range s.Workspaces {
		inbox, err := space.Inbox(s.Env)
		if err != nil {
			return Part{Title: part.Title, Problem: err.Error()}
		}
		for _, open := range notes.Open(inbox) {
			if open.Kind != "status" || s.now().Sub(open.Time) <= staleAfter || seen[open.ID] {
				continue
			}
			seen[open.ID] = true
			clear := "kb note --resolve " + open.ID
			if space.Root != "" { // kb resolves a note in the workspace of the folder it runs in
				clear = "cd " + quote(space.Root) + " && " + clear
			}
			first, _, _ := strings.Cut(open.Text, "\n")
			part.Items = append(part.Items, Item{
				Workspace: name(space), What: open.ID + ", " + open.Scope(), Detail: first, Since: open.Time,
				Clear: clear,
			})
		}
	}
	return part
}

// run is what the waiting list reads of one of `ship-flow runs --json`'s runs.
type run struct {
	Repo   string  `json:"repo"`
	Path   string  `json:"path"`
	Task   string  `json:"task"`
	LastAt string  `json:"last_at"`
	PR     *string `json:"pr"`
	Error  string  `json:"error"`
	Pauses struct {
		Open       bool   `json:"open"`
		LastReason string `json:"last_reason"`
	} `json:"pauses"`
}

// pausedFlows are the ship-flow runs, as `ship-flow runs` lists them, whose ledger ends on a pause while their branch
// is still in the repo: a run whose branch went, merged or dropped, is over whatever its ledger says.
func (s Sources) pausedFlows(call context.Context) Part {
	part := Part{Title: PausedFlows}
	if s.ShipFlow == "" {
		return Part{Title: part.Title, Problem: "ship-flow isn't installed"}
	}
	out, err := output(exec.CommandContext(call, s.ShipFlow, "runs", "--json"))
	if err != nil {
		return Part{Title: part.Title, Problem: err.Error()}
	}
	var runs []run
	if err := json.Unmarshal(out, &runs); err != nil {
		return Part{Title: part.Title, Problem: "ship-flow runs: " + err.Error()}
	}
	for _, each := range runs {
		if each.Error != "" || !each.Pauses.Open {
			continue
		}
		space, ok := s.covers(each.Path)
		if !ok {
			continue
		}
		var started struct {
			Branch  string `json:"branch"`
			Session string `json:"session"`
		}
		raw, err := os.ReadFile(filepath.Join(each.Path, ".flow", each.Task, "flow.json"))
		if err != nil || json.Unmarshal(raw, &started) != nil || started.Branch == "" {
			continue // an older run that named no branch, or one gone since
		}
		if _, err := git(call, each.Path, "rev-parse", "--verify", "-q", "refs/heads/"+started.Branch); err != nil {
			continue
		}
		since, err := time.Parse(time.RFC3339, each.LastAt)
		if err != nil {
			continue
		}
		shown, _ := paths.Tilde(each.Path, s.Env)
		clear := "cd " + quote(shown) + " && git switch " + started.Branch
		switch {
		case started.Session != "":
			clear = "cd " + quote(shown) + " && claude --resume " + quote(started.Session)
		case each.PR != nil && *each.PR != "":
			clear = *each.PR
		}
		part.Items = append(part.Items, Item{
			Workspace: name(space), What: each.Repo + ": " + each.Task,
			Detail: each.Pauses.LastReason, Since: since.UTC(), Clear: clear,
		})
	}
	return part
}

// greenPullRequests are the open pull requests in the user's repos whose checks passed and that the user hasn't
// reviewed, as GitHub's search finds them: a bot's approval, such as Cursor's, is no review of theirs, so
// `review:none` would leave out the ones a bot approved. They wait since they were opened.
func (s Sources) greenPullRequests(call context.Context) Part {
	part := Part{Title: GreenPullRequests}
	if s.GH == "" {
		return Part{Title: part.Title, Problem: "gh isn't installed"}
	}
	out, err := output(exec.CommandContext(call, s.GH, "search", "prs", "--owner", "@me", "--state", "open",
		"--checks", "success", "--draft=false", "--json", "url,title,createdAt,repository,number", "--",
		"-reviewed-by:@me"))
	if err != nil {
		return Part{Title: part.Title, Problem: err.Error()}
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
		return Part{Title: part.Title, Problem: "gh search prs: " + err.Error()}
	}
	for _, pr := range found {
		part.Items = append(part.Items, Item{
			What:   fmt.Sprintf("%s#%d", pr.Repository.NameWithOwner, pr.Number),
			Detail: pr.Title, Since: pr.CreatedAt.UTC(), Clear: pr.URL,
		})
	}
	return part
}

// covers is the workspace a repo is in, as kb names a folder's (§4.11), and whether the list covers it.
func (s Sources) covers(folder string) (workspace.Workspace, bool) {
	roots, _ := workspace.Roots(s.Env)
	in := workspace.ForHook(folder, roots)
	for _, space := range s.Workspaces {
		if space.Root == in.Root {
			return in, true
		}
		if resolved, err := paths.Resolve(space.Root); err == nil && space.Root != "" && resolved == in.Root {
			return in, true
		}
	}
	return in, false
}

// output runs a program and gives what it printed, or an error with what it said.
func output(command *exec.Cmd) ([]byte, error) {
	out, err := command.Output()
	if exit, ok := err.(*exec.ExitError); ok {
		return nil, fmt.Errorf("%s: %s", filepath.Base(command.Path), cmp.Or(strings.TrimSpace(string(exit.Stderr)),
			exit.Error()))
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(command.Path), err)
	}
	return out, nil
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

func (s Sources) now() time.Time {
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

// git runs git in a folder and gives its output, or an error with what git said.
func git(call context.Context, dir string, args ...string) (string, error) {
	command := exec.CommandContext(call, "git", append([]string{"-C", dir}, args...)...)
	out, err := command.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return "", fmt.Errorf("git in %s: %s", dir, strings.TrimSpace(string(exit.Stderr)))
		}
		return "", fmt.Errorf("git in %s: %w", dir, err)
	}
	return string(out), nil
}
