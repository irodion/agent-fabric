package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/irodion/agent-fabric/go/internal/kbmcp"
	"github.com/irodion/agent-fabric/go/internal/notes"
	"github.com/irodion/agent-fabric/go/internal/notify"
	"github.com/irodion/agent-fabric/go/internal/paths"
	"github.com/irodion/agent-fabric/go/internal/tasks"
)

const taskUsage = `usage: kb task add --title T [--project FOLDER | --machine] [--ref R]... [--assignee A] [--agent A] [-]
       kb task add --from-loop <id> [--ref R]... [--assignee A] [--agent A] [-]   a card for an open loop
       kb task move <id> <lane>          a lane: backlog, todo, doing, review, done
       kb task comment <id> [--agent A] ("text" | -)
       kb task attach <id> <file>
       kb task list [--status S] [--project P | --all-projects]
       kb task show <id>
A description or comment given as - is read from stdin (docs/design.md §4.12).`

// usageError is the command line's fault: exit 2.
type usageError struct{ error }

// runTask runs `kb task`: the cards of the current folder's workspace (docs/design.md §4.12).
func runTask(args []string, ctx kbmcp.Context, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, taskUsage)
		return 2
	}
	if args[0] == "-h" || args[0] == "--help" { // a command's own options carry help too: errHelp below
		fmt.Fprintln(stdout, taskUsage)
		return 0
	}
	call := context.Background()
	out, err := taskCommand(call, args, ctx)
	var usage usageError
	var refusal *kbmcp.Refusal
	var bad *tasks.BadName
	switch {
	case errors.Is(err, errHelp):
		fmt.Fprintln(stdout, taskUsage)
		return 0
	case err == nil:
		fmt.Fprint(stdout, out)
		return 0
	case errors.As(err, &usage):
		fmt.Fprintf(stderr, "kb task %s: %v\n%s\n", args[0], usage.error, taskUsage)
		return 2
	case errors.As(err, &refusal):
		// err, not refusal alone: it may carry kb-go's hint about an older kb
		fmt.Fprintf(stderr, "kb task %s: %s\n", args[0], strings.TrimSpace(strings.TrimPrefix(err.Error(), "kb: ")))
		return 2
	case errors.As(err, &bad):
		fmt.Fprintf(stderr, "kb task %s: %v\n", args[0], err)
		return 2
	default:
		fmt.Fprintf(stderr, "kb task %s: %v\n", args[0], err)
		return 1
	}
}

func usagef(format string, args ...any) error { return usageError{fmt.Errorf(format, args...)} }

// badID is a word in a card id's place that can't be one: the command line's fault, found before kb is asked.
func badID(word string) error { return usagef("%q is no card id: t and 6 hex digits", word) }

// errHelp is a -h or --help among a command's options.
var errHelp = errors.New("help")

// commandOptions reads a subcommand's options as every kb-go command does: help is errHelp, and a mistake a usage
// error; after --, every word is text.
func commandOptions(args []string, values map[string]*string, lists map[string]*[]string,
	flags map[string]*bool,
) ([]string, error) {
	words, help, err := optionLists(args, values, lists, flags)
	switch {
	case help:
		return nil, errHelp
	case err != nil:
		return nil, usageError{err}
	}
	return words, nil
}

func now(ctx kbmcp.Context) time.Time {
	if ctx.Now != nil {
		return ctx.Now()
	}
	return time.Now()
}

