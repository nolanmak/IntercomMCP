package cli

import (
	"strings"
	"testing"

	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

func TestAttachPlan(t *testing.T) {
	ls := &sockapi.LocalSession{Name: "web", State: "busy", TmuxSocket: "/tmp/tmux-1/intercom", TmuxPane: "%3", InFlight: "msg_X", InFlightFrom: "me/air/cli"}
	alive := func(string, string) bool { return true }
	p := attachPlan(ls, "", alive)
	if p.code != 0 || strings.Join(p.argv, " ") != "tmux -S /tmp/tmux-1/intercom attach -t %3" || !strings.Contains(p.note, "msg_X") {
		t.Fatalf("outside tmux: %+v", p)
	}
	p = attachPlan(ls, "/tmp/tmux-1/intercom,123,0", alive)
	if strings.Join(p.argv, " ") != "tmux -S /tmp/tmux-1/intercom switch-client -t %3" {
		t.Fatalf("same server: %+v", p)
	}
	p = attachPlan(ls, "/tmp/tmux-1/default,99,0", alive)
	if p.code != 1 || p.argv != nil || !strings.Contains(p.msg, "tmux -S /tmp/tmux-1/intercom attach -t %3") {
		t.Fatalf("other server: %+v", p)
	}
	for _, bad := range []*sockapi.LocalSession{
		{Name: "a", State: "dormant", TmuxSocket: "s", TmuxPane: "%1"},
		{Name: "a", State: "idle"},
	} {
		if p := attachPlan(bad, "", alive); p.code != 1 {
			t.Errorf("%+v: %+v", bad, p)
		}
	}
	if p := attachPlan(ls, "", func(string, string) bool { return false }); p.code != 1 {
		t.Errorf("dead pane: %+v", p)
	}
}

func TestAutoUpdateCommand(t *testing.T) {
	t.Setenv("INTERCOM_HOME", t.TempDir())
	for _, c := range []struct {
		args []string
		code int
	}{{[]string{"status"}, 0}, {[]string{"off"}, 0}, {[]string{"on"}, 0}, {[]string{"maybe"}, 2}} {
		if got := cmdAutoUpdate(c.args); got != c.code {
			t.Errorf("%v: exit %d want %d", c.args, got, c.code)
		}
	}
	cmdAutoUpdate([]string{"off"})
	if skipScheduled() != true {
		t.Fatal("a scheduled run must be skipped when auto-update is off")
	}
	cmdAutoUpdate([]string{"on"})
	if skipScheduled() {
		t.Fatal("on by default and after `on`")
	}
}

// After installing a release, update refreshes setup so new settings (like
// /switch) reach every machine, without signing in.
func TestPostUpdateSetupArgs(t *testing.T) {
	if got := postUpdateSetupArgs(); len(got) != 2 || got[0] != "setup" || got[1] != "--local" {
		t.Fatalf("%v", got)
	}
}
