//go:build cgo

// Package runner executes conformance scripts through the real engine and the real Wasmtime backend and turns what happened into the shapes the guard
// reads: the raw dispatch trace, keyed fakes for the child and promise boundaries with write logs, seeds read back through every engine read the
// runner makes, the bracket probe, the replay modes and the D0 template comparison.
//
// Every file in this package is built only with cgo. Without it NewWasmtimeBackend is a stub that returns an error, so a runner that compiled there
// would measure nothing; a package that does not build at all cannot be mistaken for one that ran.
//
// Nothing here talks to a database. The stores are in-memory fakes that answer an unknown id as Postgres does, so there is no DSN, no TestDB, and no
// test in this package may skip.
package runner
