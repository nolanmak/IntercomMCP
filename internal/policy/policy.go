// Package policy loads ~/.intercom/policy.toml (spec §10.2) and answers the
// receiving daemon's checks. The file is re-read when its mtime changes; a file
// that fails to parse yields receive=false (fail closed).
package policy

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"
)

// Policy is the parsed file.
type Policy struct {
	Receive                bool     `toml:"receive"`
	ResumeDormant          bool     `toml:"resume_dormant"`
	SpawnRoots             []string `toml:"spawn_roots"`
	HeadlessPermissionMode string   `toml:"headless_permission_mode"`
	HeadlessTimeout        string   `toml:"headless_timeout"`
	MaxHeadless            int      `toml:"max_headless"`
	MaxVisible             int      `toml:"max_visible"`
	TurnTimeout            string   `toml:"turn_timeout"`
	Deny                   struct {
		Cwd   []string `toml:"cwd"`
		Names []string `toml:"names"`
	} `toml:"deny"`

	// ParseError is set when the file failed to parse (receive is then false).
	ParseError string `toml:"-"`
}

// Defaults returns the policy used when no file exists.
func Defaults() *Policy {
	return &Policy{
		Receive:                true,
		ResumeDormant:          true,
		HeadlessPermissionMode: "default",
		HeadlessTimeout:        "30m",
		MaxHeadless:            2,
		MaxVisible:             4,
		TurnTimeout:            "30m",
	}
}

// HeadlessTimeoutD returns the parsed headless timeout (default 30m).
func (p *Policy) HeadlessTimeoutD() time.Duration { return dur(p.HeadlessTimeout, 30*time.Minute) }

// TurnTimeoutD returns the parsed turn timeout (default 30m).
func (p *Policy) TurnTimeoutD() time.Duration { return dur(p.TurnTimeout, 30*time.Minute) }

func dur(s string, d time.Duration) time.Duration {
	if v, err := time.ParseDuration(s); err == nil && v > 0 {
		return v
	}
	return d
}

// Loader caches the policy and reloads it when the file's mtime changes.
type Loader struct {
	Path  string
	mu    sync.Mutex
	mtime time.Time
	cur   *Policy
}

// Get returns the current policy, reloading if the file changed.
func (l *Loader) Get() *Policy {
	l.mu.Lock()
	defer l.mu.Unlock()
	st, err := os.Stat(l.Path)
	if errors.Is(err, os.ErrNotExist) {
		if l.cur == nil || !l.mtime.IsZero() {
			l.cur, l.mtime = Defaults(), time.Time{}
		}
		return l.cur
	}
	if err == nil && l.cur != nil && st.ModTime().Equal(l.mtime) {
		return l.cur
	}
	p := Defaults()
	if _, perr := toml.DecodeFile(l.Path, p); perr != nil {
		p = Defaults()
		p.Receive = false
		p.ParseError = perr.Error()
	}
	if err == nil {
		l.mtime = st.ModTime()
	}
	l.cur = p
	return p
}

// Target is what a check is about.
type Target struct {
	Cwd  string // the session's cwd
	Name string // the session's name
}

// CheckDelivery returns "" if a message may reach the target, else a detail.
func (p *Policy) CheckDelivery(t Target) string {
	if !p.Receive {
		if p.ParseError != "" {
			return "policy file failed to parse"
		}
		return "receive is off on this device"
	}
	cwd := realpath(t.Cwd)
	for _, g := range p.Deny.Cwd {
		if globMatch(expand(g), cwd) {
			return "session cwd is denied by policy"
		}
	}
	for _, g := range p.Deny.Names {
		if globMatch(g, t.Name) {
			return "session name is denied by policy"
		}
	}
	return ""
}

// CheckSpawn returns the resolved cwd if spawning there is allowed.
func (p *Policy) CheckSpawn(cwd string) (string, error) {
	if !p.Receive {
		return "", fmt.Errorf("receive is off on this device")
	}
	if len(p.SpawnRoots) == 0 {
		return "", fmt.Errorf("spawning is disabled (policy spawn_roots is empty)")
	}
	rc, err := filepath.EvalSymlinks(expand(cwd))
	if err != nil {
		return "", fmt.Errorf("spawn_failed: %v", err)
	}
	for _, root := range p.SpawnRoots {
		rr, err := filepath.EvalSymlinks(expand(root))
		if err != nil {
			continue
		}
		if rc == rr || strings.HasPrefix(rc, rr+string(filepath.Separator)) {
			if msg := p.CheckDelivery(Target{Cwd: rc}); msg != "" {
				return "", fmt.Errorf("%s", msg)
			}
			return rc, nil
		}
	}
	return "", fmt.Errorf("cwd is outside policy spawn_roots")
}

func expand(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, strings.TrimPrefix(p, "~"))
	}
	return p
}

func realpath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// globMatch supports *, ? (within a path segment) and ** (across segments).
func globMatch(glob, s string) bool {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(glob); i++ {
		c := glob[i]
		switch {
		case c == '*' && i+1 < len(glob) && glob[i+1] == '*':
			b.WriteString(".*")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return false
	}
	if re.MatchString(s) {
		return true
	}
	// "dir/**" also matches "dir" itself.
	if strings.HasSuffix(glob, "/**") {
		return s == strings.TrimSuffix(glob, "/**")
	}
	return false
}
