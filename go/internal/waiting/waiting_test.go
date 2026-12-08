// Seam: waiting.List, the one reader of what waits on the user (docs/design.md §4.8), over real folders: a wiki in
// git, a quarantine, inboxes, with stand-in `gh` and `ship-flow` programs and a clock the test fixes.
package waiting_test

import (
	"cmp"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/irodion/agent-fabric/go/internal/paths"
	"github.com/irodion/agent-fabric/go/internal/waiting"
	"github.com/irodion/agent-fabric/go/internal/workspace"
)

var now = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

// home is a fresh home folder, kb's data under it, with no gh or ship-flow unless a test gives one.
func home(t *testing.T) waiting.Sources {
	t.Helper()
	folder := t.TempDir()
	return waiting.Sources{
		Env:        paths.Env{"HOME": folder},
		Workspaces: []workspace.Workspace{{}},
		Now:        func() time.Time { return now },
	}
}

// run runs a command in a folder, git's dates fixed by `at` where given, and fails the test on an error.
func run(t *testing.T, dir string, at string, args ...string) string {
	t.Helper()
	command := exec.Command(args[0], args[1:]...)
	command.Dir = dir
	command.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if at != "" {
		command.Env = append(command.Env, "GIT_AUTHOR_DATE="+at, "GIT_COMMITTER_DATE="+at)
	}
	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return string(out)
}

// commit commits one more file in the checkout, at a time.
func commit(t *testing.T, dir, name, at string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, dir, at, "git", "add", name)
	run(t, dir, at, "git", "commit", "-qm", name)
}

// wiki makes the default workspace's wiki, ~/wiki, in git on main.
func wiki(t *testing.T, sources waiting.Sources) string {
	t.Helper()
	dir := filepath.Join(sources.Env["HOME"], "wiki")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, dir, "", "git", "init", "-q", "-b", "main")
	commit(t, dir, "index.md", "2026-11-01T00:00:00Z")
	return dir
}

// part is the part of the list with this title.
func part(t *testing.T, parts []waiting.Part, title string) waiting.Part {
	t.Helper()
	for _, each := range parts {
		if each.Title == title {
			return each
		}
	}
	t.Fatalf("no part %q in %+v", title, parts)
	return waiting.Part{}
}

