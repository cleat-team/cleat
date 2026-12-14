//go:build cgo && stubtier

package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/cleat-team/cleat/wasm"
)

type api struct {
	s    *store
	h    *host
	caps []byte
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func detail(w http.ResponseWriter, code int, d string) {
	writeJSON(w, code, map[string]string{"detail": d})
}

func (a *api) auth(next func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if ok {
			if tenant, found := a.s.tenantForKey(key); found {
				r.Body = http.MaxBytesReader(w, r.Body, 64<<20)
				next(w, r, tenant)
				return
			}
		}
		slog.Warn("http 401", "path", r.URL.Path) // no key material
		detail(w, http.StatusUnauthorized, "unauthorized")
	}
}

func (a *api) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]bool{"ok": true}) })
	mux.HandleFunc("GET /api/admin/capabilities", a.auth(func(w http.ResponseWriter, r *http.Request, _ string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(a.caps)
	}))
	mux.HandleFunc("POST /api/definitions", a.auth(a.deploy))
	mux.HandleFunc("POST /api/workflows/{name}/start", a.auth(a.start))
	mux.HandleFunc("GET /api/workflows/{id}", a.auth(a.get))
	mux.HandleFunc("GET /api/workflows", a.auth(a.list))
	mux.HandleFunc("GET /api/workflows/{id}/query", a.auth(a.query))
	mux.HandleFunc("POST /api/workflows/{id}/signal", a.auth(a.signal))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { detail(w, 404, "not implemented by the stub tier") })
	return mux
}

func (a *api) deploy(w http.ResponseWriter, r *http.Request, tenant string) {
	var req struct {
		Name    string `json:"name"`
		B64     string `json:"wasm_bytes_base64"`
		Version string `json:"version"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.Name == "" {
		detail(w, 400, "bad request")
		return
	}
	blob, err := base64.StdEncoding.DecodeString(req.B64)
	if err != nil {
		detail(w, 400, "wasm_bytes_base64 is not base64")
		return
	}
	sha := sha256.Sum256(blob)
	shaHex := hex.EncodeToString(sha[:])
	if _, err := a.h.module(shaHex, blob); err != nil {
		detail(w, 400, "wasm does not compile: "+err.Error())
		return
	}
	meta, err := wasm.ReadMetadata(blob)
	if err != nil || len(meta.EntryPoints) == 0 {
		detail(w, 400, "stub: no entry points declared in cleat.metadata")
		return
	}
	// The blob is renamed into place before the record that names it is appended.
	// One temporary file per upload: identical blobs are deployed concurrently
	// (across tenants too), and a shared name lets one rename consume the other's.
	tf, err := os.CreateTemp(filepath.Join(a.s.dir, "wasm"), shaHex+".*.tmp")
	if err != nil {
		detail(w, 500, "blob write failed")
		return
	}
	tmp := tf.Name()
	_, werr := tf.Write(blob)
	if cerr := tf.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp, filepath.Join(a.s.dir, "wasm", shaHex+".wasm"))
	}
	if werr != nil {
		_ = os.Remove(tmp)
		detail(w, 500, "blob write failed")
		return
	}
	version := 0
	if req.Version != "" {
		for _, c := range req.Version {
			if c < '0' || c > '9' {
				detail(w, 400, "version must be an integer")
				return
			}
			version = version*10 + int(c-'0')
		}
	}
	v, err := a.s.deploy(tenant, req.Name, version, shaHex, meta.EntryPoints)
	if err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, 201, map[string]any{"name": req.Name, "version": v})
}

func (a *api) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errDefNotFound), errors.Is(err, errRunNotFound):
		detail(w, 404, err.Error())
	case errors.Is(err, errIdemDef), errors.Is(err, errIdemInput), errors.Is(err, errStateConflict):
		detail(w, 409, err.Error())
	case errors.Is(err, errAmbiguous):
		detail(w, 400, err.Error())
	default:
		slog.Error("request failed", "err", err)
		detail(w, 500, err.Error())
	}
}

func (a *api) start(w http.ResponseWriter, r *http.Request, tenant string) {
	var req struct {
		Input      json.RawMessage `json:"input"`
		EntryPoint string          `json:"entry_point"`
	}
	body, _ := io.ReadAll(r.Body)
	if len(body) > 0 && json.Unmarshal(body, &req) != nil {
		detail(w, 400, "bad request")
		return
	}
	if len(req.Input) == 0 {
		req.Input = json.RawMessage("{}")
	}
	res, err := a.s.startRun(tenant, r.PathValue("name"), req.EntryPoint, req.Input, r.Header.Get("Idempotency-Key"))
	if err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, 201, map[string]any{"id": res.ID, "idempotent_replay": res.Replay, "status": res.Status, "created_at": res.CreatedAt})
}

func runJSON(r *runState) map[string]any {
	return map[string]any{"id": r.ID, "status": r.Status, "result": r.Result, "error": r.Error, "error_code": r.ErrorCode,
		"def_version": r.Version, "cancellation_requested": false, "tenant_id": r.Tenant, "created_at": r.CreatedAt}
}

func (a *api) get(w http.ResponseWriter, r *http.Request, tenant string) {
	run, ok := a.s.getRun(tenant, r.PathValue("id"))
	if !ok { // unknown and foreign look the same: 404, never 403
		detail(w, 404, "not_found")
		return
	}
	writeJSON(w, 200, runJSON(run))
}

func (a *api) list(w http.ResponseWriter, r *http.Request, tenant string) {
	out := []map[string]any{}
	for _, run := range a.s.runsFor(tenant) {
		out = append(out, runJSON(run))
	}
	writeJSON(w, 200, out)
}

func (a *api) query(w http.ResponseWriter, r *http.Request, tenant string) {
	run, ok := a.s.getRun(tenant, r.PathValue("id"))
	if !ok {
		detail(w, 404, "not_found")
		return
	}
	v, ok := run.Query[r.URL.Query().Get("key")]
	if !ok {
		detail(w, 404, "query_key_not_found")
		return
	}
	writeJSON(w, 200, map[string]string{"value": v})
}

func (a *api) signal(w http.ResponseWriter, r *http.Request, tenant string) {
	var req struct {
		Name    string `json:"signal_name"`
		Payload string `json:"payload"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.Name == "" {
		detail(w, 400, "bad request")
		return
	}
	replay, err := a.s.signal(tenant, r.PathValue("id"), req.Name, req.Payload, r.Header.Get("Idempotency-Key"))
	if err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"status": "delivered", "idempotent_replay": replay})
}
