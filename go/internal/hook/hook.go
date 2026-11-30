// Package hook is `kb hook start|stop`, run by the agents' hooks to remind them of `kb note` (docs/design.md §4.10,
// §6). It keeps the Python kb's contract byte for byte: each agent's events and output, the markers, and nothing
// printed with exit 0 on any error, since a hook must never break a session.
package hook

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/irodion/agent-fabric/go/internal/gitinfo"
	"github.com/irodion/agent-fabric/go/internal/notes"
	"github.com/irodion/agent-fabric/go/internal/paths"
	"github.com/irodion/agent-fabric/go/internal/pyjson"
	"github.com/irodion/agent-fabric/go/internal/workspace"
)

// Agents are the agents kb's hooks run in, as `--agent` names them.
var Agents = []string{"claude-code", "codex", "copilot", "cursor"}

const (
	askAfter           = 10 * time.Minute
	askAgainAfter      = 8 * time.Hour // since the last question: a long session has moved on to other work
	askAfterCompaction = time.Hour     // since the last question: a small context can compact every few minutes
	keepMarkers        = 7 * 24 * time.Hour
	maxID              = 200
	// Question is what the stop hook asks, a fixed string.
	Question = "kb: before you finish: did this session find something the next agent must know (a broken or " +
		"flaky state, a trap, an error and its fix, a decision and its reason)? If so, leave it with `kb note`. " +
		"If not, just stop. kb asks this once per session, and again later in a long one."
	advice = "Most sessions need no note. Leave one with `kb note` (skill kb-note) only when you find something the " +
		"next agent must know."
)

var plainID = regexp.MustCompile(`^[A-Za-z0-9._/~:@+-]+$`) // a remote or a path, with no room for a sentence

// Context is what a hook sees of the world: the process's, or a test's own.
type Context struct {
	Env   paths.Env
	Cwd   string // "" where the process's folder can't be read
	Stdin io.Reader
	Now   time.Time
}

// Main runs `kb hook` with its arguments after `hook`, and gives what it prints: the agent's JSON, or nothing for any
// error, a command line it doesn't take among them. KB_NOW, where it holds an RFC 3339 time, is the clock, for the
// tests; any other value is someone else's, and left alone.
func Main(args []string, ctx Context) (out string) {
	defer func() {
		if recover() != nil {
			out = ""
		}
	}()
	event, agent, ok := parseArgs(args)
	if !ok {
		return ""
	}
	if now, err := time.Parse(time.RFC3339Nano, ctx.Env["KB_NOW"]); err == nil {
		ctx.Now = now
	}
	ctx.Now = ctx.Now.UTC().Truncate(time.Microsecond) // as a Python datetime holds it
	output, err := run(event, agent, ctx)
	if err != nil || output == nil {
		return ""
	}
	return pyjson.Dumps(output) + "\n"
}

// parseArgs reads `<start|stop> --agent <agent>` as Python's argparse took it: the event and the option in either
// order, the option as `--agent=X` too, or cut short to a prefix such as `--ag`.
func parseArgs(args []string) (event, agent string, ok bool) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, value, joined := strings.Cut(arg, "=")
		switch {
		case len(name) >= 3 && strings.HasPrefix("--agent", name):
			if !joined {
				if i+1 == len(args) {
					return "", "", false
				}
				i++
				value = args[i]
			}
			agent = value
		case event == "" && (arg == "start" || arg == "stop"):
			event = arg
		default:
			return "", "", false
		}
	}
	return event, agent, event != "" && slices.Contains(Agents, agent)
}

func run(event, agent string, ctx Context) (pyjson.Object, error) {
	raw, err := io.ReadAll(ctx.Stdin)
	if err != nil || !utf8.Valid(raw) {
		return nil, errors.New("the hook's input can't be read")
	}
	var input any
	if err := json.Unmarshal(raw, &input); err != nil {
		return nil, err
	}
	payload, ok := input.(map[string]any)
	if !ok {
		return nil, nil
	}
	if event == "start" {
		return start(agent, payload, ctx)
	}
	return stop(agent, payload, ctx)
}

