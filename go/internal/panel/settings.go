package panel

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/irodion/agent-fabric/go/internal/paths"
)

// Listen is where the panel serves by default: loopback only (docs/design.md §5, §7).
const Listen = "127.0.0.1:8090"

// Settings are the panel's: `[panel] listen` and `[panel] hosts`.
type Settings struct {
	Listen string   // an IP address and a port: never a wildcard, which serves every network the machine is on
	Hosts  []string // names the panel answers to beyond those its address gives, as a full MagicDNS name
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
	shown, _ := paths.Tilde(file, env)
	if err != nil {
		return settings, fmt.Errorf("can't read %s: %w", shown, err)
	}
	var data struct {
		Panel map[string]any `toml:"panel"`
	}
	if _, err := toml.Decode(string(raw), &data); err != nil {
		return settings, fmt.Errorf("can't read %s: %w", shown, err)
	}
	if listen, ok := data.Panel["listen"]; ok {
		text, ok := listen.(string)
		if !ok || checkListen(text) != nil {
			return settings, fmt.Errorf("[panel] listen is an IP address and a port, not a wildcard or a name, "+
				"as \"127.0.0.1:8090\", not %#v", listen)
		}
		settings.Listen = text
	}
	if hosts, ok := data.Panel["hosts"]; ok {
		list, ok := hosts.([]any)
		for _, host := range list {
			name, isText := host.(string)
			ok = ok && isText && name != "" && !strings.ContainsAny(name, ":/ \t[]")
			settings.Hosts = append(settings.Hosts, name)
		}
		if !ok {
			return settings, fmt.Errorf("[panel] hosts is a list of host names without a port, not %#v", hosts)
		}
	}
	return settings, nil
}

// checkListen takes an IP address that isn't a wildcard, and a port.
func checkListen(listen string) error {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip == nil || ip.IsUnspecified() {
		return fmt.Errorf("not an IP address: %q", host)
	}
	digits := port != "" && strings.Trim(port, "0123456789") == "" // not a sign, which Atoi takes and kb doctor not
	if number, err := strconv.Atoi(port); !digits || err != nil || number > 65535 {
		return fmt.Errorf("not a port: %q", port)
	}
	return nil
}

// names are the host names the panel answers to, with its port: its address; `localhost` on loopback; elsewhere the
// machine's own name, as Tailscale's MagicDNS serves it; and those the config lists. Never a name the request gives,
// as a page another site rebinds to the panel's address names its own site in both Host and Origin.
func names(settings Settings, bound net.Addr) map[string]bool {
	ip, port, _ := net.SplitHostPort(bound.String())
	found := map[string]bool{}
	add := func(host string) { found[strings.ToLower(net.JoinHostPort(host, port))] = true }
	add(ip)
	if net.ParseIP(ip).IsLoopback() {
		add("localhost")
	} else if machine, err := os.Hostname(); err == nil {
		add(strings.SplitN(machine, ".", 2)[0])
	}
	for _, host := range settings.Hosts {
		add(host)
	}
	return found
}
