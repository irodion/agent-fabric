package notify

import (
	"encoding/json"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/irodion/agent-fabric/go/internal/paths"
	"github.com/irodion/agent-fabric/go/internal/tasks"
)

// Start hands a lane change to a kb-go of its own, `kb-go notify <tasks folder> <event>`, in a session of its own,
// which Delivers it after Settle: a command that writes a card ends at once, so it can't wait for the post itself,
// and a webhook down or slow never holds it up. Where the child can't start, nothing is sent.
func Start(env paths.Env, store tasks.Store, event Event) {
	self, err := os.Executable()
	if err != nil {
		return
	}
	body, err := json.Marshal(event)
	if err != nil {
		return
	}
	child := exec.Command(self, "notify", store.Dir, string(body))
	for key, value := range env {
		child.Env = append(child.Env, key+"="+value)
	}
	// Its stdin, stdout and stderr are /dev/null, so a caller reading the command's output to its end doesn't wait
	// for the post too, and its own session keeps the terminal's signals from it.
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if child.Start() == nil {
		_ = child.Process.Release()
	}
}

// Main is `kb-go notify`'s: the event Start handed over, read back and delivered. Any process can run it with any
// event, so it signs only one kb's own writers could have sent: a lane change between lanes' names, by an actor kb
// would sign, never the board, which only the panel's own goroutine names, at a UTC time, about a card in a
// workspace's own tasks folder.
func Main(env paths.Env, dir, event string) {
	var parsed Event
	store := tasks.Store{Dir: dir}
	if json.Unmarshal([]byte(event), &parsed) != nil || !written(parsed) || workspaceOf(env, store) == "" {
		return
	}
	Deliver(env, store, parsed, Settle)
}

// written is an event kb task add or move could have given: a new card in the backlog, or a move into another lane
// from a lane's name.
func written(event Event) bool {
	at, err := time.Parse(time.RFC3339, event.Time)
	switch {
	case event.Event != "task.lane", strings.EqualFold(strings.TrimSpace(event.Actor), "panel"),
		err != nil, at.UTC().Format(time.RFC3339) != event.Time, !slices.Contains(tasks.Lanes, event.To):
		return false
	case event.From == nil:
		return event.To == tasks.Lanes[0]
	}
	lanes := append(slices.Clone(tasks.Lanes), tasks.Unsorted)
	return slices.Contains(lanes, *event.From) && *event.From != event.To
}
