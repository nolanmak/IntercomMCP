package sockapi

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// An agent sandbox refuses the connection itself, so "start the daemon" would send its user the wrong way.
func TestDialErrorTellsSandboxFromStoppedDaemon(t *testing.T) {
	refused := func(errno syscall.Errno) error {
		return &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", errno)}
	}
	for _, errno := range []syscall.Errno{syscall.EPERM, syscall.EACCES} {
		err := dialError(refused(errno))
		if !errors.Is(err, ErrSocketBlocked) || !strings.Contains(err.Error(), "sandbox") {
			t.Errorf("%v: %v", errno, err)
		}
	}
	for _, errno := range []syscall.Errno{syscall.ENOENT, syscall.ECONNREFUSED} {
		if err := dialError(refused(errno)); err != ErrNoDaemon {
			t.Errorf("%v: %v", errno, err)
		}
	}
}

func TestCallWithoutDaemon(t *testing.T) {
	t.Setenv("INTERCOM_HOME", filepath.Join(t.TempDir(), "none"))
	if _, err := Call(Request{Op: OpWhoami}, time.Second); err != ErrNoDaemon {
		t.Fatalf("got %v", err)
	}
}
