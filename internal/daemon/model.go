package daemon

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nolanmak/IntercomMCP/internal/protocol"
)

// A model backend a Codex or Claude spawn can run on instead of the agent's
// default (spec §7.9 spawn.model). intercom sets the provider itself and keeps
// its own permission flags; it never uses a launcher's permission bypass.
type modelBackend struct {
	ID       string // model id passed to the agent
	Agents   []string
	KeyVar   string // env var holding the API key
	KeyFile  string // ~-relative dotenv file read when KeyVar is unset
	Identity string // appended system prompt / developer instructions
}

const glmIdentity = "This session runs Z.ai GLM 5.3 Uncensored (glm-5.3-uncensored) via Experiential Labs. When asked which model you are, name that model. Describe Codex CLI or Claude Code separately as the harness."

var modelBackends = map[string]*modelBackend{
	"glm": {ID: "glm-5.3-uncensored", Agents: []string{"codex", "claude"}, KeyVar: "EXPLABS_API_KEY",
		KeyFile: ".config/explabs/.env", Identity: glmIdentity},
}

func init() { modelBackends["glm-5.3-uncensored"] = modelBackends["glm"] }

// resolveModel returns the backend for a spawn's model name.
func resolveModel(name string) (*modelBackend, error) {
	m := modelBackends[strings.ToLower(strings.TrimSpace(name))]
	if m == nil {
		return nil, fmt.Errorf("unknown model %q (known: glm)", name)
	}
	return m, nil
}

func (m *modelBackend) supports(agent string) bool {
	for _, a := range m.Agents {
		if a == agent {
			return true
		}
	}
	return false
}

// key reads the API key from the environment or the dotenv file (parsed, not
// sourced). It is never logged or put on a command line.
func (m *modelBackend) key() (string, error) {
	if v := os.Getenv(m.KeyVar); v != "" {
		return v, nil
	}
	home, _ := os.UserHomeDir()
	f, err := os.Open(filepath.Join(home, m.KeyFile))
	if err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(sc.Text()), "export "))
			k, v, ok := strings.Cut(line, "=")
			if ok && strings.TrimSpace(k) == m.KeyVar {
				v = strings.Trim(strings.TrimSpace(v), `"'`)
				if v != "" {
					return v, nil
				}
			}
		}
	}
	return "", fmt.Errorf("%s is not set on this machine (env or ~/%s)", m.KeyVar, m.KeyFile)
}

// anthropicKeyVar is where Claude Code reads an API key.
const anthropicKeyVar = "ANTHROPIC_API_KEY"

// kv formats one environment entry.
func kv(name, value string) string { return name + "=" + value }

// env returns the environment the agent needs to reach this backend.
func (m *modelBackend) env(agent string) ([]string, error) {
	k, err := m.key()
	if err != nil {
		return nil, err
	}
	switch agent {
	case "codex":
		return []string{kv(m.KeyVar, k)}, nil
	case "claude":
		return []string{
			kv("ANTHROPIC_BASE_URL", "https://api.experientiallabs.ai"),
			kv(anthropicKeyVar, k),
			kv("ANTHROPIC_AUTH_TOKEN", ""),
		}, nil
	}
	return nil, fmt.Errorf("model %s does not support %s", m.ID, agent)
}

// args returns the agent flags selecting this backend. Codex flags are
// exec/TUI-level and go before any `resume` subcommand.
func (m *modelBackend) args(agent string) []string {
	switch agent {
	case "codex":
		return []string{
			"-c", fmt.Sprintf("developer_instructions=%q", m.Identity),
			"-c", `model_provider="explabs"`,
			"-c", `model_providers.explabs.name="Experiential"`,
			"-c", `model_providers.explabs.base_url="https://api.experientiallabs.ai/v1"`,
			"-c", `model_providers.explabs.env_key="` + m.KeyVar + `"`,
			"-c", `model_providers.explabs.wire_api="responses"`,
			"-m", m.ID,
		}
	case "claude":
		return []string{"--model", m.ID, "--append-system-prompt", m.Identity}
	}
	return nil
}

// checkModel validates a spawn's model before anything starts.
func checkModel(sp *protocol.Spawn) *protocol.Failure {
	m, err := resolveModel(sp.Model)
	if err == nil && !m.supports(sp.Agent) {
		err = fmt.Errorf("model %s runs on %s, not %s", m.ID, strings.Join(m.Agents, " or "), sp.Agent)
	}
	if err == nil {
		_, err = m.env(sp.Agent)
	}
	if err != nil {
		return &protocol.Failure{Reason: protocol.SpawnFailed, Detail: err.Error()}
	}
	return nil
}
