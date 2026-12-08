//go:build windows

package store

import "golang.org/x/sys/windows"

const stillActive = 259

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if pid == osGetpid() {
		return true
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
	return exitCode == stillActive
}
