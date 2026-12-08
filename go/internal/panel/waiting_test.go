// Seam: the panel's /waiting page over HTTP, through panel.Handler, on a home with something waiting and a stand-in
// gh (docs/design.md §4.8).
package panel_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/irodion/agent-fabric/go/internal/panel"
	"github.com/irodion/agent-fabric/go/internal/paths"
)

func TestTheWaitingPageShowsAPartsItemsBesideWhatOfItWasntRead(t *testing.T) {
	home := t.TempDir()
	var prs []string
	for i := range 100 { // as many as the search asks for, so there may be more
		prs = append(prs, fmt.Sprintf(`{"url": "https://github.com/me/web/pull/%d", "title": "PR %d", `+
			`"createdAt": "2026-11-13T08:48:05Z", "number": %d, "repository": {"nameWithOwner": "me/web"}}`, i, i, i))
	}
	gh := stub(t, "gh", "["+strings.Join(prs, ",")+"]")
	_, page := waitingPage(t, panel.Store{Path: filepath.Join(home, "state.db"), Env: paths.Env{"HOME": home}, GH: gh})

	for _, want := range []string{"only the first 100 GitHub found are shown", "<b>me/web#0</b>", "<b>me/web#99</b>",
		`<span class="count">100</span>`} {
		if !strings.Contains(page, want) {
			t.Errorf("no %q in\n%s", want, page)
		}
	}
}

func TestTheWaitingPageWithAConfigItCantReadSaysEachWorkspacePartWasntRead(t *testing.T) {
	home := t.TempDir()
	put(t, filepath.Join(home, ".config/agent-fabric/config.toml"), "[[workspace]\n", time.Time{})
	_, page := waitingPage(t, panel.Store{Path: filepath.Join(home, "state.db"), Env: paths.Env{"HOME": home}})

	if strings.Contains(page, "None.") || strings.Count(page, "Not read: the workspaces can&#39;t be listed") != 4 {
		t.Fatalf("%s", page)
	}
}

func TestTheWaitingPageListsEachPartWithItsAgeAndWhatClearsItEscaped(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	home := t.TempDir()
	put(t, filepath.Join(home, ".local/share/agent-fabric/quarantine/raw/sessions/me/2026/11/x.md"), "flagged",
		now.Add(-72*time.Hour))
	gh := stub(t, "gh", `[{"url": "https://github.com/me/web/pull/202", "title": "Deploy <script>now</script>",
	  "createdAt": "2026-11-13T08:48:05Z", "number": 202, "repository": {"nameWithOwner": "me/web"}}]`)
	status, page := waitingPage(t, panel.Store{
		Path: filepath.Join(home, "state.db"), Env: paths.Env{"HOME": home}, GH: gh,
		Now: func() time.Time { return now },
	})

	if status != 200 {
		t.Fatalf("%d %s", status, page)
	}
	for _, want := range []string{
		"<h2>Ingest branches to review", "<h2>Quarantined digests", "<h2>Green pull requests you haven&#39;t reviewed",
		"<h2>Paused flows", "<h2>Status notes open over 14 days",
		"<b>raw/sessions/me/2026/11/x.md</b>", "waiting 3 days",
		"<code>rm ~/.local/share/agent-fabric/quarantine/raw/sessions/me/2026/11/x.md</code>",
		"<b>me/web#202</b>", "waiting 25 days", "Deploy &lt;script&gt;now&lt;/script&gt;",
		`<a href="https://github.com/me/web/pull/202">https://github.com/me/web/pull/202</a>`,
		"Not read: ship-flow isn&#39;t installed",
		`href="/tasks"`, `href="/"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("no %q in\n%s", want, page)
		}
	}
	if strings.Contains(page, "panel.js") { // its live reload would ask GitHub on each change of state.db
		t.Errorf("the page loads the panel's script:\n%s", page)
	}
}

// waitingPage is /waiting as the panel serves it over this store, to a host it serves.
func waitingPage(t *testing.T, store panel.Store) (int, string) {
	t.Helper()
	server := httptest.NewServer(panel.Handler(store, map[string]bool{"panel.test": true}, make(chan struct{})))
	defer server.Close()
	request, _ := http.NewRequest("GET", server.URL+"/waiting", nil)
	request.Host = "panel.test"
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(raw)
}

// stub is a stand-in program that prints this text.
func stub(t *testing.T, name, out string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	put(t, path, "#!/bin/sh\ncat <<'EOF'\n"+out+"\nEOF\n", time.Time{})
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// put writes a file and its folders, modified at a time given, else now.
func put(t *testing.T, path, text string, modified time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	if !modified.IsZero() {
		if err := os.Chtimes(path, modified, modified); err != nil {
			t.Fatal(err)
		}
	}
}
