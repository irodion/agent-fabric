package panel

import "html/template"

var page = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>kb panel</title></head><body>
<section id="feed"><h2>Feed</h2>{{range .Feed}}<a href="?s={{.Session}}">{{if .TurnEnd}}Turn end {{.Goal}} {{.Tests}}{{else}}{{if .Loop}}L{{.Loop}} {{end}}{{.Rule}} {{.Detail}}{{end}} {{.Project}} {{.Agent}}</a>{{end}}</section>
<nav id="sessions">
<section id="live"><h2>Live</h2>{{range .Live}}<a href="?s={{.ID}}">{{.Project}} {{.Agent}} {{.ID}}</a>{{end}}</section>
<section id="finished"><h2>Finished</h2>{{range .Finished}}<a href="?s={{.ID}}">{{.Project}} {{.Agent}} {{.ID}}</a>{{end}}</section>
</nav>
{{with .Selected}}<main id="detail">
<header id="session">{{.Project}} {{.Agent}} {{.ID}}</header>
<section id="own"><h3>Open loops</h3>{{range $.Own}}<div>L{{.ID}} {{.Rule}} {{.Detail}}</div>{{end}}</section>
<section id="carried"><h3>Carried over</h3>{{range $.Carried}}<div>L{{.ID}} {{.Rule}} {{.Detail}} from {{.Agent}}</div>{{end}}</section>
<section id="flags"><h3>Flags</h3>{{range $.Flags}}<div>{{.Rule}} {{.Detail}} #{{.Ordinal}}</div>{{end}}</section>
<section id="draft"><h3>Draft</h3>{{with $.Draft}}<dl><dt>Goal</dt><dd id="goal">{{.Goal}}</dd>
<dt>Tests</dt><dd id="tests">{{if .Tests}}{{.Tests}}{{else}}no test run{{end}}</dd></dl>
{{range .Sections}}<details{{if ne .Title "Front matter"}} open{{end}}><summary>{{.Title}}</summary><pre>{{.Text}}</pre></details>{{end}}
{{else}}<p>No draft yet: one comes at the session's first turn end.</p>{{end}}</section>
</main>{{end}}
</body></html>
`))
