//go:build linux

package main

import (
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// processRSS is this process's CURRENT resident set in bytes: /proc/self/statm field 2 (resident pages) times the page size. Field 1 is the virtual
// size, so the index matters.
func processRSS() (uint64, bool) {
	raw, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0, false
	}
	f := strings.Fields(string(raw))
	if len(f) < 2 {
		return 0, false
	}
	pages, err := strconv.ParseUint(f[1], 10, 64)
	if err != nil || pages == 0 {
		return 0, false
	}
	return pages * uint64(os.Getpagesize()), true
}

// machineTotal is the machine's physical memory. It is read with the sysinfo syscall so that it does NOT depend on /proc/meminfo being readable:
// /proc/self/statm can be readable where /proc/meminfo is not, which is the one case on Linux where the process-RSS source is reached at all.
//
// sysinfo reports totalram in units of `unit` bytes; the kernel sets unit to 1 on every 64-bit target, so the multiplication is defensive rather than
// load-bearing. The value 0 (a kernel that left it unset) means one byte per unit.
func machineTotal() (uint64, bool) {
	var si unix.Sysinfo_t
	if err := unix.Sysinfo(&si); err == nil {
		unit := uint64(si.Unit)
		if unit == 0 {
			unit = 1
		}
		ram := uint64(si.Totalram) //nolint:unconvert // Totalram is uint32 on linux/386 and linux/arm; the conversion is required there
		if total := ram * unit; total > 0 {
			return total, true
		}
	}
	return readMeminfoTotal("/proc/meminfo")
}
