package cli

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

// cmdLaunch runs an agent so intercom can reach it (spec §6.7). For OpenCode:
// pick a free port and a random server password, tell the daemon where the
// server will be, then exec OpenCode with them (same pid, so the daemon can
// tell when it exits).
func cmdLaunch(args []string) int {
	if len(args) == 0 || args[0] != "opencode" {
		fmt.Fprintln(os.Stderr, "usage: intercom launch opencode [opencode args…]")
		return 2
	}
	bin := os.Getenv("INTERCOM_OPENCODE_BIN")
	if bin == "" {
		var err error
		if bin, err = exec.LookPath("opencode"); err != nil {
			fmt.Fprintln(os.Stderr, "opencode not found on PATH")
			return 1
		}
	}
	// OpenCode 2.x runs every TUI against a shared background service, which
	// the daemon finds and follows on its own; start it unchanged.
	if out, err := exec.Command(bin, "--version").Output(); err == nil {
		v := strings.TrimPrefix(strings.TrimSpace(string(out)), "opencode ")
		if major, _ := strconv.Atoi(strings.SplitN(strings.TrimPrefix(v, "v"), ".", 2)[0]); major >= 2 {
			if err := syscall.Exec(bin, append([]string{"opencode"}, args[1:]...), os.Environ()); err != nil {
				fmt.Fprintln(os.Stderr, "exec opencode:", err)
				return 1
			}
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	secret := make([]byte, 24)
	_, _ = rand.Read(secret)
	pw := hex.EncodeToString(secret)
	url := "http://127.0.0.1:" + strconv.Itoa(port)
	if _, err := sockapi.Call(sockapi.Request{Op: sockapi.OpAttach, Agent: "opencode", URL: url, Text: pw,
		Caller: sockapi.Caller{AgentPID: os.Getpid()}}, 3*time.Second); err != nil {
		fmt.Fprintln(os.Stderr, "intercom: daemon not reachable; this OpenCode session won't receive messages:", err)
	}
	argv := append([]string{"opencode", "--port", strconv.Itoa(port)}, args[1:]...)
	env := append(os.Environ(), "OPENCODE_SERVER_PASSWORD="+pw)
	if err := syscall.Exec(bin, argv, env); err != nil {
		fmt.Fprintln(os.Stderr, "exec opencode:", err)
		return 1
	}
	return 0
}
