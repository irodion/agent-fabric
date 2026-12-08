package panel

import (
	"cmp"
	"regexp"
	"slices"
	"strings"

	"github.com/irodion/agent-fabric/go/internal/tasks"
)

// Group is a lane's cards of one project, under its name (docs/design.md §4.12).
type Group struct {
	Name string // as the list shows it: the project's last part, or all of it where two would read the same
	Rows []Row
}

// Row is a card in the list. A title that starts `[label] KEY: ` shows in three parts; the card keeps it whole.
type Row struct {
	tasks.Entry
	Label string // the title's `[label]`, "" for none
	Look  string // the label's icon and colour: one of looks, else "other"
	Title string // the title without its label and key
	Rest  string // the key and the assignee, those there are
}

// looks are the labels the list has an icon and a colour for, which tasks.html and tasks.css name by these words.
var looks = []string{"fix", "visibility", "feature", "spike", "deps", "hygiene", "docs"}

// unreadable heads the cards kb can't read or refuses, which name no project.
const unreadable = "Not readable"

var titleParts = regexp.MustCompile(`(?s)^\[([^\]\s\p{Z}\p{C}]{1,24})\] +(?:([A-Z][A-Z0-9]{0,7}-[0-9]{1,6}): +)?(\S.*)$`)

// split is a title's label, key and the rest of it: a title that is only a label or a key is all title, and a key
// counts only after a label, as a title may start `UTF-8: ` for its own reasons. After a label the shape alone
// decides, so `[fix] UTF-8: x` shows `UTF-8` as its key; the card's page has the title whole.
func split(title string) (label, key, rest string) {
	if parts := titleParts.FindStringSubmatch(title); parts != nil {
		return parts[1], parts[2], parts[3]
	}
	return "", "", title
}

func row(entry tasks.Entry) Row {
	if entry.Card == nil {
		return Row{Entry: entry}
	}
	label, key, title := split(entry.Card.Title)
	shown := Row{Entry: entry, Label: label, Look: "other", Title: title, Rest: key}
	if look := strings.ToLower(label); slices.Contains(looks, look) {
		shown.Look = look
	}
	if entry.Card.Assignee != nil {
		if who := strings.TrimSpace(*entry.Card.Assignee); who != "" {
			shown.Rest = strings.TrimPrefix(key+", "+who, ", ")
		}
	}
	return shown
}

// groups are a lane's cards by project, the projects in the order of their last parts (then of all of it, so a
// heading shown whole keeps its place) and each one's cards as the store lists them; the cards kb can't read come
// last, under a heading of their own. `all` are the workspace's cards, which say where two projects' names would read
// the same, case aside, so a project's heading is the same in every lane.
func groups(entries, all []tasks.Entry) []Group {
	rows := map[string][]Row{}
	var projects []string
	var broken []Row
	for _, entry := range entries {
		if entry.Card == nil {
			broken = append(broken, row(entry))
			continue
		}
		project := entry.Card.Project
		if _, ok := rows[project]; !ok {
			projects = append(projects, project)
		}
		rows[project] = append(rows[project], row(entry))
	}
	last := func(project string) string { return project[strings.LastIndex(project, "/")+1:] }
	short := func(project string) string { return strings.ToLower(last(project)) }
	named, seen := map[string]int{}, map[string]bool{}
	for _, entry := range all {
		if entry.Card != nil && !seen[entry.Card.Project] {
			seen[entry.Card.Project] = true
			named[short(entry.Card.Project)]++
		}
	}
	slices.SortFunc(projects, func(a, b string) int {
		return cmp.Or(cmp.Compare(short(a), short(b)), cmp.Compare(a, b))
	})
	found := make([]Group, 0, len(projects)+1)
	for _, project := range projects {
		name := last(project)
		if named[short(project)] > 1 || strings.TrimSpace(name) == "" {
			name = project
			if strings.TrimSpace(name) == "" {
				name = "(no name)"
			}
		}
		found = append(found, Group{Name: name, Rows: rows[project]})
	}
	if len(broken) > 0 {
		found = append(found, Group{Name: unreadable, Rows: broken})
	}
	return found
}
