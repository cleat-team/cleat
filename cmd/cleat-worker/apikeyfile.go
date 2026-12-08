package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"strings"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
)

// --api-key-file: the worker owns its tenant API key.
//
// Before this, a worker started with no key printed an auto-generated one into
// its log, so a compose stack had to mint a key before the worker started and
// every app had to grep the log for it (cleat#4549). The flag makes the worker
// read the file when it exists, create it mode 0600 when it does not, and never
// print the value.
//
// The value is a PRESENCE SIGNAL in this process in the sense that the worker
// never authenticates with it: it writes it for the apps that read the same
// path, reads it once at startup, and verifies it against the database. Nothing
// re-reads it on SIGHUP (unlike the payload/secret key rings in
// sighup_reload.go), so a rotated file needs a restart.

const apiKeyFileMode os.FileMode = 0o600

// apiKeyFileMaxBytes caps the read: a tenant key is 73 characters, so anything
// this big is not one.
const apiKeyFileMaxBytes = 4096

// readAPIKeyFile reads a key file. POSIX permissions only: 0600 or stricter,
// so any group or other bit is refused rather than ignored.
//
// Stat follows symlinks on purpose: a Kubernetes Secret is a file behind the
// ..data symlink. A path that is not a regular file after following links --
// a directory, a device -- is refused.
func readAPIKeyFile(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("stat API key file %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("API key file %q is not a regular file", path)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return "", fmt.Errorf("API key file %q is readable by group or other (mode %04o): make it 0600 or stricter (chmod 600 %s)", path, perm, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open API key file %q: %w", path, err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, apiKeyFileMaxBytes+1))
	if err != nil {
		return "", fmt.Errorf("read API key file %q: %w", path, err)
	}
	if len(b) > apiKeyFileMaxBytes {
		return "", fmt.Errorf("API key file %q is larger than %d bytes; a tenant API key is 73 characters, so this is not one", path, apiKeyFileMaxBytes)
	}
	// The consumer trims all whitespace (the fullstack proxy's os.ReadFile +
	// strings.TrimSpace, and $(cat path) in a shell), so the liveness check
	// below has to hash the same bytes the consumer will present.
	key := strings.TrimSpace(string(b))
	if key == "" {
		return "", fmt.Errorf("API key file %q is empty or holds only whitespace", path)
	}
	return key, nil
}

// createAPIKeyFile writes key to path with exactly 0600 and never replaces a
// file another process created.
//
// O_EXCL is what makes one writer win the startup race: the loser exits asking
// for a restart, which then finds the file and uses it.
func createAPIKeyFile(path, key string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, apiKeyFileMode)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("API key file %q was created by another process while this worker started; restart the worker, which will use it", path)
		}
		return fmt.Errorf("create API key file %q: %w", path, err)
	}
	// O_CREATE's mode is masked by the process umask, so under a 0077 or 0200
	// umask the file would be narrower than 0600 -- or, worse for a reader, 0600
	// would not be the documented mode. Chmod it, which the umask does not touch.
	if err := f.Chmod(apiKeyFileMode); err != nil {
		f.Close()
		os.Remove(path)
		return fmt.Errorf("set mode %04o on API key file %q: %w", apiKeyFileMode, path, err)
	}
	if _, err := f.WriteString(key); err != nil {
		f.Close()
		os.Remove(path)
		return fmt.Errorf("write API key file %q: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(path)
		return fmt.Errorf("sync API key file %q: %w", path, err)
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return fmt.Errorf("close API key file %q: %w", path, err)
	}
	return nil
}

// createStartupAPIKeyFile mints, registers and then writes the key. Registering
// before creating is deliberate: a crash in between leaves an unreferenced live
// key (harmless) rather than a file whose key authenticates nowhere.
//
// generate, register and out are injected so a database-free test can drive the
// real ordering and assert the notice names the path and never the key.
func createStartupAPIKeyFile(ctx context.Context, path string,
	generate func() string,
	register func(context.Context, string) error,
	out io.Writer) (string, error) {
	key := generate()
	if err := register(ctx, key); err != nil {
		return "", fmt.Errorf("register the API key for %q: %w", path, err)
	}
	if err := createAPIKeyFile(path, key); err != nil {
		return "", err
	}
	fmt.Fprintf(out, "Created a tenant API key in %s (mode 0600). The key is not printed; read it from that file.\n", path)
	return key, nil
}

// reportAPIKeyFileLiveness asks the database the same question the API's auth
// middleware asks of a bearer token: does this key resolve to a live row, and
// to which tenant? It is the diagnostic for a file whose key was revoked, has
// expired, or was restored away -- every app reading the same file would
// otherwise get 401 with nothing in the worker's log to explain it.
//
// It never logs the value, never registers anything and is never fatal: a
// database restore must not brick a worker, and the file is only one of the keys
// the API accepts.
//
// The hash comes from auth.HashAPIKey, the exported door to auth's sha256Hash
// (auth/middleware.go) -- the sink whose CodeQL go/weak-sensitive-data-hashing
// alert was reviewed and dismissed -- so this call site adds no second static
// analysis finding of its own. The lookup itself goes through the exported
// ResolveTenantFromAPIKey (auth/tenant_store.go), so the live-key semantics --
// the disabled and expiry clauses, the per-dialect table, RLS and session
// context -- cannot drift from the request path either.
func reportAPIKeyFileLiveness(ctx context.Context, path, key, workerID string,
	workerTenant uuid.UUID,
	resolve func(context.Context, []byte) (uuid.UUID, error),
	logger *slog.Logger) {
	tenant, err := resolve(ctx, auth.HashAPIKey(key))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		logger.ErrorContext(ctx,
			"the API key in the file does not resolve: it was revoked or has expired, or this database never had it (a restore?). Every app reading this file will get 401. Mint a new key with cleat-worker --generate-api-key <tenant> and write it to the path, or delete the file and restart, which makes the worker create and register one",
			"worker_id", workerID, "path", path)
	case err != nil:
		logger.WarnContext(ctx,
			"cannot check the API key in the file against the database; it may or may not resolve",
			"worker_id", workerID, "path", path, "error", err)
	case tenant != workerTenant:
		logger.ErrorContext(ctx,
			"the API key in the file belongs to a different tenant, so every app reading this file acts as that tenant",
			"worker_id", workerID, "path", path, "file_tenant", tenant, "worker_tenant", workerTenant)
	default:
		logger.InfoContext(ctx,
			"using the tenant API key in the file; it resolves to this worker's tenant",
			"worker_id", workerID, "path", path)
	}
}

// printAutoGeneratedKeyBanner is the legacy (no-flag) startup banner, factored
// out of main() so a test can assert both that the key IS in it and that the
// not-for-production line is present. The auto-generated value appearing in a
// log is exactly what --api-key-file exists to replace.
func printAutoGeneratedKeyBanner(w io.Writer, key string, tenantID uuid.UUID) {
	fmt.Fprintln(w)
	fmt.Fprintln(w, "=== CLEAT API KEY (auto-generated — no keys were configured) ===")
	fmt.Fprintf(w, "Key:       %s\n", key)
	fmt.Fprintf(w, "Tenant ID: %s\n", tenantID)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Store this key securely. It will NOT be shown again.")
	fmt.Fprintf(w, "Use it in the Authorization header: Authorization: Bearer %s\n", key)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "NOT FOR PRODUCTION: the key above is in this log. Use --api-key-file to have the worker keep it in a 0600 file instead.")
}
