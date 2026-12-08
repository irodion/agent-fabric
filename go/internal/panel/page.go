package panel

import (
	"embed"
	"fmt"
	"html/template"
	"io"
	"os"
	"time"

	"github.com/irodion/agent-fabric/go/internal/tasks"
)

//go:embed assets/panel.css assets/panel.js assets/tasks.css
var assets embed.FS

//go:embed tasks.html
var boardHTML string

// boardTemplate is the board, design C (docs/design.md §4.12). A card's text is the agent's: plain text, escaped.
var boardTemplate = template.Must(template.New("board").Funcs(template.FuncMap{
	"ago": ago, "link": link, "fileLink": fileLink, "inline": inline, "lanes": func() []string { return tasks.Lanes },
	"laneLabel": func(lane string) string { return laneLabels[lane] }, "maxComment": func() int { return tasks.MaxComment },
}).Parse(boardHTML))

// render writes a page; a failure halfway is the connection's, so it's only told.
func render(w io.Writer, layout *template.Template, data any) {
	if err := layout.Execute(w, data); err != nil {
		fmt.Fprintf(os.Stderr, "kb panel: %v\n", err)
	}
}

// page is layout C1 (docs/design.md §4.8). Everything on it is plain text, escaped: a session's text is the agent's.
var page = template.Must(template.New("page").Funcs(template.FuncMap{"ago": ago, "pair": pair}).Parse(`
{{- define "dismiss"}}<form method="post" action="/loops/{{.Item.ID}}/dismiss"><input type="hidden" name="s" value="{{.View.Selected.ID}}"><button>Dismiss</button></form>{{end -}}
{{- define "cards"}}{{range .Cards}}<a class="has-card" href="{{.Link}}">Card {{.ID}}, in {{.Lane}}</a>{{end}}{{end -}}
{{- define "loop"}}{{with .Item}}<div class="item"><span class="mark {{if eq .Rule "claimed-success"}}risk{{else}}loop{{end}}"></span>
<div><div><b>L{{.ID}}</b> <span class="rule {{if eq .Rule "claimed-success"}}risk{{else}}loop{{end}}">{{.Rule}}</span></div><code>{{.Detail}}</code>{{template "cards" .}}</div>
{{template "dismiss" $}}</div>{{end}}{{end -}}
<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>kb panel</title><link rel="stylesheet" href="/panel.css"><script src="/panel.js" defer></script></head>
<body><div id="panel" data-version="{{.Version}}">
<section id="feed" aria-label="Feed"><h2>Feed, newest first</h2><div class="strip">
{{- range .Feed}}<a class="card" href="/?s={{.Session}}"><span class="sub">{{ago $.Now .At}}</span>
{{- if .TurnEnd}}<span class="what"><span class="mark turn"></span> Turn end</span><span class="text">{{.Goal}}</span>{{if .Tests}}<span class="text mono">{{.Tests}}</span>{{end}}
{{- else}}<span class="what"><span class="mark {{if .Loop}}loop{{else}}risk{{end}}"></span> {{if .Loop}}<b>L{{.Loop}}</b> {{end}}<span class="rule {{if .Loop}}loop{{else}}risk{{end}}">{{.Rule}}</span></span><code class="text">{{.Detail}}</code>{{end}}
<span class="sub">{{.Project}}, {{.Agent}}</span></a>
{{- else}}<p class="none">Nothing yet: turn ends and flags show here as fabricd reads the agents' sessions.</p>{{end}}
</div></section>
<div class="body">
<nav id="sessions" aria-label="Sessions">
<a id="to-tasks" href="/tasks">Tasks</a> <a id="to-waiting" href="/waiting">Waiting on you</a>
<section id="live"><h2>Live</h2>{{range .Live}}{{template "session" (pair $ .)}}{{else}}<p class="none">No live session.</p>{{end}}</section>
<section id="finished"><h2>Finished today</h2>{{range .Finished}}{{template "session" (pair $ .)}}{{else}}<p class="none">None.</p>{{end}}</section>
</nav>
{{with .Selected}}<main id="detail" data-session="{{.ID}}">
<header id="session"><span class="mark {{if .Live}}live{{else}}idle{{end}}"></span><b>{{.Project}}</b><span>{{.Agent}}</span>
<span class="muted">started {{ago $.Now .Started}}, turn ends: {{.Turns}}</span><span class="mono muted">{{.ID}}</span></header>
<div class="panes"><div class="pane">
<section id="own"><h3>Open loops</h3>{{range $.Own}}{{template "loop" (pair $ .)}}{{else}}<p class="none">None from this session.</p>{{end}}</section>
<section id="carried"><h3>From other sessions in this project</h3>{{range $.Carried}}<div class="item"><span class="mark carried"></span>
<div><div><b>L{{.ID}}</b> <span class="rule carried">{{.Rule}}</span></div><code>{{.Detail}}</code>{{template "cards" .}}<div class="sub">from {{.Agent}}, {{ago $.Now .Opened}}</div></div>
{{template "dismiss" (pair $ .)}}</div>{{else}}<p class="none">None in this project.</p>{{end}}</section>
<section id="flags"><h3>Flags</h3>{{range $.Flags}}<div class="item"><span class="mark risk"></span>
<div><div><span class="rule risk">{{.Rule}}</span></div><code>{{.Detail}}</code><div class="sub">#{{.Ordinal}}, {{ago $.Now .At}}</div></div><span></span></div>{{else}}<p class="none">None.</p>{{end}}</section>
</div>
<div class="pane"><section id="draft"><h3>Draft</h3>{{with $.Draft}}<dl><dt>Goal</dt><dd id="goal">{{.Goal}}</dd>
<dt>Tests</dt><dd id="tests">{{if .Tests}}{{.Tests}}{{else}}no test run{{end}}</dd><dt>At</dt><dd>the turn end {{ago $.Now .At}}</dd></dl>
{{range .Sections}}<details{{if ne .Title "Front matter"}} open{{end}}><summary>{{.Title}}</summary><pre>{{.Text}}</pre></details>{{end}}
{{else}}<p class="none">No draft yet: one comes at the session's next turn end while it's live.</p>{{end}}</section></div>
</div></main>{{else}}<main id="detail"><p class="none">No session to show: pick one on the left once fabricd lists one.</p></main>{{end}}
</div></div></body></html>
{{define "session"}}{{with .Item}}<a href="/?s={{.ID}}"{{if and $.View.Selected (eq $.View.Selected.ID .ID)}} aria-current="page"{{end}}>
<span class="name"><span class="mark {{if .Live}}live{{else}}idle{{end}}"></span><b>{{.Project}}</b><span class="count">{{index $.View.Counts .ID}}</span></span>
<span class="sub">{{.Agent}}, {{if .Live}}started {{ago $.View.Now .Started}}{{else}}ended {{ago $.View.Now .Last}}{{end}}</span><span class="sub mono">{{.ID}}</span></a>{{end}}{{end}}
`))

// pair hands a session's row, or a loop's dismiss form, the view it's in: the form returns to the session shown.
func pair(view View, item any) map[string]any {
	return map[string]any{"View": view, "Item": item}
}

// ago says how long before `now` a time was, roughly.
func ago(now, at time.Time) string {
	switch gone := now.Sub(at); {
	case at.IsZero():
		return "at an unknown time"
	case gone < time.Minute:
		return "just now"
	case gone < time.Hour:
		return fmt.Sprintf("%d min ago", int(gone.Minutes()))
	case gone < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(gone.Hours()))
	default:
		return fmt.Sprintf("%d days ago", int(gone.Hours()/24))
	}
}
