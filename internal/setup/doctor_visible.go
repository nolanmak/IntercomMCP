package setup

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/nolanmak/IntercomMCP/internal/config"
	"github.com/nolanmak/IntercomMCP/internal/daemon"
	"github.com/nolanmak/IntercomMCP/internal/policy"
)

type doctorLine struct{ level, text string }

var tmuxVer = regexp.MustCompile(`tmux (?:next-)?(\d+)\.(\d+)`)

// visibleChecks are the v0.7 doctor checks (§12): warnings and info only.
// tmuxV is `tmux -V` output ("" = not found), claudeJSON is ~/.claude.json.
func visibleChecks(pol *policy.Policy, tmuxV string, claudeJSON []byte, visibleNow int) []doctorLine {
	var out []doctorLine
	add := func(level, f string, a ...any) { out = append(out, doctorLine{level, fmt.Sprintf(f, a...)}) }
	switch m := tmuxVer.FindStringSubmatch(tmuxV); {
	case strings.TrimSpace(tmuxV) == "":
		add("warn", "visible spawn unavailable: tmux not found")
	case m != nil:
		maj, _ := strconv.Atoi(m[1])
		mnr, _ := strconv.Atoi(m[2])
		if maj < 3 || (maj == 3 && mnr < 2) {
			add("warn", "visible spawn unavailable: tmux 3.2 or later is required (found %s)", strings.TrimSpace(tmuxV))
		}
	}
	if len(pol.SpawnRoots) == 0 {
		add("info", "spawning disabled (policy spawn_roots is empty)")
	}
	var cj struct {
		Projects map[string]struct {
			Trusted bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	_ = json.Unmarshal(claudeJSON, &cj)
	trusted := func(dir string) bool {
		for d := dir; ; d = filepath.Dir(d) {
			if p, ok := cj.Projects[d]; ok && p.Trusted {
				return true
			}
			if d == filepath.Dir(d) {
				return false
			}
		}
	}
	for _, root := range pol.SpawnRoots {
		r := expandHome(root)
		if !trusted(r) {
			add("warn", "spawn root %s is not trusted in Claude: visible Claude spawns there will show a trust dialog (run `claude` there once and accept)", r)
		}
	}
	if pol.MaxVisible < 1 {
		add("warn", "max_visible = %d: visible spawns are refused", pol.MaxVisible)
	} else {
		add("info", "max_visible = %d (%d visible now)", pol.MaxVisible, visibleNow)
	}
	yn := map[bool]string{true: "yes", false: "no"}
	if c, err := config.Load(); err == nil {
		state := map[bool]string{true: "on", false: "off"}[c.AutoUpdateEnabled()]
		add("info", "auto-update %s (`intercom auto-update on|off`)", state)
	}
	caps := daemon.AgentCapabilities()
	for _, a := range daemon.AgentNames() {
		c := caps[a]
		add("info", "%s: streaming %s, visible spawn %s", a, yn[c[0]], yn[c[1]])
	}
	return out
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		h, _ := os.UserHomeDir()
		return filepath.Join(h, p[2:])
	}
	return p
}

func tmuxVersionOutput() string {
	out, err := exec.Command("tmux", "-V").Output()
	if err != nil {
		return ""
	}
	return string(out)
}
