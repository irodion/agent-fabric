package notify

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/irodion/agent-fabric/go/internal/paths"
)

// ReadSettings reads `[notify]` from kb's config: Settings{} where it isn't there, which sends nothing. An error
// says it's set wrong, in words that never quote the address, which may carry a token.
func ReadSettings(env paths.Env) (Settings, error) {
	file, err := paths.ConfigFile(env)
	if err != nil {
		return Settings{}, err
	}
	raw, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return Settings{}, nil
	}
	if err != nil {
		return Settings{}, fmt.Errorf("can't read kb's config: %w", err)
	}
	var data struct {
		Notify map[string]any `toml:"notify"`
	}
	if _, err := toml.Decode(string(raw), &data); err != nil {
		return Settings{}, errors.New("can't read kb's config: it isn't TOML")
	}
	if data.Notify == nil {
		return Settings{}, nil
	}
	for key := range data.Notify {
		if key != "url" && key != "secret_file" {
			return Settings{}, fmt.Errorf("[notify] takes url and secret_file, not %q", key)
		}
	}
	address, _ := data.Notify["url"].(string)
	if !allowed(address) {
		return Settings{}, errors.New("[notify] url is an https:// address, or http:// to 127.0.0.1 alone, " +
			"with no user or password in it")
	}
	secret, _ := data.Notify["secret_file"].(string)
	if secret, err = paths.Expand(secret, env); err != nil || !strings.HasPrefix(secret, "/") {
		return Settings{}, errors.New("[notify] secret_file is a file's absolute path, or one under ~/")
	}
	return Settings{URL: address, SecretFile: secret}, nil
}

// allowed is a webhook's address kb posts to: HTTPS, or plain HTTP to loopback's own address, which never leaves the
// machine, as a local receiver's or a test's. Not `localhost`, a name that could resolve elsewhere.
func allowed(address string) bool {
	parsed, err := url.Parse(address)
	if err != nil || parsed.User != nil || parsed.Hostname() == "" || parsed.Opaque != "" {
		return false
	}
	return parsed.Scheme == "https" || (parsed.Scheme == "http" && parsed.Hostname() == "127.0.0.1")
}
