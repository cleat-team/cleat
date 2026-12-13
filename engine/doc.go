// Package engine implements workflow execution for cleat.
//
// The engine package implements the worker and the CLI and carries no stability
// guarantee for embedders. Its exported identifiers may change or disappear
// between releases. The supported interfaces are the HTTP API, the WASM ABI
// (ABI.md) and the SDKs.
//
// It executes WASM modules on wasmtime, the sole WASM backend. The wazero
// Runtime serves the CLI and test tooling. The package also manages
// event-sourced workflow state, HTTP service integration, and plugin lifecycle.
// The App type orchestrates a runtime, store, service caller, and HTTP mux.
//
// Key types:
//   - App — top-level application orchestrator
//   - Runtime — wazero runtime used by the CLI and test tooling
//   - WasmBackend — interface for WASM execution backends
//   - StoreFactory / WorkflowStore — event-sourced workflow persistence
//   - HostHandler — host function wiring for WASM modules
package engine
