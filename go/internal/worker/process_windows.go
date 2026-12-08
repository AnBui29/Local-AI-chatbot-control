//go:build windows

package worker

import (
	"fmt"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"unsafe"
)

// Windows CreateProcess flags used for connector children.
const (
	createNewProcessGroup = 0x00000200
	createNoWindow        = 0x08000000
)

var (
	kernel32                     = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW         = kernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject  = kernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObject = kernel32.NewProc("AssignProcessToJobObject")
	procTerminateJobObject       = kernel32.NewProc("TerminateJobObject")
)

const (
	jobObjectExtendedLimitInformation = 9
	// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE kills every process in the job when the
	// last handle closes, so a crashed worker never leaves Node/Chromium behind.
	jobObjectLimitKillOnJobClose = 0x2000

	processSetQuota         = 0x0100
	processTerminate        = 0x0001
	processQueryLimitedInfo = 0x1000
)

type jobBasicLimitInformation struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type jobIOCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type jobExtendedLimitInformation struct {
	Basic                 jobBasicLimitInformation
	IO                    jobIOCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

// processTree keeps the connector and every descendant in one Windows Job
// Object so a single TerminateJobObject kills Node and Chromium together.
type processTree struct {
	mu     sync.Mutex
	job    syscall.Handle
	closed bool
}

// newProcessTree creates the kill-on-close job object, or nil when the platform
// call is unavailable (the caller then falls back to taskkill).
func newProcessTree() *processTree {
	handle, _, _ := procCreateJobObjectW.Call(0, 0)
	if handle == 0 {
		return nil
	}
	limits := jobExtendedLimitInformation{}
	limits.Basic.LimitFlags = jobObjectLimitKillOnJobClose
	result, _, _ := procSetInformationJobObject.Call(
		handle,
		jobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)),
		unsafe.Sizeof(limits),
	)
	if result == 0 {
		_ = syscall.CloseHandle(syscall.Handle(handle))
		return nil
	}
	return &processTree{job: syscall.Handle(handle)}
}

// attach adds the freshly started connector to the job. Descendants it starts
// afterwards inherit the job automatically.
func (tree *processTree) attach(pid int) error {
	if tree == nil || pid <= 0 {
		return fmt.Errorf("không có job object")
	}
	tree.mu.Lock()
	defer tree.mu.Unlock()
	if tree.closed || tree.job == 0 {
		return fmt.Errorf("job object đã đóng")
	}
	process, err := syscall.OpenProcess(
		processSetQuota|processTerminate|processQueryLimitedInfo, false, uint32(pid),
	)
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(process)
	result, _, callErr := procAssignProcessToJobObject.Call(uintptr(tree.job), uintptr(process))
	if result == 0 {
		if callErr != nil && callErr != syscall.Errno(0) {
			return callErr
		}
		return fmt.Errorf("AssignProcessToJobObject thất bại")
	}
	return nil
}

// terminate kills every process in the job.
func (tree *processTree) terminate() error {
	if tree == nil {
		return nil
	}
	tree.mu.Lock()
	defer tree.mu.Unlock()
	if tree.closed || tree.job == 0 {
		return nil
	}
	result, _, callErr := procTerminateJobObject.Call(uintptr(tree.job), 1)
	if result == 0 {
		if callErr != nil && callErr != syscall.Errno(0) {
			return callErr
		}
		return fmt.Errorf("TerminateJobObject thất bại")
	}
	return nil
}

// close releases the job handle; with KILL_ON_JOB_CLOSE any process still in the
// job is terminated, which is what cleans up after a crashed connector.
func (tree *processTree) close() {
	if tree == nil {
		return
	}
	tree.mu.Lock()
	defer tree.mu.Unlock()
	if tree.closed {
		return
	}
	tree.closed = true
	if tree.job != 0 {
		_ = syscall.CloseHandle(tree.job)
		tree.job = 0
	}
}

// configureChildProcess gives the connector its own process group and hides its
// console window, matching the Python worker's CREATE_NO_WINDOW.
func configureChildProcess(command *exec.Cmd) {
	if command.SysProcAttr == nil {
		command.SysProcAttr = &syscall.SysProcAttr{}
	}
	command.SysProcAttr.HideWindow = true
	command.SysProcAttr.CreationFlags |= createNewProcessGroup | createNoWindow
}

// terminateProcessTree is the fallback used when the job object could not be
// created or the connector could not be assigned to it. taskkill /T walks the
// live process tree; the direct child is killed if taskkill is unavailable.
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