// start is the session-start reminder, in the agent's hook output format.
func start(agent string, payload map[string]any, ctx Context) (pyjson.Object, error) {
	roots, err := workspace.Roots(ctx.Env)
	if err != nil {
		return nil, err
	}
	if skip, err := notForUs(agent, payload, ctx.Env, roots); skip || err != nil {
		return nil, err
	}
	marker, err := markerOf(agent, payload, ctx.Env)
	if err != nil {
		return nil, err
	}
	if marker != "" {
		// The reminder matters more than the marker. The stop hook counts its 10 minutes from here; before git can
		// hang.
		if _, err := seen(marker, ctx.Now); err == nil && payload["source"] == "compact" {
			_ = compacted(marker, ctx.Now)
		}
	}
	folder, err := folderOf(payload, ctx.Cwd)
	if err != nil {
		return nil, err
	}
	project, place, err := placeOf(folder, roots, ctx.Env)
	if err != nil {
		return nil, err
	}
	if marker != "" {
		_ = namePlace(marker, place, project, ctx.Now)
	}
	inbox, err := place.Inbox(ctx.Env)
	if err != nil {
		return nil, err
	}
	found := reminder(project, notes.Open(inbox))
	return contextFor(agent, found+" "+advice), nil
}

// reminder is what the start hook says of the open notes. Only a `status` note says what state the repo or the
// machine is in, so only those are a reason to check before relying on it; an idea is left out.
func reminder(project string, open []notes.Note) string {
	var here, machine, mine, theirs int
	for _, note := range open {
		if note.Kind == "idea" {
			continue
		}
		status := note.Kind == "status"
		switch scope := note.Scope(); {
		case scope == project && status:
			here++
		case scope == project:
			mine++
		case scope == notes.Machine && status:
			machine++
		case scope == notes.Machine:
			theirs++
		}
	}
	named := namedProject(project)
	var found string
	switch {
	case here > 0 || machine > 0:
		var relying []string
		if here > 0 {
			relying = append(relying, "the repo's state")
		}
		if machine > 0 {
			relying = append(relying, "the machine's setup")
		}
		found = fmt.Sprintf("kb: %s from earlier sessions %s, unchecked: run `kb inbox` before relying on %s.",
			counted(here+machine, "status note"), whose(here, machine, named), strings.Join(relying, " or "))
	case mine > 0 || theirs > 0:
		found = fmt.Sprintf("kb: no status notes from earlier sessions for %s.", named)
	default:
		return fmt.Sprintf("kb: no open notes from earlier sessions for %s.", named)
	}
	if mine == 0 && theirs == 0 {
		return found
	}
	lists := "`kb inbox` lists"
	if here > 0 || machine > 0 {
		lists = "It also lists"
	}
	return fmt.Sprintf("%s %s %s on gotchas, fixes and decisions %s: read the ones about what you work on.",
		found, lists, counted(mine+theirs, "note"), whose(mine, theirs, named))
}

// whose names the counted notes' owners, naming the project in every case: the reminder carries its id.
func whose(here, machine int, named string) string {
	switch {
	case here > 0 && machine > 0:
		return fmt.Sprintf("for %s, %d of them for this machine", named, machine)
	case machine > 0:
		return "for this machine, none for " + named
	}
	return "for " + named
}

func counted(n int, thing string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, thing)
	}
	return fmt.Sprintf("%d %ss", n, thing)
}

// stop makes the agent continue with the question at the first end of a turn that due allows. Every other end of a
// turn keeps the marker's project current, as nothing else tells it of `git init` or a move.
func stop(agent string, payload map[string]any, ctx Context) (pyjson.Object, error) {
	marker, err := markerOf(agent, payload, ctx.Env)
	if err != nil || marker == "" {
		return nil, err
	}
	roots, err := workspace.Roots(ctx.Env)
	if err != nil {
		return nil, err
	}
	if skip, err := notForUs(agent, payload, ctx.Env, roots); skip || err != nil {
		return nil, err
	}
	session, err := seen(marker, ctx.Now)
	if err != nil {
		return nil, err
	}
	finished := turnCompleted(payload) && !pyjson.Truthy(payload["stop_hook_active"])
	if finished && session.due(ctx.Now) {
		// First: a marker it can't update means no question. No git before this: it can outlast the hook's 10 s.
		asked := ctx.Now
		session.askedAt, session.compacted = &asked, false
		if err := record(marker, session, ctx.Now); err != nil {
			return nil, err
		}
		return continueWith(agent, Question), nil
	}
	folder, err := folderOf(payload, ctx.Cwd)
	if err != nil {
		return nil, err
	}
	project, place, err := placeOf(folder, roots, ctx.Env)
	if err != nil {
		return nil, err
	}
	return nil, namePlace(marker, place, project, ctx.Now)
}

