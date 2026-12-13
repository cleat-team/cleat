package main

// cleat#4946 slice 3b: the worker's pinned entry point to the shared required-set derivation.

import "github.com/cleat-team/cleat/engine"

// requiredCallIDsFor is the one pinned entry point slice 3c (and this slice's deploy gate)
// consume. Name and signature are pinned by the contract; do not change them after this lands.
//
// It is engine.RequiredCallIDs over the embedded registry. The third value, err, is UNREACHABLE
// in a running worker: loadedRegistry() is a sync.OnceValues around contract.Load, and startup
// calls it through serveCapabilityAdvertisement and exits 1 on failure, so a worker that reaches
// a claim has a loaded registry. A caller must not invent a branch for it -- in particular a
// claim-path caller must not release the run or fail it, because release-on-error is a livelock
// and fail-on-error refuses a run the check never judged. The deploy gate answers it with 501
// (fail closed) rather than skipping the check.
func requiredCallIDsFor(wasmBytes []byte) (ids []string, unmeasuredReason string, err error) {
	reg, err := loadedRegistry()
	if err != nil {
		return nil, "", err
	}
	return engine.RequiredCallIDs(reg, wasmBytes)
}
