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
	gh := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(gh, []byte("#!/bin/sh\ncat <<'EOF'\n["+strings.Join(prs, ",")+"]\nEOF\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	store := panel.Store{Path: filepath.Join(home, "state.db"), Env: paths.Env{"HOME": home}, GH: gh}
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
	page := string(raw)

	for _, want := range []string{"only the first 100 GitHub found are shown", "<b>me/web#0</b>", "<b>me/web#99</b>",
		`<span class="count">100</span>`} {
		if !strings.Contains(page, want) {
			t.Errorf("no %q in\n%s", want, page)
		}
	}
}

func TestTheWaitingPageWithAConfigItCantReadSaysEachWorkspacePartWasntRead(t *testing.T) {
	home := t.TempDir()
	config := filepath.Join(home, ".config/agent-fabric/config.toml")
	if err := os.MkdirAll(filepath.Dir(config), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("[[workspace]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := panel.Store{Path: filepath.Join(home, "state.db"), Env: paths.Env{"HOME": home}}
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
	page := string(raw)

	if strings.Contains(page, "None.") || strings.Count(page, "Not read: the workspaces can&#39;t be listed") != 4 {
		t.Fatalf("%s", page)
	}
}

func TestTheWaitingPageListsEachPartWithItsAgeAndWhatClearsItEscaped(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	home := t.TempDir()
	digest := filepath.Join(home, ".local/share/agent-fabric/quarantine/raw/sessions/me/2026/11/x.md")
	if err := os.MkdirAll(filepath.Dir(digest), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(digest, []byte("flagged"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(digest, now.Add(-72*time.Hour), now.Add(-72*time.Hour)); err != nil {
		t.Fatal(err)
	}
	gh := filepath.Join(t.TempDir(), "gh")
	body := `[{"url": "https://github.com/me/web/pull/202", "title": "Deploy <script>now</script>",
	  "createdAt": "2026-11-13T08:48:05Z", "number": 202, "repository": {"nameWithOwner": "me/web"}}]`
	if err := os.WriteFile(gh, []byte("#!/bin/sh\ncat <<'EOF'\n"+body+"\nEOF\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	store := panel.Store{
		Path: filepath.Join(home, "state.db"), Env: paths.Env{"HOME": home}, GH: gh,
		Now: func() time.Time { return now },
	}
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
	page := string(raw)

	if response.StatusCode != 200 {
		t.Fatalf("%d %s", response.StatusCode, page)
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
