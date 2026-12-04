package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/irodion/agent-fabric/go/internal/kbmcp"
	"github.com/irodion/agent-fabric/go/internal/notes"
	"github.com/irodion/agent-fabric/go/internal/tasks"
)

const taskUsage = `usage: kb task add --title T [--project FOLDER | --machine] [--ref R]... [--assignee A] [--agent A] [-]
       kb task move <id> <lane>          a lane: backlog, todo, doing, review, done
       kb task comment <id> [--agent A] ("text" | -)
       kb task attach <id> <file>
       kb task list [--status S] [--project P | --all-projects]
       kb task show <id>
A description or comment given as - is read from stdin (docs/design.md §4.12).`

// maxText is a comment's limit, a note's (docs/design.md §4.10).
const maxText = 500

// usageError is the command line's fault: exit 2.
type usageError struct{ error }

// runTask runs `kb task`: the cards of the current folder's workspace (docs/design.md §4.12).
func runTask(args []string, ctx kbmcp.Context, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, taskUsage)
		return 2
	}
	// Help in the command's place, right after it, or among a command's options; after --, -h is text.
	if help := []string{"-h", "--help"}; slices.Contains(help, args[0]) || (len(args) > 1 && slices.Contains(help, args[1])) {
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
	case errors.As(err, &refusal), errors.As(err, &bad):
		fmt.Fprintf(stderr, "kb task %s: %v\n", args[0], err)
		return 2
	default:
		fmt.Fprintf(stderr, "kb task %s: %v\n", args[0], err)
		return 1
	}
}

func usagef(format string, args ...any) error { return usageError{fmt.Errorf(format, args...)} }

// errHelp is a -h or --help among a command's options.
var errHelp = errors.New("help")

func now(ctx kbmcp.Context) time.Time {
	if ctx.Now != nil {
		return ctx.Now()
	}
	return time.Now()
}

func taskCommand(call context.Context, args []string, ctx kbmcp.Context) (string, error) {
	command, rest := args[0], args[1:]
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
		if err == nil {
			err = store.Move(rest[0], rest[1])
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
		words, help, err := options(rest, map[string]*string{"--status": &list.Status, "--project": &list.Project},
			map[string]*bool{"--all-projects": &list.AllProjects})
		if help {
			return "", errHelp
		}
		if err == nil && len(words) > 0 {
			err = fmt.Errorf("takes no words: %q", strings.Join(words, " "))
		}
		if err == nil {
			err = ctx.CheckTasks(list)
		}
		if err != nil {
			return "", usageError{err}
		}
		return ctx.Tasks(call, list)
	case "show":
		if len(rest) != 1 || strings.HasPrefix(rest[0], "-") {
			return "", usagef("takes a card's id")
		}
		return ctx.Task(call, rest[0])
	}
	return "", usagef("no command %q", command)
}

// taskAdd is `kb task add`: a new card, signed, in the backlog, for the current folder's project unless asked.
func taskAdd(call context.Context, args []string, ctx kbmcp.Context) (string, error) {
	var title, folder, assignee, agent string
	var machine, fromStdin bool
	var refs []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "-" {
			fromStdin = true
			continue
		}
		if arg == "--machine" {
			machine = true
			continue
		}
		if arg == "-h" || arg == "--help" {
			return "", errHelp
		}
		name, value, joined := strings.Cut(arg, "=")
		target := map[string]*string{"--title": &title, "--project": &folder, "--assignee": &assignee,
			"--agent": &agent, "--ref": nil}
		slot, known := target[name]
		if !known {
			if strings.HasPrefix(arg, "-") {
				return "", usagef("no option %s", name)
			}
			return "", usagef("takes no words: %q; give the description on stdin with -", arg)
		}
		if !joined {
			if i+1 == len(args) {
				return "", usagef("%s needs a value", name)
			}
			i++
			value = args[i]
		}
		if value == "" { // --project= would otherwise mean the current folder's
			return "", usagef("%s needs a value", name)
		}
		if !utf8.ValidString(value) { // JSON would write U+FFFD for it, another value than the one given
			return "", usagef("%s isn't UTF-8", name)
		}
		if slot == nil {
			refs = append(refs, value)
		} else {
			*slot = value
		}
	}
	title = strings.TrimSpace(title)
	switch {
	case title == "":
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
	project := notes.Machine
	if !machine {
		if folder != "" {
			path := folder
			if !filepath.IsAbs(path) {
				path = filepath.Join(ctx.Cwd, path)
			}
			if info, err := os.Stat(path); err != nil || !info.IsDir() {
				return "", usagef("--project %s: no such folder", folder)
			}
		}
		var err error
		if project, err = ctx.Project(call, folder); err != nil {
			return "", err
		}
	}
	signature, err := ctx.Sign(call, agent)
	if err != nil {
		return "", err
	}
	store, err := ctx.Store(call)
	if err != nil {
		return "", err
	}
	// kb doctor --fix makes it, before an agent's sandbox can grant it; this makes it only outside a sandbox.
	_ = store.Make()
	card := tasks.Card{Title: title, Project: project, Agent: signature, Refs: refs, Status: tasks.Lanes[0],
		Description: description}
	if assignee = strings.TrimSpace(assignee); assignee != "" {
		card.Assignee = &assignee
	}
	card, err = store.Add(card, now(ctx))
	if err != nil {
		return "", err
	}
	return card.ID + " " + filepath.Join(store.Dir, card.ID, "card.md") + "\n", nil
}

// taskComment is `kb task comment`: text at the card's end, signed as a note is and as long as one at most.
func taskComment(call context.Context, args []string, ctx kbmcp.Context) error {
	var agent string
	words, help, err := options(args, map[string]*string{"--agent": &agent}, nil)
	if help {
		return errHelp
	}
	if err == nil && len(words) != 2 {
		err = errors.New(`takes a card's id and the text, or - to read it from stdin`)
	}
	if err != nil {
		return usageError{err}
	}
	text := words[1]
	if text == "-" {
		data, err := io.ReadAll(ctx.Stdin)
		if err != nil {
			return err
		}
		text = string(data)
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return usagef("the comment is empty; give the text as an argument, or - to read it from stdin")
	}
	if n := utf8.RuneCountInString(text); n > maxText {
		return usagef("the comment is %d characters; keep it to %d characters", n, maxText)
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
	if !filepath.IsAbs(path) {
		path = filepath.Join(ctx.Cwd, path)
	}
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
