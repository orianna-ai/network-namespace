//go:build linux

package netns

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/unix"
)

// process is a process as /proc shows it.
type process struct {
	// pid is the process's pid.
	pid int

	// ppid is its parent's pid.
	ppid int
}

// descendants lists the live processes descended from `root`, as `proc`, a procfs, shows them.
// Zombies are left out: they have exited, and their parent reaps them.
func descendants(proc string, root int) ([]process, error) {
	entries, err := os.ReadDir(proc)
	if err != nil {
		return nil, err
	}

	children := map[int][]process{}

	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}

		ppid, zombie, err := parentOf(proc, pid)
		if err != nil || zombie {
			continue
		}

		children[ppid] = append(children[ppid], process{pid: pid, ppid: ppid})
	}

	var found []process

	queue := children[root]
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]

		found = append(found, p)
		queue = append(queue, children[p.pid]...)
	}

	return found, nil
}

// parentOf reads the parent of the process `pid` from its stat file in `proc`, and whether it's a
// zombie.
func parentOf(proc string, pid int) (int, bool, error) {
	stat, err := os.ReadFile(filepath.Join(proc, strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, false, err
	}

	_, after, found := bytes.CutLast(stat, []byte(")"))
	if !found {
		return 0, false, errors.New("no command name")
	}

	fields := bytes.Fields(after)
	if len(fields) < 2 {
		return 0, false, fmt.Errorf("stat of %d is too short", pid)
	}

	ppid, err := strconv.Atoi(string(fields[1]))

	return ppid, string(fields[0]) == "Z", err
}

// kill sends SIGKILL to the process, if it's still the child of the parent it was listed with. It
// holds a pidfd while it checks, so that the signal reaches the process it checked, and not one
// that took its pid since.
func (p process) kill(proc string) {
	fd, err := unix.PidfdOpen(p.pid, 0)
	if err != nil {
		return
	}
	defer unix.Close(fd)

	if ppid, _, err := parentOf(proc, p.pid); err != nil || ppid != p.ppid {
		return
	}

	_ = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
}
