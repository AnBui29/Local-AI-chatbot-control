//go:build !windows

package worker

import (
	"fmt"
	"os/exec"
	"syscall"
)

// processTree is a no-op outside Windows; the process group established in
// configureChildProcess is used instead.
type processTree struct{}

func newProcessTree() *processTree { return nil }

func (tree *processTree) attach(pid int) error {
	_ = pid
	return fmt.Errorf("job object chỉ hỗ trợ trên Windows")
}

func (tree *processTree) terminate() error { return nil }

func (tree *processTree) close() {}

// configureChildProcess puts the connector in its own process group so the
// whole subtree can be signalled at once.
func configureChildProcess(command *exec.Cmd) {
	if command.SysProcAttr == nil {
		command.SysProcAttr = &syscall.SysProcAttr{}
	}
	command.SysProcAttr.Setpgid = true
}

// terminateProcessTree signals the connector process group (SIGTERM), matching
// Popen.terminate(). The caller falls back to a hard kill after the grace
// period, which also reaps Chromium children through the process group.
func terminateProcessTree(command *exec.Cmd) error {
	if command == nil || command.Process == nil {
		return nil
	}
	_ = syscall.Kill(-command.Process.Pid, syscall.SIGTERM)
	return command.Process.Signal(syscall.SIGTERM)
}
