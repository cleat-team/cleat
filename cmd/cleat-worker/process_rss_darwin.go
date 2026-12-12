//go:build darwin

package main

import (
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

// procTaskInfo is struct proc_taskinfo from <sys/proc_info.h>: six uint64 followed by twelve int32, 96 bytes, no padding. The field NAMES and ORDER are
// the header's, because the kernel writes the struct positionally and only the order keeps pti_resident_size at its offset. Only that one field is read
// here.
type procTaskInfo struct {
	pti_virtual_size      uint64
	pti_resident_size     uint64
	pti_total_user        uint64
	pti_total_system      uint64
	pti_threads_user      uint64
	pti_threads_system    uint64
	pti_policy            int32
	pti_faults            int32
	pti_pageins           int32
	pti_cow_faults        int32
	pti_messages_sent     int32
	pti_messages_received int32
	pti_syscalls_mach     int32
	pti_syscalls_unix     int32
	pti_csw               int32
	pti_threadnum         int32
	pti_numrunning        int32
	pti_priority          int32
}

// PROC_INFO_CALL_PIDINFO and PROC_PIDTASKINFO from <sys/proc_info.h>. x/sys exports the syscall NUMBER (SYS_PROC_INFO) but not these two arguments.
const (
	procInfoCallPIDINFO = 2
	procPIDTASKINFO     = 4
)

// processRSS is this process's CURRENT resident set in bytes, from the XNU proc_info syscall. It is not a high-water mark: a soft limit built on
// getrusage's ru_maxrss would never come back down after a transient spike, which is why the task rules that reading out.
func processRSS() (uint64, bool) {
	var pti procTaskInfo
	r1, _, errno := unix.Syscall6(unix.SYS_PROC_INFO,
		uintptr(procInfoCallPIDINFO), uintptr(os.Getpid()), uintptr(procPIDTASKINFO), 0,
		uintptr(unsafe.Pointer(&pti)), unsafe.Sizeof(pti))
	// r1 is the number of BYTES WRITTEN, not a status. Success is errno == 0 and all 96 bytes written; treating non-zero r1 as an error makes this
	// helper always fail and the worker silently land on the Go heap.
	if errno != 0 || r1 != unsafe.Sizeof(pti) || pti.pti_resident_size == 0 {
		return 0, false
	}
	return pti.pti_resident_size, true
}

// machineTotal is the machine's physical memory: macOS has no /proc/meminfo and no cgroup, so a developer machine's budget is a share of its RAM.
func machineTotal() (uint64, bool) { return physicalMemory() }
