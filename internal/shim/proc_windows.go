//go:build windows

package shim

import (
	"os"
	"os/exec"
	"syscall"
	"unsafe"
)

var (
	modkernel32                 = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW        = modkernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject = modkernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObj   = modkernel32.NewProc("AssignProcessToJobObject")
)

const (
	jobObjectExtendedLimitInfoClass = 9
	jobObjectLimitKillOnJobClose    = 0x00002000
	processSetQuota                 = 0x0100
	processTerminate                = 0x0001
)

type ioCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type jobObjectBasicLimitInformation struct {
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

type jobObjectExtendedLimitInformation struct {
	BasicLimitInformation jobObjectBasicLimitInformation
	IoInfo                ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

func prepareCmd(_ *exec.Cmd) {}

// attachChild places proc into an anonymous Windows Job object configured with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE, so if the shim is hard-killed the OS
// terminates the engine client (and any children it spawned) automatically.
// Best-effort: if job assignment fails, returns a no-op closer.
func attachChild(proc *os.Process) func() {
	if proc == nil {
		return func() {}
	}
	job, _, _ := procCreateJobObjectW.Call(0, 0)
	if job == 0 {
		return func() {}
	}
	jobHandle := syscall.Handle(job)

	var info jobObjectExtendedLimitInformation
	info.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnJobClose
	r1, _, _ := procSetInformationJobObject.Call(
		uintptr(jobHandle),
		jobObjectExtendedLimitInfoClass,
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	if r1 == 0 {
		_ = syscall.CloseHandle(jobHandle)
		return func() {}
	}

	//nolint:gosec // G115: Windows PIDs are 32-bit unsigned integers
	pHandle, err := syscall.OpenProcess(processSetQuota|processTerminate, false, uint32(proc.Pid))
	if err != nil {
		_ = syscall.CloseHandle(jobHandle)
		return func() {}
	}
	r2, _, _ := procAssignProcessToJobObj.Call(uintptr(jobHandle), uintptr(pHandle))
	_ = syscall.CloseHandle(pHandle)
	if r2 == 0 {
		_ = syscall.CloseHandle(jobHandle)
		return func() {}
	}
	return func() { _ = syscall.CloseHandle(jobHandle) }
}

func ignoreBrokenPipe() {}

func shutdownSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM}
}

// Windows has no SIGTERM escalation for console/non-console children;
// terminating ends the engine client process directly.
func terminateChild(proc *os.Process) {
	_ = proc.Kill()
}

func killChild(proc *os.Process) {
	_ = proc.Kill()
}
