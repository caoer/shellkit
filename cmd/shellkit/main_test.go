package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNearest(t *testing.T) {
	tests := []struct {
		name       string
		input      string
		candidates []string
		want       string
	}{
		{"transposed letters", "log-dashbaord", mcpSubcommands, "log-dashboard"},
		{"missing letter", "statu", mcpSubcommands, "status"},
		{"extra letter", "restartt", mcpSubcommands, "restart"},
		{"case insensitive", "STOP", mcpSubcommands, "stop"},
		{"top-level typo", "lst", topCommands, "list"},
		{"top-level typo long", "generate-config", topCommands, "generate-configs"},
		{"nothing close", "frobnicate", mcpSubcommands, ""},
		{"empty input", "", mcpSubcommands, ""},
		{"single char is not a guess for long verbs", "x", mcpSubcommands, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := nearest(tt.input, tt.candidates); got != tt.want {
				t.Errorf("nearest(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

// The MCP server is registered unconditionally on every UCC host, so no `mcp`
// subcommand may exit on a missing inventory — it serves with zero inventory
// hosts and still reaches raw `user@host` targets and ~/.ssh/config aliases.
// Every other verb keeps the inventory wall.
func TestMCPVerbNeverRequiresInventory(t *testing.T) {
	subs := []string{
		"", "stdio", "serve", "start",
		"stop", "status", "restart", "log-dashboard", "render-dashboard",
		"log-dashbaord", // a typo answers with its own message, not the wall
	}
	for _, sub := range subs {
		args := []string{"mcp"}
		if sub != "" {
			args = append(args, sub)
		}
		if !mcpVerb(args) {
			t.Errorf("mcp %q must not require the inventory", sub)
		}
	}
	for _, cmd := range []string{"list", "check", "ssh", "generate-configs", ""} {
		var args []string
		if cmd != "" {
			args = []string{cmd}
		}
		if mcpVerb(args) {
			t.Errorf("%q is not the mcp verb and must keep the inventory wall", cmd)
		}
	}
}

func TestSSHMisuseTextNamesTheDaemonOnlyWhenDown(t *testing.T) {
	const start = "shellkit mcp start"
	up := sshMisuseText("stdin is not a terminal", "web-1", []string{"uptime"}, true)
	if strings.Contains(up, start) || strings.Contains(up, "not running") {
		t.Errorf("a running daemon is spoken of as down:\n%s", up)
	}
	if !strings.Contains(up, `{"ssh": "web-1"}`) || !strings.Contains(up, "uptime") {
		t.Errorf("the call to make instead is missing:\n%s", up)
	}
	if down := sshMisuseText("x", "web-1", nil, false); !strings.Contains(down, start) {
		t.Errorf("a daemon that is down is not named:\n%s", down)
	}
}

func TestRemoveControlSocketsLeavesOtherConnections(t *testing.T) {
	dir, err := os.MkdirTemp("", "sk") // t.TempDir is too long for a socket path on macOS
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	for _, name := range []string{"root@web-1-22", "root@web-1-b-22", "root@db-22", "held-web-1"} {
		l, err := net.Listen("unix", filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
	}
	if n := removeControlSockets(dir, []string{"web-1"}); n != 1 {
		t.Errorf("removed %d sockets, want 1", n)
	}
	for name, want := range map[string]bool{"root@web-1-22": false, "root@web-1-b-22": true, "root@db-22": true, "held-web-1": true} {
		if _, err := os.Lstat(filepath.Join(dir, name)); (err == nil) != want {
			t.Errorf("%s present = %v, want %v", name, err == nil, want)
		}
	}
}
