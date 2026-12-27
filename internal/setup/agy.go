package setup

import (
	"os/exec"
	"path/filepath"
)

// AgyEvents are the Antigravity CLI hooks intercom installs (S8). agy has no hook for the end of a
// session; the daemon notices that its process is gone.
var AgyEvents = []string{"SessionStart", "PreInvocation", "Stop"}

func agyConfigDir() string { return filepath.Join(home(), ".gemini", "config") }

func hasAgy() bool {
	_, err := exec.LookPath("agy")
	return err == nil || fileExists(filepath.Join(home(), ".gemini", "antigravity-cli"))
}

// installAgy adds the "intercom" hook set and MCP server, leaving everything else as it is.
func installAgy(bin string) error {
	hooksPath, mcpPath := filepath.Join(agyConfigDir(), "hooks.json"), filepath.Join(agyConfigDir(), "mcp_config.json")
	hooks, err := readJSON(hooksPath)
	if err != nil {
		return err
	}
	mcp, err := readJSON(mcpPath)
	if err != nil {
		return err
	}
	set := map[string]any{}
	for _, ev := range AgyEvents {
		set[ev] = []any{map[string]any{"type": "command", "command": shellQuote(bin) + " hook agy " + ev}}
	}
	hooks["intercom"] = set
	servers, _ := mcp["mcpServers"].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
	}
	server, _ := servers["intercom"].(map[string]any)
	if server == nil {
		server = map[string]any{}
	}
	server["command"], server["args"] = bin, []any{"mcp", "--agent", "agy"}
	servers["intercom"] = server
	mcp["mcpServers"] = servers
	if err := writeJSON(hooksPath, hooks); err != nil {
		return err
	}
	return writeJSON(mcpPath, mcp)
}

func agyConfigured() bool {
	hooks, err := parseJSONFile(filepath.Join(agyConfigDir(), "hooks.json"))
	if err != nil {
		return false
	}
	set, _ := hooks["intercom"].(map[string]any)
	for _, ev := range AgyEvents {
		if l, _ := set[ev].([]any); len(l) == 0 {
			return false
		}
	}
	mcp, err := parseJSONFile(filepath.Join(agyConfigDir(), "mcp_config.json"))
	if err != nil {
		return false
	}
	servers, _ := mcp["mcpServers"].(map[string]any)
	server, _ := servers["intercom"].(map[string]any)
	args, _ := server["args"].([]any)
	return len(args) == 3 // an older entry without --agent can't resolve its session
}
