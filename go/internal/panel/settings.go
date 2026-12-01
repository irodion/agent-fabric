package panel

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/BurntSushi/toml"

	"github.com/irodion/agent-fabric/go/internal/paths"
)

// Listen is where the panel serves by default: loopback only (docs/design.md §5, §7).
const Listen = "127.0.0.1:8090"

// Settings are the panel's: `[panel] listen` and `[panel] hosts`.
type Settings struct {
	Listen string
}

// ReadSettings reads the panel's settings from kb's config, each its default where it isn't set. An error says the
// config is wrong, which a restart won't fix.
func ReadSettings(env paths.Env) (Settings, error) {
	settings := Settings{Listen: Listen}
	file, err := paths.ConfigFile(env)
	if err != nil {
		return settings, err
	}
	raw, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return settings, nil
	}
	if err != nil {
		return settings, err
	}
	var data struct {
		Panel map[string]any `toml:"panel"`
	}
	if _, err := toml.Decode(string(raw), &data); err != nil {
		return settings, err
	}
	if listen, ok := data.Panel["listen"]; ok {
		text, ok := listen.(string)
		if !ok {
			return settings, fmt.Errorf("[panel] listen is an address and port, not %v", listen)
		}
		settings.Listen = text
	}
	return settings, nil
}
