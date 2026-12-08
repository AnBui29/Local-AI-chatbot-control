//go:build !windows

package botmanager

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// configureProcess puts the worker in its own process group so a stop signal
// can reach the whole subtree.
func configureProcess(command *exec.Cmd) {
	if command.SysProcAttr == nil {
		command.SysProcAttr = &syscall.SysProcAttr{}
	}
	command.SysProcAttr.Setpgid = true
}

func processID(handle *WorkerHandle) int {
	if handle == nil || handle.Cmd == nil || handle.Cmd.Process == nil {
		return 0
	}
	return handle.Cmd.Process.Pid
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = process.Signal(syscall.Signal(0))
	if err == nil {
		return true
	}
	return errors.Is(err, os.ErrPermission)
}

// terminateProcessTree signals the whole process group, then the child itself.
func terminateProcessTree(command *exec.Cmd) error {
	if command == nil || command.Process == nil {
		return nil
	}
	pid := command.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	if err := command.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	return nil
}
