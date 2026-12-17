//go:build linux

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// TestDeleteEndsEverything checks that nothing started inside outlives the namespace, whether it
// escapes its command's session or keeps forking, and whether the namespace is deleted or its
// daemon is killed.
func TestDeleteEndsEverything(t *testing.T) {
	c := newCLI(t)

	tests := []struct {
		name   string
		script string
		end    func(name string)
	}{
		{
			name:   "double-fork",
			script: "(sleep MARKER >/dev/null 2>&1 &) ; exit 0",
			end:    func(name string) { c.run("delete", name) },
		},
		{
			name:   "setsid",
			script: "setsid sleep MARKER >/dev/null 2>&1 < /dev/null & exit 0",
			end:    func(name string) { c.run("delete", name) },
		},
		{
			name:   "fork-loop",
			script: "while :; do sleep MARKER & done >/dev/null 2>&1",
			end:    func(name string) { c.run("delete", name) },
		},
		{
			name:   "daemon-killed",
			script: "setsid sleep MARKER >/dev/null 2>&1 < /dev/null & exit 0",
			end:    func(name string) { killDaemon(t, c, name) },
		},
	}

	for i, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c.namespace(test.name)

			marker := fmt.Sprintf("%d.%d", 400+i, time.Now().UnixNano()%1000)
			script := strings.ReplaceAll(test.script, "MARKER", marker)

			c.start("exec", test.name, "--", "sh", "-c", script)

			if !eventually(func() bool { return len(running(marker)) > 0 }, 5*time.Second) {
				t.Fatal("the command didn't start")
			}

			test.end(test.name)

			if !eventually(func() bool { return len(running(marker)) == 0 }, 5*time.Second) {
				t.Errorf("survived the namespace: %q", running(marker))
			}
		})
	}
}

// killDaemon kills the daemon of the namespace `name` with SIGKILL: the parent of its helper.
func killDaemon(t *testing.T, c cli, name string) {
	t.Helper()

	var namespace api.Namespace
	if out, _ := c.run("get", name); json.Unmarshal([]byte(out), &namespace) != nil {
		t.Fatalf("get %s: %q", name, out)
	}

	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", namespace.Status.PID))
	if err != nil {
		t.Fatal(err)
	}

	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))

	var daemon int
	if _, err := fmt.Sscan(fields[1], &daemon); err != nil {
		t.Fatal(err)
	}

	if err := syscall.Kill(daemon, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
}

// running lists the command lines of the processes whose command line contains `marker`.
func running(marker string) []string {
	var found []string

	matches, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, path := range matches {
		cmdline, _ := os.ReadFile(path)
		if strings.Contains(string(cmdline), marker) {
			found = append(found, strings.ReplaceAll(string(cmdline), "\x00", " "))
		}
	}

	return found
}

// TestDeleteRemovesFolder checks that delete removes the namespace's folder, with its log, so a
// namespace created again under the name starts a log of its own.
func TestDeleteRemovesFolder(t *testing.T) {
	c := newCLI(t)

	c.namespace("logged")
	c.run("delete", "logged")

	if _, err := os.Stat(string(c.dir().Namespace("logged"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the folder after delete: %v, want it gone", err)
	}

	c.namespace("logged")

	log, err := os.ReadFile(c.dir().Namespace("logged").LogFile())
	if err != nil {
		t.Fatal(err)
	}

	if n := strings.Count(string(log), ": starting logged ---"); n != 1 {
		t.Errorf("the log has %d starts, want 1: %s", n, log)
	}
}

// TestDeleteIgnoreNotFound checks that --ignore-not-found makes each name that isn't running a
// success, while still deleting the names that are, and that without it such a name is an error.
func TestDeleteIgnoreNotFound(t *testing.T) {
	c := newCLI(t)

	tests := []struct {
		name    string
		args    []string
		running []string
		code    int
	}{
		{"a missing name", []string{"missing", "--ignore-not-found"}, nil, 0},
		{"a missing name without the flag", []string{"missing"}, nil, 125},
		{"a running name", []string{"--ignore-not-found", "up"}, []string{"up"}, 0},
		{
			"running and missing names",
			[]string{"up", "missing", "--ignore-not-found", "up2"},
			[]string{"up", "up2"},
			0,
		},
		{
			"running and missing names without the flag",
			[]string{"up", "missing"},
			[]string{"up"},
			125,
		},
		{"a name that isn't valid", []string{"a b", "--ignore-not-found"}, nil, 125},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := c.with(t)

			for _, name := range test.running {
				c.namespace(name)
			}

			if out, code := c.run(append([]string{"delete"}, test.args...)...); code != test.code ||
				out != "" {
				t.Errorf("delete %q exited %d with %q, want %d and nothing", test.args, code, out,
					test.code)
			}

			for _, name := range test.running {
				if _, code := c.run("get", name); code == 0 {
					t.Errorf("%s is still running", name)
				}
			}
		})
	}
}
