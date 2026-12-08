package panel

import (
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/irodion/agent-fabric/go/internal/waiting"
	"github.com/irodion/agent-fabric/go/internal/workspace"
)

// Waited is what the /waiting page shows: every workspace's waiting list (docs/design.md §4.8), as read now.
type Waited struct {
	Now     time.Time
	Parts   []waiting.Part
	Problem string // why the workspaces can't be listed
}

// waitingPage is the list, each item's text plain and escaped: a pull request's title or a pause's reason is someone
// else's. It loads no script, so the panel's live reload, which follows state.db, never asks GitHub again.
var waitingPage = template.Must(template.New("waiting").Funcs(template.FuncMap{
	"age": waiting.Age, "web": func(clear string) bool { return strings.HasPrefix(clear, "https://") },
}).Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Waiting on you, kb panel</title><link rel="stylesheet" href="/panel.css"></head>
<body><main id="waiting"><nav><a href="/">Sessions</a> <a href="/tasks">Tasks</a></nav>
<h1>Waiting on you</h1><p class="sub">Read as this page opened; reload it to read again.</p>
{{with .Problem}}<p class="problem">Can't list the workspaces: {{.}}</p>{{end}}
{{- range .Parts}}<section><h2>{{.Title}} <span class="count">{{if and .Problem (not .Items)}}?{{else}}{{len .Items}}{{end}}</span></h2>
{{- with .Problem}}<p class="none">Not read: {{.}}</p>{{end}}
{{- range .Items}}<div class="item"><span class="mark loop"></span><div><div><b>{{.What}}</b> <span class="sub">
{{- if .Workspace}}{{.Workspace}}, {{end}}waiting {{age $.Now .Since}}</span></div>
{{- with .Detail}}<div class="text">{{.}}</div>{{end}}
{{- if web .Clear}}<a href="{{.Clear}}">{{.Clear}}</a>{{else}}<code>{{.Clear}}</code>{{end}}</div></div>
{{- else}}{{if not .Problem}}<p class="none">None.</p>{{end}}{{end}}</section>
{{- end}}
</main></body></html>
`))

// showWaiting serves /waiting: the list over every workspace, read on each request.
func showWaiting(store Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		now := time.Now
		if store.Now != nil {
			now = store.Now
		}
		view := Waited{Now: now()}
		spaces, err := workspace.Every(store.Env)
		if err != nil {
			view.Problem = err.Error() + "; kb doctor says why"
		}
		view.Parts = waiting.List(r.Context(), waiting.Sources{
			Env: store.Env, Workspaces: spaces, Now: store.Now, GH: store.GH, ShipFlow: store.ShipFlow,
		})
		if err != nil { // the parts read workspace by workspace read none: not "none waiting"
			for i, part := range view.Parts {
				if part.Title != waiting.GreenPullRequests {
					view.Parts[i] = waiting.Part{Title: part.Title, Problem: "the workspaces can't be listed"}
				}
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		render(w, waitingPage, view)
	}
}
