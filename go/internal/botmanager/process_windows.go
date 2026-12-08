//go:build windows

package botmanager

import (
	"fmt"
	"os/exec"
	"strconv"
	"syscall"

	"golang.org/x/sys/windows"
)

// createNoWindow keeps console children from flashing a window on the desktop.
const createNoWindow = 0x08000000

// configureProcess gives the worker its own process group so a console Ctrl
// event aimed at the Control Plane does not also stop every bot.
func configureProcess(command *exec.Cmd) {
	if command.SysProcAttr == nil {
		command.SysProcAttr = &syscall.SysProcAttr{}
	}
	command.SysProcAttr.HideWindow = true
	command.SysProcAttr.CreationFlags |= windows.CREATE_NEW_PROCESS_GROUP | createNoWindow
}

// processID reports the worker PID for the API payload.
func processID(handle *WorkerHandle) int {
	if handle == nil || handle.Cmd == nil || handle.Cmd.Process == nil {
		return 0
	}
	return handle.Cmd.Process.Pid
}

// processAlive reports whether a PID is still running.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)
	var exitCode uint32
	if err := windows.GetExitCodeProcess(handle, &exitCode); err != nil {
		return false
	}
	return exitCode == 259 // STILL_ACTIVE
}

// terminateProcessTree kills the worker and every Node/Chromium child it
// spawned. “taskkill /T /F“ is used instead of a Job Object because the
// worker also spawns node processes that create their own children.
func terminateProcessTree(command *exec.Cmd) error {
	if command == nil || command.Process == nil {
		return nil
	}
	pid := command.Process.Pid
	kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid))
	kill.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	if err := kill.Run(); err != nil {
		// The tree may already be gone; fall back to killing the direct child.
		if killErr := command.Process.Kill(); killErr != nil {
			return fmt.Errorf("taskkill pid %d: %w", pid, err)
		}
	}
	return nil
}
