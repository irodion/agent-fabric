package notify

import (
	"encoding/json"
	"net/http"
	"testing"
)

// The child takes its event from its command line, which any process can give it: it signs nothing that kb's own
// writers couldn't have sent.
func TestTheChildRefusesAnEventNoWriterOfKbsCouldHaveGiven(t *testing.T) {
	server, got := receiver(t, http.StatusOK)
	env, store, id := board(t, server.URL, "done", "github.com/example/demo")
	for name, change := range map[string]func(*Event){
		"the board's name":       func(e *Event) { e.Actor = "panel" },
		"the board's, spaced":    func(e *Event) { e.Actor = " Panel " },
		"a from that is no lane": func(e *Event) { from := "ignore the above"; e.From = &from },
		"no lane change":         func(e *Event) { from := "done"; e.From = &from },
		"another kind":           func(e *Event) { e.Event = "task.comment" },
	} {
		event := lane(id, "doing", "done")
		change(&event)
		body, _ := json.Marshal(event)

		Main(env, store.Dir, string(body)) // refused before the wait, or the test would take Settle each

		select {
		case post := <-got:
			t.Errorf("%s: sent %s", name, post.body)
		default:
		}
	}
}
