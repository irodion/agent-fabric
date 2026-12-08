package panel

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/irodion/agent-fabric/go/internal/tasks"
)

func TestSplitTakesALabelAndAKeyOffATitleOnlyWhereTitleIsLeft(t *testing.T) {
	// A no-break space and a bidi override, by number so the source shows them.
	nbsp, bidi := "[two"+string(rune(0xa0))+"words] title", "[fi"+string(rune(0x202e))+"x] title"
	for _, c := range [][4]string{
		{"[fix] AB-2: Retry the upload", "fix", "AB-2", "Retry the upload"},
		{"[fix] Upload Queue: a retry never ends", "fix", "", "Upload Queue: a retry never ends"},
		{"[spike] C-3: Spike: where a retry is counted", "spike", "C-3", "Spike: where a retry is counted"},
		{nbsp, "", "", nbsp},
		{bidi, "", "", bidi},
		{"[fix] UTF-8: reject invalid bytes", "fix", "UTF-8", "reject invalid bytes"},
		{"AB-1: Sort the queue", "", "", "AB-1: Sort the queue"},
		{"UTF-8: reject invalid bytes", "", "", "UTF-8: reject invalid bytes"},
		{"Flaky parser test", "", "", "Flaky parser test"},
		{"[fix]", "", "", "[fix]"},
		{"[fix] ", "", "", "[fix] "},
		{"AB-2: ", "", "", "AB-2: "},
		{"[two words] title", "", "", "[two words] title"},
		{"[fix] two\nlines", "fix", "", "two\nlines"},
	} {
		label, key, rest := split(c[0])
		if got := [3]string{label, key, rest}; got != [3]string{c[1], c[2], c[3]} {
			t.Errorf("split(%q) = %q, want %q", c[0], got, c[1:])
		}
	}
}

func TestEachLookHasItsIconAndItsColour(t *testing.T) {
	css, err := assets.ReadFile("assets/tasks.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, look := range append(slices.Clone(looks), "other") {
		if !strings.Contains(boardHTML, `<symbol id="i-`+look+`"`) {
			t.Errorf("tasks.html has no symbol i-%s", look)
		}
		if !regexp.MustCompile(`\.l-` + look + `[^{}]*\{ --tile:`).Match(css) {
			t.Errorf("tasks.css has no tile colour for .l-%s", look)
		}
	}
}

func TestGroupsAreByProjectInNameOrderWithUnreadableCardsLast(t *testing.T) {
	codex, blank := "Codex", " "
	card := func(id, project, title string, who *string) tasks.Entry {
		return tasks.Entry{ID: id, Card: &tasks.Card{ID: id, Project: project, Title: title, Assignee: who}}
	}
	lane := []tasks.Entry{
		card("t000001", "machine", "[Fix] No key", nil),
		card("t000002", "github.com/me/proj", "[made-up] P-1: First", &codex),
		{ID: "t000003", Problem: "unreadable: x"},
		card("t000005", "github.com/me/app", "[docs] A-7: Readme", nil),
		card("t000006", "github.com/me/proj", "Second", nil),
		card("t000007", "github.com/me/Tool", "Seventh", &blank),
		card("t000008", " ", "Eighth", nil),
	}
	// The other proj and the other tool have their cards in another lane, and each still shows whole, in the place
	// its last part gives it.
	found := groups(lane, append(slices.Clone(lane),
		card("t000004", "github.com/you/proj", "Plain", &codex), card("t000009", "github.com/you/tool", "Plain", nil)))
	type flat struct{ group, id, label, look, title, rest string }
	var got []flat
	for _, group := range found {
		for _, r := range group.Rows {
			got = append(got, flat{group.Name, r.ID, r.Label, r.Look, r.Title, r.Rest})
		}
	}
	want := []flat{
		{"(no name)", "t000008", "", "other", "Eighth", ""},
		{"app", "t000005", "docs", "docs", "Readme", "A-7"},
		{"machine", "t000001", "Fix", "fix", "No key", ""},
		{"github.com/me/proj", "t000002", "made-up", "other", "First", "P-1, Codex"},
		{"github.com/me/proj", "t000006", "", "other", "Second", ""},
		{"github.com/me/Tool", "t000007", "", "other", "Seventh", ""},
		{unreadable, "t000003", "", "", "", ""},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d rows, want %d: %q", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d = %q, want %q", i, got[i], want[i])
		}
	}
}
