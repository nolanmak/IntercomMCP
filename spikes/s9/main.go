// Command s9 is a local fixture for Stage 5a, before the agent CLI exists.
package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/procs"
)

type observation struct {
	Command []string `json:"command"`
	PID     int      `json:"agent_pid"`
}

func probeCommand(args []string) []string {
	if len(args) == 2 && args[0] == "agent" && args[1] == "whoami" {
		return args[1:]
	}
	if len(args) == 3 && args[0] == "agent" && args[1] == "send" {
		return args[1:]
	}
	return nil
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	socket := os.Getenv("S9_SOCKET")
	if !filepath.IsAbs(socket) {
		return fmt.Errorf("set S9_SOCKET to an absolute path for the disposable fixture")
	}
	if len(args) == 1 && args[0] == "listen" {
		return listen(socket)
	}
	command := probeCommand(args)
	if command == nil {
		return fmt.Errorf("usage: intercom agent whoami | intercom agent send TEXT")
	}

	conn, err := net.DialTimeout("unix", socket, 5*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	request := observation{Command: command, PID: procs.FindAgent()}
	if err := json.NewEncoder(conn).Encode(request); err != nil {
		return err
	}
	var reply struct {
		Fixture string `json:"fixture"`
	}
	if err := json.NewDecoder(conn).Decode(&reply); err != nil {
		return err
	}
	if reply.Fixture != "S9" {
		return fmt.Errorf("unexpected response from S9 fixture socket")
	}
	return json.NewEncoder(os.Stdout).Encode(request)
}

func listen(socket string) error {
	// Listen fails if the path already exists. The fixture never removes an
	// existing socket, and the client only uses an explicitly supplied path.
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	defer listener.Close()
	for {
		conn, err := listener.Accept()
		if err != nil {
			return err
		}
		if err := record(conn); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}
}

func record(conn net.Conn) error {
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	var request observation
	if err := json.NewDecoder(conn).Decode(&request); err != nil {
		return err
	}
	if err := json.NewEncoder(os.Stdout).Encode(request); err != nil {
		return err
	}
	return json.NewEncoder(conn).Encode(map[string]string{"fixture": "S9"})
}
