package contractsuite

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func hardRequireDialect(t *testing.T, d dialect) {
	t.Helper()
	if scratchDB(t, d) != "" {
		return
	}
	reason := d.env + " is unset"
	if d.name == "postgres" {
		reason += " and CLEAT_TEST_DB is unset"
	}
	skipDialect(t, d, reason)
}

func hardWaitForPhase(t *testing.T, c *client, w *workerProc, id, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	path := runPath(id) + "/query?key=phase"
	for {
		status, body, err := c.request(t, ctx, http.MethodGet, path, nil, "")
		var reply struct {
			Value string `json:"value"`
		}
		if err == nil && status == http.StatusOK {
			decodeReply(t, status, body, &reply)
			if reply.Value == want {
				return
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("run %s did not publish phase %q within 30s: last HTTP %d: %s (request error: %v)\n%s",
				id, want, status, body, err, w.logTail(40))
		case <-tick.C:
		}
	}
}

func hardStart(t *testing.T, c *client, name string) string {
	t.Helper()
	status, id, _, body := c.start(t, name, map[string]string{"value": name}, startOpts{})
	if status != http.StatusCreated || id == "" {
		t.Fatalf("start %s returned HTTP %d and id %q, want 201 and an id: %s", name, status, id, body)
	}
	return id
}

func hardWaitForDone(t *testing.T, c *client, w *workerProc, id string, budget time.Duration) runWire {
	t.Helper()
	run := c.waitForTerminal(t, id, budget)
	if run.Status != "done" {
		t.Fatalf("run %s settled as %q, want done: %s (%s)\n%s", id, run.Status, run.Error, run.ErrorCode, w.logTail(40))
	}
	return run
}
