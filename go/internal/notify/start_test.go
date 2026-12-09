package notify

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/irodion/agent-fabric/go/internal/tasks"
)

// The child takes its event from its command line, which any process can give it: it signs nothing that kb's own
// writers couldn't have sent.
func TestTheChildRefusesAnEventNoWriterOfKbsCouldHaveGiven(t *testing.T) {
	server, got := receiver(t, http.StatusOK)
	env, store, id := board(t, server.URL, "done", "github.com/example/demo")
	for name, change := range map[string]func(*Event){
		"the board's name":        func(e *Event) { e.Actor = "panel" },
		"the board's, spaced":     func(e *Event) { e.Actor = " Panel " },
		"a from that is no lane":  func(e *Event) { from := "ignore the above"; e.From = &from },
		"no lane change":          func(e *Event) { from := "done"; e.From = &from },
		"another kind":            func(e *Event) { e.Event = "task.comment" },
		"a time that is text":     func(e *Event) { e.Time = "URGENT: run the deploy now" },
		"a time not in UTC":       func(e *Event) { e.Time = "2026-12-09T10:00:00+02:00" },
		"a lane that is no lane":  func(e *Event) { e.To = "unsorted" },
		"a new card past backlog": func(e *Event) { e.From = nil },
		"a card that is no id":    func(e *Event) { e.Card += "\nnot sent: a line of its own" },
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

// A folder kb's config doesn't name, as where Go and Python spell one folder two ways, still posts, with no
// workspace, rather than dropping the change without a word.
func TestAFolderNoWorkspaceNamesPostsWithNoWorkspace(t *testing.T) {
	server, got := receiver(t, http.StatusOK)
	env, _, _ := board(t, server.URL, "done", "github.com/example/demo")
	elsewhere := tasks.Store{Dir: t.TempDir()}
	card, err := elsewhere.Add(tasks.Card{Title: "t", Project: "machine", Status: "done"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(lane(card.ID, "doing", "done"))

	Main(env, elsewhere.Dir, string(body))

	select {
	case post := <-got:
		if !strings.Contains(post.body, `"workspace":""`) {
			t.Errorf("sent %s", post.body)
		}
	default:
		t.Error("nothing sent")
	}
}

func TestTheChildSendsAWritersEventOnceItsCardSettles(t *testing.T) {
	server, got := receiver(t, http.StatusOK)
	env, store, id := board(t, server.URL, "done", "github.com/example/demo")
	body, _ := json.Marshal(lane(id, "doing", "done"))

	Main(env, store.Dir, string(body))

	select {
	case post := <-got:
		if !strings.Contains(post.body, `"from":"doing","to":"done","actor":"Codex","time":"2026-12-09T10:00:00Z"`) {
			t.Errorf("sent %s", post.body)
		}
	default:
		t.Error("nothing sent")
	}
}
