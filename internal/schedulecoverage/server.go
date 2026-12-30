package schedulecoverage

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// maxRequestBytes caps a request body. It is a chosen bound: a request is a handful of
// aliases, so 1 MiB is generous and was not measured.
const maxRequestBytes = 1 << 20

// NewHandler serves EnrollPath and nothing else: there is no route that reads, changes or
// clears a mark. 200 committed, 503 incomplete or ledger unavailable, 422 rejected,
// 401 bad bearer, 400 unreadable body, 404/405 anything else.
func NewHandler(c *Controller, token string) http.Handler {
	want := sha256.Sum256([]byte(token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := sha256.Sum256([]byte(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")))
		if token == "" || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") ||
			subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			write(w, http.StatusUnauthorized, EnrollResponse{Status: StatusRejected, Reason: "unauthorized"})
			return
		}
		if r.URL.Path != EnrollPath {
			write(w, http.StatusNotFound, EnrollResponse{Status: StatusRejected, Reason: "not found"})
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			write(w, http.StatusMethodNotAllowed, EnrollResponse{Status: StatusRejected, Reason: "method not allowed"})
			return
		}
		var req EnrollRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBytes))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			write(w, http.StatusBadRequest, EnrollResponse{Status: StatusRejected, Reason: "the request body is not a valid enrollment"})
			return
		}
		// Anything after the one object is refused too.
		if _, err := dec.Token(); !errors.Is(err, io.EOF) {
			write(w, http.StatusBadRequest, EnrollResponse{Status: StatusRejected, Reason: "the request body is not a valid enrollment"})
			return
		}
		resp, err := c.Enroll(r.Context(), req)
		var le *LedgerError
		switch {
		case errors.Is(err, ErrBusy):
			write(w, http.StatusServiceUnavailable, EnrollResponse{Status: StatusUnavailable, Reason: "the controller is busy; retry"})
		case errors.As(err, &le):
			write(w, http.StatusServiceUnavailable, EnrollResponse{Status: StatusUnavailable, Reason: "the enrollment could not be recorded"})
		case resp.Status == StatusCommitted:
			write(w, http.StatusOK, resp)
		case resp.Status == StatusRejected:
			write(w, http.StatusUnprocessableEntity, resp)
		default:
			write(w, http.StatusServiceUnavailable, resp)
		}
	})
}

func write(w http.ResponseWriter, status int, body EnrollResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
