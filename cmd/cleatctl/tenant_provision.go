package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/google/uuid"
)

const (
	tenantUnsaved = "a key was issued but NOT saved; do not confirm it; it lapses in 15 minutes; run the same command again: the repeat revokes the unsaved key and issues a new one"
	tenantNoReply = "no usable reply; a key may have been issued but none was saved; run the same command again: for a tenant with no confirmed key the repeat revokes any key issued and issues a new one"
)

type tenantProvisionRequest struct {
	TenantID    string `json:"tenant_id"`
	Name        string `json:"name,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	OrgID       string `json:"org_id,omitempty"`
	OrgName     string `json:"org_name,omitempty"`
	Key         struct {
		Description string `json:"description,omitempty"`
	} `json:"key"`
}

func canonicalTenantUUID(raw string) string {
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil {
		return ""
	}
	return id.String()
}

func tenantHTTPFlags(name string, stderr io.Writer) (fs *flag.FlagSet, workerURL, tenantID *string) {
	fs = flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	workerURL = fs.String("worker-url", "", "worker HTTP(S) base URL (defaults to CLEAT_URL)")
	*workerURL = os.Getenv("CLEAT_URL")
	tenantID = fs.String("tenant-id", "", "tenant UUID (required)")
	fs.Usage = func() {
		fmt.Fprintf(stderr, "Usage: cleatctl %s [flags]\n", name)
		fs.SetOutput(stderr)
		fs.PrintDefaults()
		fs.SetOutput(io.Discard)
	}
	return fs, workerURL, tenantID
}

// The flag package includes user-supplied values in parse errors.
func parseTenantHTTPFlags(fs *flag.FlagSet, args []string, stderr io.Writer) (int, bool) {
	err := fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return 0, false
	}
	if err != nil || fs.NArg() != 0 {
		fmt.Fprintf(stderr, "invalid arguments; see cleatctl %s --help\n", fs.Name())
		return 2, false
	}
	return 0, true
}

func runProvisionTenant(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return provisionTenantWithSaveOps(ctx, args, stdout, stderr, tenantKeyOSOps())
}

func provisionTenantWithSaveOps(ctx context.Context, args []string, stdout, stderr io.Writer, ops tenantKeySaveOps) int {
	fs, workerURL, tenantID := tenantHTTPFlags("provision-tenant", stderr)
	var req tenantProvisionRequest
	fs.StringVar(&req.Name, "name", "", "unique tenant name (defaults to the tenant ID)")
	fs.StringVar(&req.DisplayName, "display-name", "", "tenant display name")
	fs.StringVar(&req.OrgID, "org-id", "", "existing organization UUID")
	fs.StringVar(&req.OrgName, "org-name", "", "organization name to find or create")
	fs.StringVar(&req.Key.Description, "key-description", "", "description for the provisional key")
	keyOut := fs.String("key-out", "", "new file for the provisional key (required)")
	if code, ok := parseTenantHTTPFlags(fs, args, stderr); !ok {
		return code
	}
	req.TenantID = canonicalTenantUUID(*tenantID)
	if req.TenantID == "" || *keyOut == "" {
		fmt.Fprintln(stderr, "--tenant-id (a non-nil UUID) and --key-out are required")
		return 2
	}
	req.OrgName = strings.TrimSpace(req.OrgName)
	if (req.OrgID == "") == (req.OrgName == "") {
		fmt.Fprintln(stderr, "give exactly one of --org-id and --org-name")
		return 2
	}
	if req.OrgID != "" {
		req.OrgID = canonicalTenantUUID(req.OrgID)
		if req.OrgID == "" {
			fmt.Fprintln(stderr, "--org-id must be a non-nil UUID")
			return 2
		}
	}
	client, err := newTenantProvisionClient(*workerURL)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	r, err := reserveTenantKeyFile(*keyOut)
	if errors.Is(err, os.ErrExist) {
		if _, err := readTenantKeyFile(*keyOut); err == nil {
			fmt.Fprintf(stderr, "key output path %q already contains a complete key file; it may hold the only copy of an unconfirmed key. Confirm it with confirm-tenant --key-file or move it; a new provision for that tenant would revoke the unconfirmed key\n", *keyOut)
		} else {
			fmt.Fprintf(stderr, "key output path %q already exists and is incomplete; an earlier run may not have finished writing. Check the path, then remove the incomplete file and run again\n", *keyOut)
		}
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s %q\n", err, *keyOut)
		if r != nil {
			r.cleanup(true, stderr)
		}
		return 1
	}
	status, body, postErr := client.post(ctx, tenantProvisionRoute, req)
	if (status >= 400 && status < 500) || status == http.StatusNotImplemented {
		r.cleanup(true, stderr)
		fmt.Fprintf(stderr, "worker returned HTTP %d: %s\n", status, tenantRefusal(status, body, false))
		return 1
	}
	outcome, key, usable := decodeTenantProvision(status, body, req.TenantID)
	if postErr != nil || !usable {
		r.cleanup(true, stderr)
		fmt.Fprintln(stderr, tenantNoReply)
		return 4
	}
	if key == nil {
		r.cleanup(true, stderr)
		fmt.Fprintln(stdout, "tenant exists with a confirmed key; nothing written")
		return 0
	}
	if err := r.save(*key, ops); err != nil {
		r.cleanup(false, stderr)
		fmt.Fprintf(stderr, "%s %q\n%s\n", err, *keyOut, tenantUnsaved)
		return 3
	}
	fmt.Fprintf(stdout, "tenant %s, key %s, outcome %s\n", key.TenantID, key.KeyID, outcome)
	fmt.Fprintf(stdout, "cleatctl confirm-tenant --tenant-id %s --key-file %s --worker-url %s\n",
		key.TenantID, tenantShellQuote(*keyOut), tenantShellQuote(client.base.String()))
	return 0
}

func tenantShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func decodeTenantProvision(status int, body []byte, tenantID string) (string, *tenantKeyFile, bool) {
	var reply struct {
		Outcome string `json:"outcome"`
		Tenant  struct {
			ID string `json:"tenant_id"`
		} `json:"tenant"`
		Key json.RawMessage `json:"key"`
	}
	if json.Unmarshal(body, &reply) != nil || canonicalTenantUUID(reply.Tenant.ID) != tenantID {
		return "", nil, false
	}
	created := status == http.StatusCreated && reply.Outcome == "created"
	replayed := status == http.StatusOK && reply.Outcome == "replayed"
	if !created && !replayed {
		return "", nil, false
	}
	if reply.Key == nil {
		return reply.Outcome, nil, replayed
	}
	var issued struct {
		KeyID       string `json:"key_id"`
		Secret      string `json:"secret"`
		Provisional bool   `json:"provisional"`
	}
	if json.Unmarshal(reply.Key, &issued) != nil || !issued.Provisional ||
		strings.TrimSpace(issued.Secret) == "" {
		return "", nil, false
	}
	keyID := canonicalTenantUUID(issued.KeyID)
	if keyID == "" {
		return "", nil, false
	}
	key := &tenantKeyFile{TenantID: tenantID, KeyID: keyID, Secret: issued.Secret}
	encoded, err := encodeTenantKeyFile(*key)
	if err != nil || len(encoded) > tenantKeyFileLimit {
		return "", nil, false
	}
	return reply.Outcome, key, true
}

func runConfirmTenant(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, workerURL, tenantID := tenantHTTPFlags("confirm-tenant", stderr)
	keyPath := fs.String("key-file", "", "saved provisional key file (required)")
	if code, ok := parseTenantHTTPFlags(fs, args, stderr); !ok {
		return code
	}
	id := canonicalTenantUUID(*tenantID)
	if id == "" || *keyPath == "" {
		fmt.Fprintln(stderr, "--tenant-id (a non-nil UUID) and --key-file are required")
		return 2
	}
	client, err := newTenantProvisionClient(*workerURL)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	key, err := readTenantKeyFile(*keyPath)
	if err != nil {
		fmt.Fprintf(stderr, "%s %q\n", err, *keyPath)
		return 2
	}
	if id != key.TenantID {
		fmt.Fprintln(stderr, "--tenant-id does not match the saved key file")
		return 2
	}
	status, body, err := client.post(ctx, tenantProvisionRoute+"/"+id+"/confirm", struct {
		KeyID string `json:"key_id"`
	}{KeyID: key.KeyID})
	if status != 0 && status != http.StatusOK {
		fmt.Fprintf(stderr, "worker returned HTTP %d: %s\n", status, tenantRefusal(status, body, true))
		return 1
	}
	var reply struct {
		TenantID         string `json:"tenant_id"`
		KeyID            string `json:"key_id"`
		Confirmed        *int64 `json:"confirmed"`
		AlreadyConfirmed *bool  `json:"already_confirmed"`
	}
	if err != nil || json.Unmarshal(body, &reply) != nil ||
		canonicalTenantUUID(reply.TenantID) != id || canonicalTenantUUID(reply.KeyID) != key.KeyID ||
		reply.Confirmed == nil || reply.AlreadyConfirmed == nil ||
		(*reply.AlreadyConfirmed && *reply.Confirmed != 0) ||
		(!*reply.AlreadyConfirmed && *reply.Confirmed != 1) {
		fmt.Fprintln(stderr, "no usable confirmation reply; the saved key file was retained")
		return 1
	}
	if *reply.AlreadyConfirmed {
		fmt.Fprintln(stdout, "tenant key already confirmed")
	} else {
		fmt.Fprintln(stdout, "tenant key confirmed")
	}
	return 0
}
