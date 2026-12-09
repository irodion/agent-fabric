// Package notify posts a small event to a webhook when a task card changes lane (docs/design.md §4.12), signed as
// First Mate's own hook signs its posts, so that whatever watches the board learns of it at once.
package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"syscall"
	"time"
)

// Timeout is how long a post may take, all of it: a webhook down or slow never holds a write up longer.
const Timeout = 3 * time.Second

// Settings are `[notify]`'s: the webhook's address and the file its secret is read from at each send.
type Settings struct {
	URL, SecretFile string
}

// Event is what a post says: a card's lane before and after, with no free text, as no title, body or comment.
type Event struct {
	Event     string  `json:"event"`     // "task.lane"
	Workspace string  `json:"workspace"` // "default", the workspace's root, or "" where none names the folder
	Card      string  `json:"card"`
	Project   string  `json:"project"`
	From      *string `json:"from"` // nil for a new card
	To        string  `json:"to"`
	Actor     string  `json:"actor"`
	Time      string  `json:"time"` // when it moved, UTC
}

// laneEvent is the one kind of event there is.
const laneEvent = "task.lane"

// PanelActor is the board's own moves' actor, as it signs its comments, which no other writer may name (§4.12).
const PanelActor = "panel"

// Lane is the event for a card's lane change at `at`, from nil for a new card, and false for a move within its own
// lane, which changes nothing to tell.
func Lane(card string, from *string, to, actor string, at time.Time) (Event, bool) {
	return Event{Event: laneEvent, Card: card, From: from, To: to, Actor: actor,
		Time: at.UTC().Format(time.RFC3339)}, from == nil || *from != to
}

// Send posts the event once, signed with the secret as `X-Firstmate-Signature: t=<unix>,v1=<HMAC-SHA256 of
// "<unix>.<body>">`, so the secret itself never leaves the machine.
func Send(call context.Context, settings Settings, event Event, now time.Time) error {
	secret, err := readSecret(settings.SecretFile)
	if err != nil {
		return err
	}
	body, err := json.Marshal(event)
	if err != nil {
		return err
	}
	stamp := strconv.FormatInt(now.Unix(), 10)
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(stamp + "." + string(body)))
	call, cancel := context.WithTimeout(call, Timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(call, http.MethodPost, settings.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Firstmate-Signature", "t="+stamp+",v1="+hex.EncodeToString(mac.Sum(nil)))
	response, err := client.Do(request)
	if failed, ok := errors.AsType[*url.Error](err); ok { // its text holds the whole address, query and all: keep what went wrong alone
		return fmt.Errorf("the post failed: %w", failed.Err)
	}
	if err != nil {
		return err
	}
	response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode > 299 { // a redirect too: it isn't followed
		return fmt.Errorf("the webhook answered %d", response.StatusCode)
	}
	return nil
}

// client posts once, to the address given: a redirect could send the event, signed, somewhere else.
var client = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// readSecret is the secret file's text but its trailing newlines, as the shell's $(cat) reads it, from a regular
// file only its owner can read: mode 600, or 400. It's opened without blocking, so a FIFO there can't hang the post.
func readSecret(name string) ([]byte, error) {
	file, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("can't read the secret file: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("can't read the secret file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("the secret file is %v: it must be a file only its owner can read, mode 600",
			info.Mode())
	}
	secret, err := io.ReadAll(file)
	if err != nil {
		return nil, fmt.Errorf("can't read the secret file: %w", err)
	}
	secret = bytes.TrimRight(secret, "\n")
	if len(bytes.TrimSpace(secret)) == 0 { // a key anyone could sign with
		return nil, errors.New("the secret file is empty")
	}
	return secret, nil
}
