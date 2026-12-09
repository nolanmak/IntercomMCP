// Package config resolves intercom's file locations (spec D17) and reads and
// writes config.toml.
package config

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/BurntSushi/toml"
)

// DefaultHubURL is the official hosted hub (spec D2, O6). Self-hosters pass
// `intercom login --hub`.
const DefaultHubURL = "https://intercom-hub.nolanmak7.workers.dev"

// Home returns the intercom directory: $INTERCOM_HOME or ~/.intercom.
func Home() string {
	if h := os.Getenv("INTERCOM_HOME"); h != "" {
		return h
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".intercom")
}

func ConfigPath() string { return filepath.Join(Home(), "config.toml") }
func PolicyPath() string { return filepath.Join(Home(), "policy.toml") }
func TokenPath() string  { return filepath.Join(Home(), "token") }
func StatePath() string  { return filepath.Join(Home(), "state.db") }
func SocketPath() string { return filepath.Join(Home(), "daemon.sock") }
func LogDir() string     { return filepath.Join(Home(), "logs") }

// EnsureHome creates the intercom directory with mode 0700.
func EnsureHome() error {
	if err := os.MkdirAll(Home(), 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(LogDir(), 0o700); err != nil {
		return err
	}
	return os.Chmod(Home(), 0o700)
}

// Config is config.toml.
type Config struct {
	HubURL   string `toml:"hub_url"`
	Machine  string `toml:"machine"`
	DeviceID string `toml:"device_id"`
	UserID   int64  `toml:"user_id"`
	Login    string `toml:"login"`
	// AutoUpdate: nil (unset) means on.
	AutoUpdate *bool             `toml:"auto_update,omitempty"`
	Interface  map[string]string `toml:"interface,omitempty"`
	// OwnedRules are agent permission rules intercom added (removed only if listed).
	OwnedRules []string `toml:"owned_rules,omitempty"`
}

// InterfaceFor returns the agent's interface, defaulting to MCP.
func (c *Config) InterfaceFor(agent string) string {
	if (agent == "claude" || agent == "codex") && c.Interface[agent] == "cli" {
		return "cli"
	}
	return "mcp"
}

// AutoUpdateEnabled reports whether the scheduled `intercom update` may
// install releases. On unless turned off.
func (c *Config) AutoUpdateEnabled() bool { return c.AutoUpdate == nil || *c.AutoUpdate }

// SetAutoUpdate turns auto-update on or off.
func (c *Config) SetAutoUpdate(on bool) { c.AutoUpdate = &on }

// Load reads config.toml. A missing file yields defaults (machine from hostname).
func Load() (*Config, error) {
	c := &Config{}
	if _, err := toml.DecodeFile(ConfigPath(), c); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if c.Machine == "" {
		c.Machine = DefaultMachine()
	}
	if c.Login == "" {
		c.Login = "local"
	}
	return c, nil
}

// Save writes config.toml with mode 0600.
func (c *Config) Save() error {
	if err := EnsureHome(); err != nil {
		return err
	}
	f, err := os.CreateTemp(Home(), ".config-*.toml")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = toml.NewEncoder(f).Encode(c)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), ConfigPath())
}

// SignedIn reports whether the device has a hub identity.
func (c *Config) SignedIn() bool { return c.UserID != 0 && c.DeviceID != "" }

var nonName = regexp.MustCompile(`[^a-z0-9-]+`)

// Normalize turns arbitrary text into a valid name (spec §5): lowercase, runs
// of other characters become '-', trimmed, at most max chars, never empty.
func Normalize(s string, max int, fallback string) string {
	s = strings.ToLower(s)
	s = nonName.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > max {
		s = strings.TrimRight(s[:max], "-")
	}
	if s == "" {
		return fallback
	}
	return s
}

// DefaultMachine is the normalised short hostname.
func DefaultMachine() string {
	h, _ := os.Hostname()
	if i := strings.IndexByte(h, '.'); i > 0 {
		h = h[:i]
	}
	return Normalize(h, 40, "machine")
}

// ReadToken returns the device token, or "" if none.
func ReadToken() string {
	b, err := os.ReadFile(TokenPath())
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// WriteToken stores the device token with mode 0600.
func WriteToken(tok string) error {
	if err := EnsureHome(); err != nil {
		return err
	}
	return os.WriteFile(TokenPath(), []byte(tok+"\n"), 0o600)
}

// DeleteToken removes the device token.
func DeleteToken() error {
	err := os.Remove(TokenPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
