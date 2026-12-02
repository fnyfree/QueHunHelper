//go:build windows

package main

import (
	"syscall"
	"unsafe"
)

const (
	jobObjectExtendedLimitInformation = 9
	jobObjectLimitKillOnJobClose      = 0x00002000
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

type jobObjectExtendedLimitInfo struct {
	BasicLimitInformation jobObjectBasicLimitInformation
	IoInfo                ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

var (
	kernel32DLL                = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW       = kernel32DLL.NewProc("CreateJobObjectW")
	procSetInformationJobObj   = kernel32DLL.NewProc("SetInformationJobObject")
	procAssignProcessToJobObj  = kernel32DLL.NewProc("AssignProcessToJobObject")
	procGetCurrentProcess      = kernel32DLL.NewProc("GetCurrentProcess")
	globalWindowsJobHandle     syscall.Handle
)

// initProcessJobObject 将当前进程及后续创建的子进程绑定到 KILL_ON_JOB_CLOSE 作业对象，
// 确保窗口强关/崩溃退出时自动清理所有子进程（引擎与浏览器），不留孤儿进程。
func initProcessJobObject() {
	if globalWindowsJobHandle != 0 {
		return
	}
	r1, _, _ := procCreateJobObjectW.Call(0, 0)
	if r1 == 0 {
		return
	}
	job := syscall.Handle(r1)
	var info jobObjectExtendedLimitInfo
	info.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnJobClose
	r2, _, _ := procSetInformationJobObj.Call(
		uintptr(job),
		uintptr(jobObjectExtendedLimitInformation),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	if r2 == 0 {
		_ = syscall.CloseHandle(job)
		return
	}
	curProc, _, _ := procGetCurrentProcess.Call()
	r3, _, _ := procAssignProcessToJobObj.Call(uintptr(job), curProc)
	if r3 == 0 {
		_ = syscall.CloseHandle(job)
		return
	}
	globalWindowsJobHandle = job
}
