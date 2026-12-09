package notify

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/irodion/agent-fabric/go/internal/paths"
	"github.com/irodion/agent-fabric/go/internal/tasks"
	"github.com/irodion/agent-fabric/go/internal/workspace"
)

// Settle is how long a lane change waits before it's posted, to coalesce a burst of moves: each post goes only where
// the card is still in the lane it names, so a burst through several lanes posts its last move alone, though one
// that comes back to a lane it passed posts each move into it (docs/design.md §4.12).
const Settle = 3 * time.Second

// Deliver posts a lane change after settle, where `[notify]` is set and the card is still in the event's lane, with
// the card's own project. A failure, `[notify]` set wrong included, is one line in `notify.log` in kb's data folder,
// which names neither the secret nor the address's path or query, though a network error can name its host; nothing
// is retried.
func Deliver(env paths.Env, store tasks.Store, event Event, settle time.Duration) {
	settings, err := ReadSettings(env)
	if err != nil {
		record(env, event, err)
		return
	}
	if settings == (Settings{}) {
		return
	}
	time.Sleep(settle)
	entry, err := store.Get(event.Card)
	if err != nil || entry.Card == nil || entry.Lane() != event.To {
		return // moved on, whose own post says where it went, or gone, or one kb can't read
	}
	event.Workspace = workspaceOf(env, store)
	event.Project = ""
	if projectID(entry.Card.Project) {
		event.Project = entry.Card.Project
	}
	if !agentName(event.Actor) {
		event.Actor = ""
	}
	if err := Send(context.Background(), settings, event, time.Now()); err != nil {
		record(env, event, err)
	}
}

// projectID is a card's project as kb names one, a remote's address, a folder or `machine`, and not text an agent
// wrote to be read: no space and not long.
func projectID(project string) bool {
	return project != "" && len(project) <= 300 && !strings.ContainsRune(project, ' ') && plain(project, 300)
}

// agentName is a signature's name, not a message an agent wrote into its --agent.
func agentName(name string) bool { return plain(name, 64) }

// plain is text of at most `most` characters, each one that shows rather than acts, as a bidi override does.
func plain(text string, most int) bool {
	return utf8.ValidString(text) && utf8.RuneCountInString(text) <= most &&
		!strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsPrint(r) })
}

// workspaceOf names the store's workspace as kb's config does, "default" or its root, "" where none holds it.
func workspaceOf(env paths.Env, store tasks.Store) string {
	every, _ := workspace.Every(env)
	for _, space := range every {
		if dir, err := space.Tasks(env); err == nil && dir == store.Dir {
			if space.Root == "" {
				return "default"
			}
			return space.Root
		}
	}
	return ""
}

// record adds a failure's line to the log, as best it can: a sandbox may not let it write there.
func record(env paths.Env, event Event, failure error) {
	data, err := paths.Data(env)
	if err != nil {
		return
	}
	file, err := os.OpenFile(paths.Join(data, "notify.log"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	from := "new"
	if event.From != nil {
		from = *event.From
	}
	reason := strings.ReplaceAll(failure.Error(), "\n", " ")
	fmt.Fprintf(file, "%s\t%s\t%s->%s\tnot sent: %s\n", time.Now().UTC().Format(time.RFC3339), event.Card, from,
		event.To, reason)
}
