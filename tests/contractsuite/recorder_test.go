package contractsuite

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

type recordedOp struct {
	service, op string
}

type scriptedReply struct {
	status int
	body   string
}

type recorder struct {
	server  *httptest.Server
	mu      sync.Mutex
	counts  map[recordedOp]int
	replies map[string]scriptedReply
}

func newRecorder(t *testing.T) *recorder {
	t.Helper()
	r := &recorder{counts: make(map[recordedOp]int), replies: make(map[string]scriptedReply)}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /call/{service}/{op}", r.record)
	r.server = httptest.NewServer(mux)
	t.Cleanup(r.server.Close)
	return r
}

func (r *recorder) url() string { return r.server.URL }

func (r *recorder) count(service, op string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.counts[recordedOp{service, op}]
}

func (r *recorder) setOp(op string, status int, body string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.replies[op] = scriptedReply{status, body}
}

func (r *recorder) record(w http.ResponseWriter, req *http.Request) {
	op := req.PathValue("op")
	r.mu.Lock()
	r.counts[recordedOp{req.PathValue("service"), op}]++
	reply, ok := r.replies[op]
	r.mu.Unlock()
	if !ok {
		reply = scriptedReply{http.StatusOK, "{}"}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(reply.status)
	_, _ = io.WriteString(w, reply.body)
}