// placeOf is the folder's project and workspace, each found through git, at once: each git call is mostly a process
// starting, so two in parallel save one's time on every hook.
func placeOf(folder string, roots []string, env paths.Env) (string, workspace.Workspace, error) {
	found := make(chan workspace.Workspace, 1)
	go func() {
		defer func() {
			if recover() != nil { // Main's recover doesn't reach this goroutine
				found <- workspace.Workspace{}
			}
		}()
		found <- workspace.ForHook(folder, roots)
	}()
	project, err := gitinfo.ProjectID(folder, env)
	return project, <-found, err
}

// turnCompleted is a turn not stopped by the user or an error: Cursor says so in `status`, Copilot CLI in
// `stopReason` (Claude Code doesn't run Stop hooks on an interrupt).
func turnCompleted(payload map[string]any) bool {
	status, statusSet := payload["status"]
	reason, reasonSet := payload["stopReason"]
	return (!statusSet || status == "completed") && (!reasonSet || reason == "end_turn")
}

// notForUs: Cursor CLI runs Claude Code's user hooks too, and its own entry already reminds it; and without an inbox
// kb isn't set up. Any workspace's inbox will do: the session's would take git, which can hang, before the stop hook
// asks.
func notForUs(agent string, payload map[string]any, env paths.Env, roots []string) (bool, error) {
	if _, cursor := payload["cursor_version"]; agent == "claude-code" && cursor {
		return true, nil
	}
	any, err := workspace.AnyInbox(env, roots)
	return !any, err
}

// markerOf is the session's marker file; "" without a session id to key it on.
func markerOf(agent string, payload map[string]any, env paths.Env) (string, error) {
	var session any
	for _, key := range []string{"session_id", "sessionId", "conversation_id"} {
		if pyjson.Truthy(payload[key]) {
			session = payload[key]
			break
		}
	}
	id, ok := session.(string)
	if !ok {
		return "", nil
	}
	dir, err := paths.HooksDir(env)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(agent + "\x00" + id))
	return paths.Join(dir, agent+"-"+hex.EncodeToString(digest[:])[:32]+".json"), nil
}

// folderOf is the session's folder: `cwd` in the input, or Cursor's first workspace root (Cursor runs user hooks from
// ~/.cursor); else the folder the hook runs in. A value that's no folder fails, as in Python.
func folderOf(payload map[string]any, cwd string) (string, error) {
	folder := payload["cwd"]
	if !pyjson.Truthy(folder) {
		roots := payload["workspace_roots"]
		if !pyjson.Truthy(roots) {
			if cwd == "" {
				return "", errors.New("the folder the hook runs in can't be read")
			}
			return cwd, nil
		}
		switch roots := roots.(type) {
		case []any:
			folder = roots[0]
		case string:
			folder = string([]rune(roots)[:1])
		default:
			return "", errors.New("workspace_roots holds no folder")
		}
	}
	named, ok := folder.(string)
	if !ok {
		return "", errors.New("the folder is no path")
	}
	return paths.Join(named), nil // as Path(named): "" is the current folder
}

// namedProject is the project as the reminder names it. Its id is the one text there that kb doesn't write: it comes
// from a remote or a folder name, which can carry an instruction. So only a plain id goes in, cut to maxID.
func namedProject(project string) string {
	if !plainID.MatchString(project) {
		return "this project"
	}
	if len(project) <= maxID {
		return project
	}
	return project[:maxID-1] + "…"
}

// contextFor is text for the model at session start, as each agent's hooks take it.
func contextFor(agent, text string) pyjson.Object {
	switch agent {
	case "copilot":
		return pyjson.Object{{Key: "additionalContext", Value: text}}
	case "cursor":
		return pyjson.Object{{Key: "additional_context", Value: text}}
	}
	return pyjson.Object{{Key: "hookSpecificOutput", Value: pyjson.Object{
		{Key: "hookEventName", Value: "SessionStart"}, {Key: "additionalContext", Value: text}}}}
}

// continueWith makes the agent take another turn with this text, as each agent's end-of-turn hook takes it.
func continueWith(agent, text string) pyjson.Object {
	if agent == "cursor" {
		return pyjson.Object{{Key: "followup_message", Value: text}}
	}
	return pyjson.Object{{Key: "decision", Value: "block"}, {Key: "reason", Value: text}}
}