func taskCommand(call context.Context, args []string, ctx kbmcp.Context) (string, error) {
	command, rest := args[0], args[1:]
	if command == "move" || command == "attach" || command == "show" { // words alone, after help and --
		var err error
		if rest, err = commandOptions(rest, nil, nil, nil); err != nil {
			return "", err
		}
		if len(rest) > 0 && !tasks.ValidID(rest[0]) {
			return "", badID(rest[0])
		}
	}
	switch command {
	case "add":
		return taskAdd(call, rest, ctx)
	case "move":
		if len(rest) != 2 {
			return "", usagef("takes a card's id and a lane")
		}
		if !slices.Contains(tasks.Lanes, rest[1]) {
			return "", usagef("%q is no lane: %s", rest[1], strings.Join(tasks.Lanes, ", "))
		}
		store, err := ctx.Store(call)
		if err != nil {
			return "", err
		}
		from, err := store.Move(rest[0], rest[1])
		if err == nil && from != rest[1] { // a move within its lane changes nothing to tell
			announce(ctx, store, rest[0], &from, rest[1], func() string {
				signature, _ := ctx.Sign(call, "") // who moved it, as a note would be signed; "" where kb can't tell
				return signature["name"]
			})
		}
		return "", err
	case "comment":
		return "", taskComment(call, rest, ctx)
	case "attach":
		if len(rest) != 2 {
			return "", usagef("takes a card's id and a file")
		}
		return taskAttach(call, rest[0], rest[1], ctx)
	case "list":
		var list kbmcp.TasksArgs
		words, err := commandOptions(rest, map[string]*string{"--status": &list.Status, "--project": &list.Project},
			nil, map[string]*bool{"--all-projects": &list.AllProjects})
		if err != nil {
			return "", err
		}
		if len(words) > 0 {
			return "", usagef("takes no words: %q", strings.Join(words, " "))
		}
		if err := ctx.CheckTasks(list); err != nil {
			return "", usageError{err}
		}
		return ctx.Tasks(call, list)
	case "show":
		if len(rest) != 1 {
			return "", usagef("takes a card's id")
		}
		return ctx.Task(call, rest[0])
	}
	return "", usagef("no command %q", command)
}

// taskAdd is `kb task add`: a new card, signed, in the backlog, for the current folder's project unless asked, or
// made from one of its workspace's open loops (docs/design.md §4.12).
func taskAdd(call context.Context, args []string, ctx kbmcp.Context) (string, error) {
	var title, folder, assignee, agent, fromLoop string
	var machine bool
	var refs []string
	words, err := commandOptions(args,
		map[string]*string{"--title": &title, "--project": &folder, "--assignee": &assignee, "--agent": &agent,
			"--from-loop": &fromLoop},
		map[string]*[]string{"--ref": &refs}, map[string]*bool{"--machine": &machine})
	if err != nil {
		return "", err
	}
	fromStdin := slices.Equal(words, []string{"-"})
	if len(words) > 0 && !fromStdin {
		return "", usagef("takes no words: %q; give the description on stdin with -", strings.Join(words, " "))
	}
	// JSON would write U+FFFD for a byte that isn't, another value than the one given
	if !allUTF8(append([]string{title, folder, assignee, agent, fromLoop}, refs...)...) {
		return "", usagef("an option's value isn't UTF-8")
	}
	switch {
	case fromLoop != "" && (title != "" || folder != "" || machine): // given at all, blank or not
		return "", usagef("--from-loop takes its title and project from the loop: drop --title, --project and --machine")
	case fromLoop == "" && strings.TrimSpace(title) == "":
		return "", usagef("--title is needed")
	case machine && folder != "":
		return "", usagef("--project and --machine: give one")
	case machine && len(refs) > 0:
		return "", usagef("drop --ref: a machine card is read in every project, where a path means something else")
	}
	description := ""
	if fromStdin {
		data, err := io.ReadAll(ctx.Stdin)
		if err != nil {
			return "", err
		}
		description = string(data)
	}
	if !utf8.ValidString(description) {
		return "", usagef("the description isn't UTF-8")
	}
	store, card, err := newCard(call, ctx, title, fromLoop, folder, machine)
	if err != nil {
		return "", err
	}
	for _, ref := range refs {
		if !slices.Contains(card.Refs, ref) { // such as the loop's own, given again: once is enough
			card.Refs = append(card.Refs, ref)
		}
	}
	if card.Agent, err = ctx.Sign(call, agent); err != nil {
		return "", err
	}
	card.Status, card.Description = tasks.Lanes[0], description
	if assignee = strings.TrimSpace(assignee); assignee != "" {
		card.Assignee = &assignee
	}
	added, err := store.Add(card, now(ctx))
	if errors.Is(err, fs.ErrNotExist) {
		// kb doctor --fix makes it, before an agent's sandbox can grant it; this makes it only outside a sandbox.
		if err = store.Make(); err == nil {
			added, err = store.Add(card, now(ctx))
		}
	}
	if err != nil {
		return "", err
	}
	card = added
	announce(ctx, store, card.ID, nil, card.Lane(), func() string { return card.Agent["name"] })
	return card.ID + " " + filepath.Join(store.Dir, card.ID, "card.md") + "\n", nil
}