func TestAnUnmergedIngestBranchWaitsSinceItsFirstCommitWithTheMergeThatClearsIt(t *testing.T) {
	sources := home(t)
	dir := wiki(t, sources)
	run(t, dir, "", "git", "switch", "-qc", "ingest/2026-11-29")
	commit(t, dir, "a.md", "2026-11-29T05:00:00Z")
	commit(t, dir, "b.md", "2026-12-08T03:00:00Z") // a later run's commit on the same branch
	run(t, dir, "", "git", "switch", "-qc", "ingest/2026-11-20", "main")
	commit(t, dir, "c.md", "2026-11-20T05:00:00Z")
	run(t, dir, "", "git", "switch", "-q", "main")
	run(t, dir, "2026-11-21T00:00:00Z", "git", "merge", "-q", "--no-edit", "ingest/2026-11-20") // merged: cleared
	run(t, dir, "", "git", "branch", "other")
	run(t, dir, "", "git", "switch", "-qc", "ingest/a;b", "main") // a name a shell would split
	commit(t, dir, "d.md", "2026-11-30T05:00:00Z")
	run(t, dir, "", "git", "switch", "-q", "main")

	got := part(t, waiting.List(context.Background(), sources), waiting.IngestBranches)
	want := []waiting.Item{{
		Workspace: "default", What: "ingest/2026-11-29", Since: time.Date(2026, 11, 29, 5, 0, 0, 0, time.UTC),
		Clear: "git -C ~/wiki merge ingest/2026-11-29",
	}, {
		Workspace: "default", What: "ingest/a;b", Since: time.Date(2026, 11, 30, 5, 0, 0, 0, time.UTC),
		Clear: "git -C ~/wiki merge 'ingest/a;b'",
	}}
	if got.Problem != "" || !equal(got.Items, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// file writes a file under a folder, its time set, its folders made.
func file(t *testing.T, dir, path, text string, at time.Time) string {
	t.Helper()
	name := filepath.Join(dir, path)
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(name, at, at); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestAQuarantinedDigestWaitsSinceItWasWrittenByItsPathAloneWithTheRmThatClearsIt(t *testing.T) {
	sources := home(t)
	quarantine := filepath.Join(sources.Env["HOME"], ".local/share/agent-fabric/quarantine")
	written := time.Date(2026, 11, 27, 9, 30, 0, 0, time.UTC)
	digest := "raw/sessions/github.com/me/app/2026/11/2026-11-27-claude-ce7d1694.md"
	file(t, quarantine, digest, "a digest holding AKIA-what-gitleaks-saw", written)
	if err := os.Symlink(filepath.Join(quarantine, digest), filepath.Join(quarantine, "raw/link.md")); err != nil {
		t.Fatal(err)
	}

	got := part(t, waiting.List(context.Background(), sources), waiting.Quarantined)
	want := []waiting.Item{{
		Workspace: "default", What: digest, Since: written,
		Clear: "rm ~/.local/share/agent-fabric/quarantine/" + digest,
	}}
	if got.Problem != "" || !equal(got.Items, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// note is a fabric.note/1 note's file in an inbox.
func note(t *testing.T, inbox, id, kind, project, when, resolves, text string) {
	t.Helper()
	resolved := "null"
	if resolves != "" {
		resolved = `"` + resolves + `"`
	}
	file(t, inbox, when[:10]+"-"+id+".md", "---\nschema: \"fabric.note/1\"\nid: \""+id+"\"\nkind: \""+kind+
		"\"\nagent: {\"name\": \"Claude Code\"}\nproject: \""+project+"\"\ncwd: \"~/app\"\nbranch: null\n"+
		"commit: null\ntime: \""+when+"\"\nrefs: []\nresolves: "+resolved+"\n---\n"+text+"\n", now)
}

func TestAStatusNoteOpenForOverFourteenDaysWaitsWithTheResolveThatClearsItOnceAcrossWorkspaces(t *testing.T) {
	sources := home(t)
	root := t.TempDir()
	sources.Workspaces = append(sources.Workspaces, workspace.Workspace{Root: root})
	inbox := filepath.Join(sources.Env["HOME"], ".local/share/agent-fabric/inbox")
	rootInbox := filepath.Join(root, ".fabric/inbox")
	note(t, inbox, "n000001", "status", "github.com/me/app", "2026-11-20T08:00:00Z", "", "the deploy waits on a key\nmore")
	note(t, inbox, "n000002", "status", "github.com/me/app", "2026-11-28T08:00:00Z", "", "too new to wait")
	note(t, inbox, "n000003", "status", "github.com/me/app", "2026-11-01T08:00:00Z", "", "resolved since")
	note(t, inbox, "n000004", "status", "github.com/me/app", "2026-11-02T08:00:00Z", "n000003", "done")
	note(t, inbox, "n000005", "gotcha", "github.com/me/app", "2026-11-01T08:00:00Z", "", "not a status")
	for _, folder := range []string{inbox, rootInbox} { // a machine note, one copy in each workspace
		note(t, folder, "n000006", "status", "machine", "2026-11-10T08:00:00Z", "", "the backup disk is full")
	}
	note(t, rootInbox, "n000007", "status", "github.com/me/lib", "2026-11-15T08:00:00Z", "", "the root's own")

	got := part(t, waiting.List(context.Background(), sources), waiting.OldStatusNotes)
	want := []waiting.Item{
		{Workspace: "default", What: "n000006, machine", Detail: "the backup disk is full",
			// from the home, in no root's workspace, as kb resolves a note in the workspace of the folder it runs in
			Since: time.Date(2026, 11, 10, 8, 0, 0, 0, time.UTC), Clear: "cd ~ && kb note --resolve n000006"},
		{Workspace: root, What: "n000007, github.com/me/lib", Detail: "the root's own",
			Since: time.Date(2026, 11, 15, 8, 0, 0, 0, time.UTC), Clear: "cd " + root + " && kb note --resolve n000007"},
		{Workspace: "default", What: "n000001, github.com/me/app", Detail: "the deploy waits on a key",
			Since: time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC), Clear: "cd ~ && kb note --resolve n000001"},
	}
	if got.Problem != "" || !equal(got.Items, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestAWorkspaceRootedAtTheHomeIsNamedTildeAndItsNotesClearedFromThere(t *testing.T) {
	sources := home(t)
	root := sources.Env["HOME"]
	sources.Workspaces = []workspace.Workspace{{Root: root}}
	note(t, filepath.Join(root, ".fabric/inbox"), "n000001", "status", "machine", "2026-11-01T08:00:00Z", "", "old")

	got := part(t, waiting.List(context.Background(), sources), waiting.OldStatusNotes)
	want := []waiting.Item{{
		Workspace: "~", What: "n000001, machine", Detail: "old",
		Since: time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC), Clear: "cd ~ && kb note --resolve n000001",
	}}
	if got.Problem != "" || !equal(got.Items, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// program is a stand-in program in a folder of its own: a shell script with this body.
func program(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// flow makes a repo with a flow's files, as ship-flow start writes them, on the branch given ("" for none left).
func flow(t *testing.T, repo, task, branch, session string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(repo, ".git")); err != nil {
		if err := os.MkdirAll(repo, 0o755); err != nil {
			t.Fatal(err)
		}
		run(t, repo, "", "git", "init", "-q", "-b", "main")
		commit(t, repo, "README", "2026-11-01T00:00:00Z")
	}
	if branch != "" { // with a commit of its own
		run(t, repo, "", "git", "switch", "-qc", branch, "main")
		commit(t, repo, task+".txt", "2026-11-02T00:00:00Z")
		run(t, repo, "", "git", "switch", "-q", "main")
	}
	file(t, repo, ".flow/"+task+"/flow.json", `{"task": "`+task+`", "base": "main", "branch": "`+
		strings.ReplaceAll(cmp.Or(branch, task), `"`, `\"`)+`", "session": "`+session+`"}`, now)
}

func TestAFlowWhoseLedgerEndsOnAPauseWaitsWhileItsBranchIsHereWithTheResumeThatClearsIt(t *testing.T) {
	sources := home(t)
	repo := filepath.Join(sources.Env["HOME"], "code", "app")
	flow(t, repo, "parked", "parked", "5b30-92c5")
	flow(t, repo, "merged", "", "aaaa") // its branch gone: the PR was merged
	flow(t, repo, "going", "going", "bbbb")
	flow(t, repo, "rebased", "rebased", "cccc") // rebase-merged: its commit is on main, its branch still here
	run(t, repo, "2026-11-03T00:00:00Z", "git", "cherry-pick", "rebased")
	flow(t, repo, "odd", "x;echo", "") // a branch name a shell would split, and no session to resume
	// A stacked run, its base a fixed commit, rebase-merged onto the main line rather than its base: listed until its
	// branch goes, as patches on the main line don't say the run merged (Rodion's pick).
	start := strings.TrimSpace(run(t, repo, "", "git", "rev-list", "--max-parents=0", "HEAD"))
	flow(t, repo, "stacked", "stacked", "dddd")
	run(t, repo, "2026-11-04T00:00:00Z", "git", "cherry-pick", "stacked")
	file(t, repo, ".flow/stacked/flow.json", `{"base": "`+start+`", "branch": "stacked", "session": "dddd"}`, now)
	// Merged by a merge commit, which the list doesn't tell from waiting, so it stays listed until its branch goes
	// (Rodion's pick).
	flow(t, repo, "merged-commit", "merged-commit", "eeee")
	run(t, repo, "2026-11-05T00:00:00Z", "git", "merge", "-q", "--no-ff", "--no-edit", "merged-commit")
	// One just started, with no commit of its own yet: still waiting.
	run(t, repo, "", "git", "branch", "fresh")
	file(t, repo, ".flow/fresh/flow.json", `{"base": "main", "branch": "fresh", "session": "ffff"}`, now)
	// Still waiting, though the main line holds patches they carry, so a check on it would hide them: a stacked run
	// with no commit of its own yet, its parent rebase-merged; a backport, its base a release line, its commits picked
	// from main; a run that names no base.
	flow(t, repo, "parent", "parent", "")
	run(t, repo, "2026-11-06T00:00:00Z", "git", "cherry-pick", "parent")
	parent := strings.TrimSpace(run(t, repo, "", "git", "rev-parse", "parent"))
	run(t, repo, "", "git", "branch", "child", "parent")
	file(t, repo, ".flow/child/flow.json", `{"base": "`+parent+`", "branch": "child", "session": "gggg"}`, now)
	run(t, repo, "", "git", "branch", "release", start)
	run(t, repo, "", "git", "switch", "-qc", "backport", "release")
	run(t, repo, "2026-11-07T00:00:00Z", "git", "cherry-pick", "rebased")
	run(t, repo, "", "git", "switch", "-q", "main")
	file(t, repo, ".flow/backport/flow.json", `{"base": "release", "branch": "backport", "session": "hhhh"}`, now)
	flow(t, repo, "nobase", "nobase", "")
	run(t, repo, "2026-11-08T00:00:00Z", "git", "cherry-pick", "nobase")
	file(t, repo, ".flow/nobase/flow.json", `{"branch": "nobase", "session": "iiii"}`, now)
	// The main line as a clone names it, origin/HEAD, which the list leaves alone (Rodion's pick).
	run(t, repo, "", "git", "update-ref", "refs/remotes/origin/main", "main")
	run(t, repo, "", "git", "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	runs := `[
	  {"repo": "app", "path": "` + repo + `", "task": "stacked", "last_at": "2026-12-01T00:00:00Z",
	   "pr": null, "pauses": {"open": true, "last_reason": "done"}},
	  {"repo": "app", "path": "` + repo + `", "task": "merged-commit", "last_at": "2026-12-01T00:00:00Z",
	   "pr": null, "pauses": {"open": true, "last_reason": "done"}},
	  {"repo": "app", "path": "` + repo + `", "task": "child", "last_at": "2026-12-05T00:00:00Z",
	   "pr": null, "pauses": {"open": true, "last_reason": "child"}},
	  {"repo": "app", "path": "` + repo + `", "task": "backport", "last_at": "2026-12-06T00:00:00Z",
	   "pr": null, "pauses": {"open": true, "last_reason": "backport"}},
	  {"repo": "app", "path": "` + repo + `", "task": "nobase", "last_at": "2026-12-07T00:00:00Z",
	   "pr": null, "pauses": {"open": true, "last_reason": "nobase"}},
	  {"repo": "app", "path": "` + repo + `", "task": "fresh", "last_at": "2026-12-04T00:00:00Z",
	   "pr": null, "pauses": {"open": true, "last_reason": "asking first"}},
	  {"repo": "app", "path": "` + repo + `", "task": "rebased", "last_at": "2026-12-01T00:00:00Z",
	   "pr": null, "pauses": {"open": true, "last_reason": "done"}},
	  {"repo": "app", "path": "` + repo + `", "task": "odd", "last_at": "2026-12-03T00:00:00Z",
	   "pr": null, "pauses": {"open": true, "last_reason": "asking"}},
	  {"repo": "app", "path": "` + repo + `", "task": "parked", "last_at": "2026-12-02T07:04:43Z",
	   "pr": null, "pauses": {"open": true, "last_reason": "escalated: review found 3 blocking"}},
	  {"repo": "app", "path": "` + repo + `", "task": "merged", "last_at": "2026-11-28T21:19:40Z",
	   "pr": "https://github.com/me/app/pull/67", "pauses": {"open": true, "last_reason": "done"}},
	  {"repo": "app", "path": "` + repo + `", "task": "going", "last_at": "2026-12-08T10:00:00Z",
	   "pr": null, "pauses": {"open": false, "last_reason": "waiting for pr-wait"}},
	  {"repo": "app", "path": "` + repo + `", "task": "broken", "error": "ValueError: flow.json line 1"}
	]`
	sources.ShipFlow = program(t, "ship-flow", `[ "$*" = "runs --json" ] || exit 9; cat <<'EOF'
`+runs+`
EOF
`)

	got := part(t, waiting.List(context.Background(), sources), waiting.PausedFlows)
	want := []waiting.Item{{
		Workspace: "default", What: "app: stacked", Detail: "done",
		Since: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Clear: "cd ~/code/app && claude --resume dddd",
	}, {
		Workspace: "default", What: "app: merged-commit", Detail: "done",
		Since: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Clear: "cd ~/code/app && claude --resume eeee",
	}, {
		Workspace: "default", What: "app: parked", Detail: "escalated: review found 3 blocking",
		Since: time.Date(2026, 12, 2, 7, 4, 43, 0, time.UTC), Clear: "cd ~/code/app && claude --resume 5b30-92c5",
	}, {
		Workspace: "default", What: "app: odd", Detail: "asking",
		Since: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC), Clear: "cd ~/code/app && git switch 'x;echo'",
	}, {
		Workspace: "default", What: "app: fresh", Detail: "asking first",
		Since: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC), Clear: "cd ~/code/app && claude --resume ffff",
	}}
	for i, task := range []string{"child", "backport", "nobase"} {
		want = append(want, waiting.Item{
			Workspace: "default", What: "app: " + task, Detail: task,
			Since: time.Date(2026, 12, 5+i, 0, 0, 0, 0, time.UTC),
			Clear: "cd ~/code/app && claude --resume " + strings.Repeat(string(rune('g'+i)), 4),
		})
	}
	if got.Problem != "" || !equal(got.Items, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestAListOfOneWorkspaceLeavesOutTheFlowsOfReposInAnother(t *testing.T) {
	sources := home(t)
	root := filepath.Join(sources.Env["HOME"], "work")
	file(t, sources.Env["HOME"], ".config/agent-fabric/config.toml", "[[workspace]]\nroot = \"~/work\"\n", now)
	inside, outside := filepath.Join(root, "app"), filepath.Join(sources.Env["HOME"], "code", "app")
	flow(t, inside, "parked", "parked", "s-in")
	flow(t, outside, "parked", "parked", "s-out")
	entry := `{"repo": "app", "path": "%s", "task": "parked", "last_at": "2026-12-02T07:04:43Z", "pr": null,
	  "pauses": {"open": true, "last_reason": "waiting"}}`
	sources.ShipFlow = program(t, "ship-flow", "cat <<'EOF'\n["+strings.Replace(entry, "%s", inside, 1)+", "+
		strings.Replace(entry, "%s", outside, 1)+"]\nEOF\n")
	sources.Workspaces = []workspace.Workspace{{Root: root}}

	got := part(t, waiting.List(context.Background(), sources), waiting.PausedFlows)
	if got.Problem != "" || len(got.Items) != 1 || got.Items[0].Workspace != "~/work" || // as the Tasks board names it
		got.Items[0].Clear != "cd ~/work/app && claude --resume s-in" {
		t.Fatalf("got %+v", got)
	}
}

func TestAGreenPullRequestTheUserHasntReviewedWaitsSinceItOpenedWithItsLink(t *testing.T) {
	sources := home(t)
	// Only this query answers: open, checks green, not a draft, in the user's repos, and no review of the user's,
	// as a bot's approval isn't one.
	sources.GH = program(t, "gh", `[ "$*" = "search prs --owner @me --state open --checks success --draft=false `+
		`--limit 100 --json url,title,createdAt,repository,number -- -reviewed-by:@me" ] || { echo "asked: $*" >&2; exit 9; }
cat <<'EOF'
[{"url": "https://github.com/me/web/pull/202", "title": "Deploy <b>now</b>", "createdAt": "2026-11-13T08:48:05Z",
  "number": 202, "repository": {"name": "web", "nameWithOwner": "me/web"}},
 {"url": "https://github.com/me/lib/pull/139", "title": "chore(deps): bump pip", "createdAt": "2026-09-01T22:19:25Z",
  "number": 139, "repository": {"name": "lib", "nameWithOwner": "me/lib"}}]
EOF
`)

	got := part(t, waiting.List(context.Background(), sources), waiting.GreenPullRequests)
	want := []waiting.Item{
		{What: "me/lib#139", Detail: "chore(deps): bump pip", Since: time.Date(2026, 9, 1, 22, 19, 25, 0, time.UTC),
			Clear: "https://github.com/me/lib/pull/139"},
		{What: "me/web#202", Detail: "Deploy <b>now</b>", Since: time.Date(2026, 11, 13, 8, 48, 5, 0, time.UTC),
			Clear: "https://github.com/me/web/pull/202"},
	}
	if got.Problem != "" || !equal(got.Items, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestAPartThatCantBeReadSaysWhyAndAWorkspaceWithNothingYetHasNothingWaiting(t *testing.T) {
	sources := home(t) // no wiki, quarantine or inbox yet, and no ship-flow
	sources.GH = program(t, "gh", "echo 'To get started with GitHub CLI, please run:  gh auth login' >&2; exit 4\n")

	parts := waiting.List(context.Background(), sources)
	var titles []string
	for _, each := range parts {
		titles = append(titles, each.Title)
	}
	wantTitles := []string{waiting.IngestBranches, waiting.Quarantined, waiting.GreenPullRequests,
		waiting.PausedFlows, waiting.OldStatusNotes}
	if strings.Join(titles, "|") != strings.Join(wantTitles, "|") {
		t.Fatalf("parts %q", titles)
	}
	problems := map[string]string{
		waiting.GreenPullRequests: "gh: To get started with GitHub CLI, please run:  gh auth login",
		waiting.PausedFlows:       "ship-flow isn't installed",
	}
	for _, each := range parts {
		if each.Problem != problems[each.Title] || len(each.Items) != 0 {
			t.Errorf("%s: %+v", each.Title, each)
		}
	}
}

func TestAProgramThatDoesntAnswerInTimeIsAPartNotReadAndTheListStillComes(t *testing.T) {
	sources := home(t)
	sources.Wait = 300 * time.Millisecond
	sources.GH = program(t, "gh", "exec sleep 30\n")

	started := time.Now()
	got := part(t, waiting.List(context.Background(), sources), waiting.GreenPullRequests)

	if took := time.Since(started); took > 10*time.Second {
		t.Fatalf("took %v", took)
	}
	if got.Problem != "gh: no answer in 300ms" || len(got.Items) != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestAWorkspaceThatCantBeReadIsNamedAndTheOthersItemsStay(t *testing.T) {
	sources := home(t)
	dir := wiki(t, sources)
	run(t, dir, "", "git", "switch", "-qc", "ingest/2026-11-29")
	commit(t, dir, "a.md", "2026-11-29T05:00:00Z")
	root := t.TempDir()
	sources.Workspaces = append(sources.Workspaces, workspace.Workspace{Root: root})
	broken, err := sources.Workspaces[1].Wiki(sources.Env)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(broken, 0o755); err != nil { // a wiki folder git can't read: not a repo
		t.Fatal(err)
	}
	run(t, broken, "", "git", "init", "-q", "-b", "master") // no main to merge into

	got := part(t, waiting.List(context.Background(), sources), waiting.IngestBranches)

	if len(got.Items) != 1 || got.Items[0].What != "ingest/2026-11-29" {
		t.Fatalf("got %+v", got)
	}
	if !strings.HasPrefix(got.Problem, root+": ") {
		t.Fatalf("problem %q", got.Problem)
	}
}

func equal(got, want []waiting.Item) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i].Workspace != want[i].Workspace || got[i].What != want[i].What || got[i].Detail != want[i].Detail ||
			!got[i].Since.Equal(want[i].Since) || got[i].Clear != want[i].Clear {
			return false
		}
	}
	return true
}
