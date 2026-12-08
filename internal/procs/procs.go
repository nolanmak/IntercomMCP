// Package procs finds the agent process (claude or codex) above the current
// process, which hooks and the MCP server use to join a session (spec §6.5).
package procs

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// AgentPID walks up from the parent process to the nearest claude/codex
// process. Falls back to $CLAUDE_PID, then the parent pid.
func AgentPID(agent string) int {
	if v, err := strconv.Atoi(os.Getenv("INTERCOM_AGENT_PID")); err == nil && v > 0 {
		return v // tests and wrappers can name the agent process explicitly
	}
	// Claude exports its pid to hooks; skip the ps walk (slow under load).
	if v, err := strconv.Atoi(os.Getenv("CLAUDE_PID")); err == nil && v > 0 && agent == "claude" {
		return v
	}
	pid := os.Getppid()
	for i := 0; i < 8 && pid > 1; i++ {
		ppid, args := info(pid)
		if isAgent(args, agent) {
			// Codex runs hooks in its app-server, which can outlive the TUI.
			// Track the TUI when it is the app-server's parent; otherwise the
			// session really is hosted by the shared app-server.
			if strings.Contains(args, " app-server") {
				if _, pargs := info(ppid); ppid > 1 && isAgent(pargs, agent) {
					return ppid
				}
			}
			return pid
		}
		pid = ppid
	}
	if v, err := strconv.Atoi(os.Getenv("CLAUDE_PID")); err == nil && agent == "claude" {
		return v
	}
	return os.Getppid()
}

func isAgent(args, agent string) bool {
	fields := strings.Fields(args)
	if len(fields) == 0 {
		return false
	}
	names := []string{"claude", "codex", "gemini", "opencode"}
	for _, n := range names {
		if agent == n {
			names = []string{agent}
			break
		}
	}
	check := func(s string) bool {
		b := filepath.Base(s)
		for _, n := range names {
			if b == n || strings.HasPrefix(b, n+"-") {
				return true
			}
		}
		return false
	}
	if check(fields[0]) {
		return true
	}
	// npm installs run as `node …/bin/claude` or `node …/codex.js`.
	if len(fields) > 1 && filepath.Base(fields[0]) == "node" {
		b := strings.TrimSuffix(filepath.Base(fields[1]), ".js")
		return check(b)
	}
	// Native Claude installs exec a versioned binary under …/claude/versions/.
	return (agent == "claude" || agent == "") && strings.Contains(fields[0], "/claude/versions/")
}

// info returns a process's parent pid and command line.
func info(pid int) (int, string) {
	out, err := exec.Command("ps", "-o", "ppid=,args=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, ""
	}
	s := strings.TrimSpace(string(out))
	i := strings.IndexAny(s, " \t")
	if i < 0 {
		return 0, ""
	}
	ppid, _ := strconv.Atoi(s[:i])
	return ppid, strings.TrimSpace(s[i:])
}

// Ancestors returns the process itself and its ancestors, nearest first.
func Ancestors(pid int) []int {
	var pids []int
	for pid > 1 && len(pids) < 32 {
		pids = append(pids, pid)
		pid, _ = info(pid)
	}
	return pids
}
