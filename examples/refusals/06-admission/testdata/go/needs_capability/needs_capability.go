package needs_capability

import (
	"unsafe"

	"github.com/cleat-team/cleat/cleat"
)

// cleatFetch is the host's workflow-side HTTP call (ABI.md section 2.48). The Go SDK has no
// wrapper for it, so this module declares the import itself. A worker started without
// --enable-workflow-fetch does not serve it, and the module requires it.
//
//go:wasmimport env cleat_fetch
func cleatFetch(methodPtr, methodLen, urlPtr, urlLen, headersPtr, headersLen, bodyPtr, bodyLen, respPtr, respMax uint32) uint64

// Workflow makes one workflow-side fetch.
func Workflow(h cleat.HostCalls) (string, error) {
	method, url, headers := []byte("GET"), []byte("http://127.0.0.1:9/"), []byte("{}")
	resp := make([]byte, 1024)
	r := cleatFetch(
		uint32(uintptr(unsafe.Pointer(&method[0]))), uint32(len(method)),
		uint32(uintptr(unsafe.Pointer(&url[0]))), uint32(len(url)),
		uint32(uintptr(unsafe.Pointer(&headers[0]))), uint32(len(headers)),
		0, 0,
		uint32(uintptr(unsafe.Pointer(&resp[0]))), uint32(len(resp)))
	_ = r
	return h.DurableCall("s", "op", "{}")
}