// announce has a card's lane change posted where `[notify]` is set (docs/design.md §4.12), by a process of its own
// that the command doesn't wait for. Nothing about it fails the write, which is done: a `[notify]` set wrong is the
// child's to log. actor is asked only where something is posted, as signing a move asks the Python kb.
func announce(ctx kbmcp.Context, store tasks.Store, id string, from *string, to string, actor func() string) {
	if settings, err := notify.ReadSettings(ctx.Env); err == nil && settings == (notify.Settings{}) {
		return
	}
	notify.Start(ctx.Env, store, notify.Event{Event: "task.lane", Card: id, From: from, To: to, Actor: actor(),
		Time: now(ctx).UTC().Format(time.RFC3339)})
}

// allUTF8 checks each value on its own: joined, two halves of a character, one at the end of a value and one at
// the start of the next, would make a whole one.
func allUTF8(values ...string) bool {
	for _, value := range values {
		if !utf8.ValidString(value) {
			return false
		}
	}
	return true
}

// newCard is a card's store and what kb task add takes from where it's made: the open loop given, its title, its
// project, the loop and a ref to it; else the folder's project, or the machine's.
func newCard(call context.Context, ctx kbmcp.Context, title, fromLoop, folder string, machine bool) (
	tasks.Store, tasks.Card, error,
) {
	if fromLoop != "" {
		store, loop, err := ctx.FromLoop(call, fromLoop) // kb reads the id as kb loop close does
		if err != nil {
			return tasks.Store{}, tasks.Card{}, err
		}
		key := strconv.Itoa(loop.ID)
		return store, tasks.Card{Title: loop.Rule + ": " + loop.Subject, Project: loop.Project, Loop: &key,
			Refs: []string{"loop:" + key}}, nil
	}
	if folder != "" {
		if info, err := os.Stat(ctx.Resolve(folder)); err != nil || !info.IsDir() {
			return tasks.Store{}, tasks.Card{}, usagef("--project %s: no such folder", folder)
		}
	}
	store, project, err := ctx.For(call, folder)
	if machine {
		project = notes.Machine
	}
	return store, tasks.Card{Title: strings.TrimSpace(title), Project: project}, err
}

// taskComment is `kb task comment`: text at the card's end, signed as a note is and as long as one at most.
func taskComment(call context.Context, args []string, ctx kbmcp.Context) error {
	var agent string
	words, err := commandOptions(args, map[string]*string{"--agent": &agent}, nil, nil)
	if err != nil {
		return err
	}
	if len(words) != 2 {
		return usagef(`takes a card's id and the text, or - to read it from stdin`)
	}
	if !tasks.ValidID(words[0]) {
		return badID(words[0])
	}
	text := words[1]
	if text == "-" {
		data, err := io.ReadAll(ctx.Stdin)
		if err != nil {
			return err
		}
		text = string(data)
	}
	if !utf8.ValidString(agent) { // as for kb task add: a card's text is UTF-8
		return usagef("--agent isn't UTF-8")
	}
	text, err = tasks.CommentText(text) // before kb sign: the command line's fault, found without asking kb
	if errors.Is(err, tasks.ErrEmpty) { // kb note --task's text comes on stdin too, so the same words for both
		return usagef("the comment is empty; give the text as an argument, or - to read it from stdin")
	}
	if err != nil {
		return usageError{err}
	}
	signature, err := ctx.Sign(call, agent)
	if err != nil {
		return err
	}
	store, err := ctx.Store(call)
	if err != nil {
		return err
	}
	return store.Comment(words[0], signature["name"], text, now(ctx))
}

// taskAttach is `kb task attach`: a regular file the caller can read, copied in by its own name.
func taskAttach(call context.Context, id, path string, ctx kbmcp.Context) (string, error) {
	name := filepath.Base(path)
	if !tasks.ValidAttachment(name) {
		return "", &tasks.BadName{Name: name}
	}
	path = paths.Join(ctx.Cwd, path)                                 // `..` kept for the file system, as Resolve keeps it
	source, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK, 0) // a FIFO can't hang it
	if err != nil {
		return "", err
	}
	defer source.Close()
	if info, err := source.Stat(); err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s isn't a regular file", path)
	}
	store, err := ctx.Store(call)
	if err != nil {
		return "", err
	}
	taken, err := store.Attach(id, source, name)
	if err != nil {
		return "", err
	}
	return taken + "\n", nil
}
