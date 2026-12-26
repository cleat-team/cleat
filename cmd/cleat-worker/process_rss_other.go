//go:build !linux && !darwin

package main

// processRSS has no source on this platform: the monitor then probes no process-RSS source and falls through to the Go heap, whose blind-host
// warning the worker prints at startup.
func processRSS() (uint64, bool) { return 0, false }

// machineTotal has no source on this platform.
func machineTotal() (uint64, bool) { return 0, false }
