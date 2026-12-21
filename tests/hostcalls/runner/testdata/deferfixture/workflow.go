// Package main is the Go sleep cross-check's fixture guest (design section 3.6, contract item 6).
//
// It is a deliberate SECOND copy of engine/testdata/deferfunc's DeferSuspendsInDrain, plus the scaffold's own brackets: tests/hostcalls cannot
// import the engine's module, and the contract forbids using its fixture, so the two disagreeing is the signal this slice exists to produce.
// A change to the engine fixture is NOT seen here, and that is the point.
//
// OLDER is registered first, so it runs last. NEWER calls, sleeps a minute and calls again. The brackets are the runner's own
// `cleat-hostcalls/<nonce>/open/<path>` carrier, so the runner can label each host call with the step that made it (design section 5.4).
package main

import (
	"encoding/json"

	"github.com/cleat-team/cleat/cleat"
)

type input struct {
	Nonce string `json:"nonce"`
}

// Run is the workflow entry. The three steps are the g1/g2/h scaffold's: step 0 registers OLDER, step 1 registers NEWER (with the sleep at 1.1),
// step 2 is the body's own call.
func Run(h cleat.HostCalls, raw string) (string, error) {
	var in input
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		return "", err
	}
	log := func(what string) { h.DurableLog("cleat-hostcalls/" + in.Nonce + "/" + what) }

	log("open/0")
	if _, err := h.DurableDeferFunc(func() {
		log("open/0.0")
		if _, err := h.DurableCall("svc", "older", `{}`); err != nil {
			panic(err)
		}
		log("close/0.0")
	}); err != nil {
		return "", err
	}
	log("close/0")

	log("open/1")
	if _, err := h.DurableDeferFunc(func() {
		log("open/1.0")
		if _, err := h.DurableCall("svc", "newer_before", `{}`); err != nil {
			panic(err)
		}
		log("close/1.0")
		log("open/1.1")
		h.DurableSleepMs(60000)
		log("close/1.1")
		log("open/1.2")
		if _, err := h.DurableCall("svc", "newer_after", `{}`); err != nil {
			panic(err)
		}
		log("close/1.2")
	}); err != nil {
		return "", err
	}
	log("close/1")

	log("open/2")
	if _, err := h.DurableCall("svc", "body", `{}`); err != nil {
		return "", err
	}
	log("close/2")
	log("return")
	return `{"result":"done"}`, nil
}
