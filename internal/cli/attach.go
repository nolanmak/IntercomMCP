package cli

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

// plan is what `intercom attach` will do (§8.3).
type plan struct {
	argv []string // command to exec; nil = none
	note string   // printed first (in-flight warning)
	msg  string   // error text
	code int
}

// attachPlan decides how to attach to a session's tmux pane. tmuxEnv is $TMUX.
func attachPlan(ls *sockapi.LocalSession, tmuxEnv string, paneAlive func(socket, pane string) bool) plan {
	switch ls.State {
	case "starting", "idle", "busy":
	default:
		return plan{code: 1, msg: fmt.Sprintf("%s is %s; only live sessions can be attached", ls.Name, ls.State)}
	}
	if ls.TmuxSocket == "" || ls.TmuxPane == "" {
		return plan{code: 1, msg: ls.Name + " has no tmux pane recorded"}
	}
	if !paneAlive(ls.TmuxSocket, ls.TmuxPane) {
		return plan{code: 1, msg: ls.Name + "'s tmux pane no longer exists"}
	}
	p := plan{}
	if ls.InFlight != "" {
		p.note = fmt.Sprintf("in flight: %s from %s; typing now takes over that turn (R9)", ls.InFlight, orStr(ls.InFlightFrom, "?"))
	}
	if tmuxEnv == "" {
		p.argv = []string{"tmux", "-S", ls.TmuxSocket, "attach", "-t", ls.TmuxPane}
		return p
	}
	if strings.SplitN(tmuxEnv, ",", 2)[0] == ls.TmuxSocket {
		p.argv = []string{"tmux", "-S", ls.TmuxSocket, "switch-client", "-t", ls.TmuxPane}
		return p
	}
	return plan{code: 1, note: p.note, msg: "you are inside a different tmux server; run this outside tmux:\n  tmux -S " + ls.TmuxSocket + " attach -t " + ls.TmuxPane}
}

func tmuxPaneAlive(socket, pane string) bool {
	return exec.Command("tmux", "-S", socket, "display", "-p", "-t", pane, "").Run() == nil
}

// cmdAttach runs `intercom attach <session>` (§8.3).
func cmdAttach(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: intercom attach <session>")
		return 2
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprintln(os.Stderr, "attach needs a terminal")
		return 1
	}
	resp, err := sockapi.Call(sockapi.Request{Op: sockapi.OpSessions, Name: args[0]}, 10*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if !resp.OK || resp.Local == nil {
		fmt.Fprintln(os.Stderr, "error:", orStr(resp.Error, "no such session"))
		return 1
	}
	p := attachPlan(resp.Local, os.Getenv("TMUX"), tmuxPaneAlive)
	if p.note != "" {
		fmt.Fprintln(os.Stderr, p.note)
	}
	if p.argv == nil {
		fmt.Fprintln(os.Stderr, p.msg)
		return p.code
	}
	bin, err := exec.LookPath(p.argv[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, "tmux not found")
		return 1
	}
	if err := syscall.Exec(bin, p.argv, os.Environ()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}
