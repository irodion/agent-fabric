package notify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/irodion/agent-fabric/go/internal/paths"
)

// home is a throwaway home whose kb config is text, "" for none.
func home(t *testing.T, text string) paths.Env {
	t.Helper()
	dir := t.TempDir()
	if text != "" {
		config := filepath.Join(dir, ".config", "agent-fabric")
		if err := os.MkdirAll(config, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(config, "config.toml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return paths.Env{"HOME": dir}
}

func TestWithoutNotifyNothingIsSet(t *testing.T) {
	for _, text := range []string{"", "[panel]\nlisten = \"127.0.0.1:8090\"\n"} {
		settings, err := ReadSettings(home(t, text))
		if err != nil || settings != (Settings{}) {
			t.Errorf("%q: %+v, %v", text, settings, err)
		}
	}
}

func TestNotifySetGivesTheWebhookAndTheSecretFileFromTheHome(t *testing.T) {
	env := home(t, "[notify]\nurl = \"https://hooks.example.net/firstmate\"\nsecret_file = \"~/.config/firstmate/s\"\n")

	settings, err := ReadSettings(env)

	want := Settings{URL: "https://hooks.example.net/firstmate", SecretFile: env["HOME"] + "/.config/firstmate/s"}
	if err != nil || settings != want {
		t.Errorf("%+v, %v; want %+v", settings, err, want)
	}
}

func TestPlainHTTPGoesOnlyToLoopbacksOwnAddress(t *testing.T) {
	cases := map[string]bool{
		"http://127.0.0.1:8099/hook":   true,
		"https://127.0.0.1:8099/hook":  true,
		"http://localhost:8099/hook":   false, // a name, which could resolve elsewhere
		"http://hooks.example.net/x":   false,
		"http://127.0.0.2:8099/hook":   false,
		"http://[::1]:8099/hook":       false,
		"ftp://hooks.example.net/x":    false,
		"https://user:pw@example.net/": false, // a credential in the address would reach the log
		"https:///nohost":              false,
		"hooks.example.net":            false,
	}
	for address, ok := range cases {
		_, err := ReadSettings(home(t, "[notify]\nurl = \""+address+"\"\nsecret_file = \"/s\"\n"))
		if (err == nil) != ok {
			t.Errorf("%s: %v", address, err)
		}
		if err != nil && strings.Contains(err.Error(), strings.TrimPrefix(address, "http://")) {
			t.Errorf("%s: the refusal quotes the address: %v", address, err)
		}
	}
}

func TestNotifyNeedsBothItsSettings(t *testing.T) {
	for _, text := range []string{
		"[notify]\nurl = \"https://hooks.example.net/x\"\n",
		"[notify]\nsecret_file = \"/s\"\n",
		"[notify]\nurl = 3\nsecret_file = \"/s\"\n",
		"[notify]\nurl = \"https://hooks.example.net/x\"\nsecret_file = \"relative/s\"\n",
		"[notify]\nurl = \"https://hooks.example.net/x\"\nsecret_file = \"/s\"\nretries = 3\n",
		"[notify\n",
	} {
		if settings, err := ReadSettings(home(t, text)); err == nil {
			t.Errorf("%q read as %+v", text, settings)
		}
	}
}
