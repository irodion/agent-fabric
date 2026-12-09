package notify

import (
	"encoding/json"
	"os"
	"os/exec"
	"syscall"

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

// Main is `kb-go notify`'s: the event Start handed over, read back and delivered.
func Main(env paths.Env, dir, event string) {
	var parsed Event
	if json.Unmarshal([]byte(event), &parsed) != nil {
		return
	}
	Deliver(env, tasks.Store{Dir: dir}, parsed, Settle)
}
