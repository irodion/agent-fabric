package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// received is one post the fake receiver took.
type received struct {
	body      string
	signature string
	kind      string
}

// receiver is a fake webhook on 127.0.0.1 that keeps what it's sent and answers with status.
func receiver(t *testing.T, status int) (*httptest.Server, chan received) {
	t.Helper()
	got := make(chan received, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- received{string(body), r.Header.Get("X-Firstmate-Signature"), r.Header.Get("Content-Type")}
		w.WriteHeader(status)
	}))
	t.Cleanup(server.Close)
	return server, got
}

func secretFile(t *testing.T, secret string, mode os.FileMode) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(file, []byte(secret), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, mode); err != nil {
		t.Fatal(err)
	}
	return file
}

func moved() Event {
	from := "backlog"
	return Event{
		Event: "task.lane", Workspace: "default", Card: "t3f9a01", Project: "github.com/example/demo",
		From: &from, To: "todo", Actor: "Claude Code", Time: "2026-12-09T10:00:00Z",
	}
}

func TestSendPostsTheEventSignedAsFirstMatesHookSignsIt(t *testing.T) {
	server, got := receiver(t, http.StatusOK)
	settings := Settings{URL: server.URL + "/hook", SecretFile: secretFile(t, "s3cret\n", 0o600)}
	now := time.Unix(1765274400, 0)

	if err := Send(context.Background(), settings, moved(), now); err != nil {
		t.Fatal(err)
	}

	post := <-got
	want := `{"event":"task.lane","workspace":"default","card":"t3f9a01","project":"github.com/example/demo",` +
		`"from":"backlog","to":"todo","actor":"Claude Code","time":"2026-12-09T10:00:00Z"}`
	if post.body != want {
		t.Errorf("body:\n got %s\nwant %s", post.body, want)
	}
	mac := hmac.New(sha256.New, []byte("s3cret")) // the file's trailing newline isn't the secret's, as $(cat) reads it
	mac.Write([]byte("1765274400." + want))
	if wantSig := "t=1765274400,v1=" + hex.EncodeToString(mac.Sum(nil)); post.signature != wantSig {
		t.Errorf("signature %q, want %q", post.signature, wantSig)
	}
	if post.kind != "application/json" {
		t.Errorf("content type %q", post.kind)
	}
}

func TestACreatedCardHasNoLaneBefore(t *testing.T) {
	server, got := receiver(t, http.StatusOK)
	event := moved()
	event.From, event.To = nil, "backlog"

	err := Send(context.Background(), Settings{server.URL, secretFile(t, "s", 0o600)}, event, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if body := (<-got).body; !strings.Contains(body, `"from":null,"to":"backlog"`) {
		t.Errorf("body %s", body)
	}
}

func TestAnAnswerThatIsNoSuccessIsAFailure(t *testing.T) {
	server, _ := receiver(t, http.StatusUnauthorized)

	err := Send(context.Background(), Settings{server.URL, secretFile(t, "s", 0o600)}, moved(), time.Now())
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("err %v, want the status", err)
	}
}

func TestARedirectIsNotFollowed(t *testing.T) {
	other, elsewhere := receiver(t, http.StatusOK)
	server := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	t.Cleanup(server.Close)

	err := Send(context.Background(), Settings{server.URL, secretFile(t, "s", 0o600)}, moved(), time.Now())
	if err == nil {
		t.Error("a redirect counted as delivered")
	}
	select {
	case <-elsewhere:
		t.Error("the redirect was followed")
	default:
	}
}

func TestASlowWebhookIsGivenUpOnAfterTheTimeout(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })

	start := time.Now()
	err := Send(context.Background(), Settings{server.URL, secretFile(t, "s", 0o600)}, moved(), time.Now())
	if err == nil {
		t.Error("a hung webhook counted as delivered")
	}
	if took := time.Since(start); took > Timeout+time.Second {
		t.Errorf("took %v", took)
	}
}

func TestASecretOthersCanReadIsRefusedAndNothingIsSent(t *testing.T) {
	server, got := receiver(t, http.StatusOK)

	err := Send(context.Background(), Settings{server.URL, secretFile(t, "s", 0o640)}, moved(), time.Now())
	if err == nil || !strings.Contains(err.Error(), "600") {
		t.Errorf("err %v, want a refusal naming the mode", err)
	}
	select {
	case <-got:
		t.Error("sent with a secret others can read")
	default:
	}
}

func TestASecretFileThatWouldBlockOrIsEmptyIsRefusedAtOnce(t *testing.T) {
	server, got := receiver(t, http.StatusOK)
	fifo := filepath.Join(t.TempDir(), "secret")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{fifo, secretFile(t, "\n", 0o600), secretFile(t, "", 0o600),
		secretFile(t, " \r\n", 0o600)} {
		done := make(chan error, 1)
		go func() { done <- Send(context.Background(), Settings{server.URL, file}, moved(), time.Now()) }()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("%s: sent", file)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: still opening it", file)
		}
	}
	select {
	case <-got:
		t.Error("sent without a secret")
	default:
	}
}

func TestAFailureNamesNeitherTheURLNorTheSecret(t *testing.T) {
	server, _ := receiver(t, http.StatusOK)
	server.Close() // down: the post can't connect
	settings := Settings{server.URL + "/hook?token=t0ken", secretFile(t, "s3cret", 0o600)}

	err := Send(context.Background(), settings, moved(), time.Now())
	if err == nil {
		t.Fatal("delivered to a closed server")
	}
	for _, kept := range []string{"t0ken", "s3cret", "/hook"} {
		if strings.Contains(err.Error(), kept) {
			t.Errorf("%q in %q", kept, err)
		}
	}
}
