package cli

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/mattn/go-isatty"
	"github.com/nolanmak/IntercomMCP/internal/daemon"
	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

func cmdAttach(args []string) int {
	fail := func(message string) int { fmt.Fprintln(os.Stderr, message); return 1 }
	if len(args) != 1 {
		return fail("usage: intercom attach <session>")
	}
	address, err := protocol.ParseAddress(args[0])
	if err != nil {
		return fail(err.Error())
	}
	response, err := sockapi.Call(sockapi.Request{Op: sockapi.OpSessions, LocalOnly: true}, 10*time.Second)
	if err != nil {
		return fail(err.Error())
	}
	if !response.OK {
		return fail(response.Error)
	}
	var session *sockapi.SessionView
	for i := range response.Sessions {
		s := &response.Sessions[i]
		if s.Visible == nil || (address.Machine != "" && address.Machine != s.Machine) ||
			(address.Login != "" && address.Login != s.Login) {
			continue
		}
		if s.Name == address.Ref || protocol.RefMatchesID(address.Ref, s.SessionID) {
			if session != nil {
				return fail("ambiguous session")
			}
			session = s
		}
	}
	if session == nil {
		return fail("no such session on this device")
	}
	switch session.State {
	case daemon.StateStarting, daemon.StateIdle, daemon.StateBusy:
	default:
		return fail("session is not live")
	}
	socket, pane := session.TmuxSocket, session.TmuxPane
	if socket == "" || pane == "" {
		return fail("session has no recorded tmux pane")
	}
	tmux, err := exec.LookPath("tmux")
	if err != nil {
		return fail(err.Error())
	}
	if out, err := exec.Command(tmux, "-S", socket, "display-message", "-p", "-t", pane, "#{pane_id}").Output(); err != nil || strings.TrimSpace(string(out)) != pane {
		return fail("tmux pane no longer exists")
	}
	if session.InFlight != "" {
		fmt.Printf("in flight: %s from %s; typing now takes over that turn\n", session.InFlight, session.InFlightSender)
	}
	if !isatty.IsTerminal(os.Stdin.Fd()) || !isatty.IsTerminal(os.Stdout.Fd()) {
		return fail("intercom attach requires a terminal")
	}
	tmuxArgs := []string{"-S", socket, "attach", "-t", pane}
	if current, _, _ := strings.Cut(os.Getenv("TMUX"), ","); current != "" {
		if current != socket {
			return fail(fmt.Sprintf("run outside tmux: tmux -S %s attach -t %s", shellQuote(socket), shellQuote(pane)))
		}
		cmd := exec.Command(tmux, "-S", socket, "switch-client", "-t", pane)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fail(err.Error())
		}
		return 0
	}
	if err := syscall.Exec(tmux, append([]string{"tmux"}, tmuxArgs...), os.Environ()); err != nil {
		return fail(err.Error())
	}
	return 0
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}
