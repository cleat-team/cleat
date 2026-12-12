//go:build linux

package main

import (
	"testing"

	"golang.org/x/sys/unix"
)

// TestMachineTotalAgreesWithMemTotal is the one check on the helper whose failure would otherwise be silent: a machineTotal that answered a wrong-but-
// plausible number would still be a number, and every consumer would use it.
//
// The independent reading is /proc/meminfo's MemTotal — a FILE PARSE, a different mechanism from the sysinfo SYSCALL machineTotal uses. Comparing the
// two syscall readings would be one derivation run twice: a mutated machineTotal that still calls unix.Sysinfo agrees with itself.
//
// THE PRECONDITION IS ASSERTED, not assumed. machineTotal falls back to readMeminfoTotal("/proc/meminfo") when Sysinfo fails, and that fallback returns the
// very MemTotal this test compares against — so on such a host the "independent" readings are one mechanism, the difference is 0% by construction, and a
// mutation inside the syscall branch cannot apply. This test asks the syscall directly first and fails if it is unavailable, so the comparison is only
// ever made between two mechanisms.
func TestMachineTotalAgreesWithMemTotal(t *testing.T) {
	var si unix.Sysinfo_t
	if err := unix.Sysinfo(&si); err != nil {
		t.Fatalf("sysinfo is unavailable on this host (%v), so machineTotal would fall back to /proc/meminfo and this agreement check would compare one reading with itself", err)
	}
	meminfo, ok := readMeminfoTotal("/proc/meminfo")
	if !ok {
		t.Fatalf("this Linux host has no readable /proc/meminfo MemTotal, so there is no independent reading to compare against")
	}
	total, ok := machineTotal()
	if !ok {
		t.Fatalf("machineTotal declined although sysinfo succeeded (sysinfo totalram=%d unit=%d)", si.Totalram, si.Unit)
	}

	unit := uint64(si.Unit)
	if unit == 0 {
		unit = 1
	}
	ram := uint64(si.Totalram) //nolint:unconvert // Totalram is uint32 on linux/386 and linux/arm; the conversion is required there
	t.Logf("machineTotal=%d MiB sysinfo=%d MiB meminfo=%d MiB (machineTotal/meminfo=%.4f)", total>>20, (ram*unit)>>20, meminfo>>20, float64(total)/float64(meminfo))

	// The secondary, same-mechanism reading: the machine total is exactly what sysinfo reports times its unit. This is consistency, not independence.
	if want := ram * unit; total != want {
		t.Errorf("machineTotal = %d, want sysinfo's totalram*unit = %d", total, want)
	}
	// MemTotal excludes some kernel reservations, so it is a little BELOW the total the sysinfo syscall reports; a few percent either way is expected,
	// and a mutation that halves (or doubles) the value lands far outside it.
	if total < meminfo*95/100 || total > meminfo*105/100 {
		t.Fatalf("machineTotal = %d MiB disagrees with /proc/meminfo MemTotal = %d MiB by more than 5%%", total>>20, meminfo>>20)
	}
}
