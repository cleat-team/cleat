//go:build chaos

package chaos

import (
	"bytes"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// The two calls a test needs to deliver a signal to a worker the way a client does. They lived in the timing rows' file, behind the `timing` tag; the at-capacity wake row that runs on a
// pull request (cleat#4476) needs them without it.

// apiKeyBudget is how long apiKey waits for the first worker to finish migrating.
const apiKeyBudget = 60 * time.Second

// signalOverHTTP delivers the signal through the worker's own API, the way a client does, so the store it writes through is the production one with its notify channel.
func signalOverHTTP(addr, key, run, name string) error {
	body := fmt.Sprintf(`{"signal_name":%q,"payload":"{}"}`, name)
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/api/workflows/"+run+"/signal", bytes.NewBufferString(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("POST signal: HTTP %d", resp.StatusCode)
	}
	return nil
}

// apiKey mints a key for the default tenant, the way tests/typescript does: the worker binary's own --generate-api-key against the app DSN. It needs the schema, which a worker applies at
// start (--migrate-on-start), so it is retried until the first worker has finished migrating.
func apiKey(t *testing.T, bin string) string {
	t.Helper()
	const defaultTenant = "00000000-0000-0000-0000-000000000000"
	var last string
	for deadline := time.Now().Add(apiKeyBudget); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		out, err := exec.Command(bin, "--driver=postgres", "--db="+appDSN(t), "--generate-api-key="+defaultTenant).CombinedOutput()
		last = string(out)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(line, "Key:") {
				if f := strings.Fields(line); len(f) == 2 {
					return f[1]
				}
			}
		}
	}
	t.Fatalf("UNMEASURED: no API key could be minted for the signal calls:\n%s", last)
	return ""
}
