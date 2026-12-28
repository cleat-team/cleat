package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
)

// resume-drained is the back-out of a drained suspend (cleat#3552 S5c-2b): POST
// /api/admin/tenants/{tenant}/resume-drained with the incarnation the caller suspended. The worker resumes the
// tenant only if it is still that incarnation, compared on the locked row, and moves its fence.
//
// It is an HTTP verb, dispatched before the DSN check like provision-tenant and confirm-tenant, and it needs an
// ADMIN operator credential (CLEAT_API_KEY or CLEAT_API_KEY_FILE): the route is not admitted to a provision key.
//
// IT PRINTS ONE JSON OBJECT, `{status, detail, guarded, fence, incarnation}`, with a null for each field the
// reply did not carry, and exits 0 only on a 200 whose reply says `"guarded": true`. The field is the point.
// A worker that has no such route answers 404 {"error":"not found"} with no `guarded` and has done nothing, and
// a reply that looked like success without it would be a caller believing a tenant was resumed that is still
// suspended. So an unguarded reply prints `"guarded": false` and exits non-zero, whatever its status. The reply
// is printed on a refusal too (409 incarnation_moved, for one), because the caller's next step depends on which.

const resumeDrainedUsage = `usage: cleatctl resume-drained <tenant-id> --incarnation <n> [--worker-url <url>]

Resume a tenant that was suspended with suspend-drained, only if it is still the incarnation <n>.
Prints one JSON object {status, detail, guarded, fence, incarnation}; exits 0 only on a guarded 200.
Needs an admin operator credential in CLEAT_API_KEY or CLEAT_API_KEY_FILE.`

var detailName = regexp.MustCompile(`^[a-z_]{1,64}$`)

type resumeDrainedPrinted struct {
	Status      int     `json:"status"`
	Detail      *string `json:"detail"`
	Guarded     bool    `json:"guarded"`
	Fence       *int64  `json:"fence"`
	Incarnation *int64  `json:"incarnation"`
}

func runResumeDrained(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("resume-drained", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	workerURL := fs.String("worker-url", os.Getenv("CLEAT_URL"), "worker HTTP(S) base URL (defaults to CLEAT_URL)")
	incarnation := fs.Int64("incarnation", 0, "the incarnation the drained suspend was made against (required, positive)")
	operands, err := parseFlagsAnywhere(fs, args)
	if err != nil {
		// The flag package puts user-supplied values in its errors; say only where the usage is.
		fmt.Fprintln(stderr, "invalid arguments")
		fmt.Fprintln(stderr, resumeDrainedUsage)
		return 2
	}
	if len(operands) != 1 || canonicalTenantUUID(operands[0]) == "" || *incarnation <= 0 {
		fmt.Fprintln(stderr, "a tenant id (a non-nil UUID) and a positive --incarnation are required")
		fmt.Fprintln(stderr, resumeDrainedUsage)
		return 2
	}
	id := canonicalTenantUUID(operands[0])
	client, err := newTenantProvisionClient(*workerURL)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	status, body, err := client.post(ctx, tenantProvisionRoute+"/"+id+"/resume-drained", struct {
		Incarnation int64 `json:"incarnation"`
	}{*incarnation})
	if err != nil && status == 0 {
		fmt.Fprintln(stderr, err)
		return 1
	}

	out := resumeDrainedPrinted{Status: status}
	var reply struct {
		Detail      *string `json:"detail"`
		Guarded     *bool   `json:"guarded"`
		Fence       *int64  `json:"fence"`
		Incarnation *int64  `json:"incarnation"`
	}
	if json.Unmarshal(body, &reply) == nil {
		// Worker error text can contain arbitrary data: only a machine name is echoed.
		if reply.Detail != nil && detailName.MatchString(*reply.Detail) {
			out.Detail = reply.Detail
		}
		out.Guarded = reply.Guarded != nil && *reply.Guarded
		out.Fence, out.Incarnation = reply.Fence, reply.Incarnation
	}
	printed, _ := json.Marshal(out)
	fmt.Fprintln(stdout, string(printed))
	if status == http.StatusOK && out.Guarded && out.Fence != nil && out.Incarnation != nil {
		return 0
	}
	if !out.Guarded {
		fmt.Fprintln(stderr, "the reply is not marked guarded: this worker may not have the route, and nothing was resumed")
	}
	return 1
}
