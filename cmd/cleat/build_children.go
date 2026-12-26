package main

// Child workflow version resolution for `cleat build` (cleat#4937): through the
// database or a worker, saying which, and needing neither when there is nothing
// to resolve.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/wasm"
)

var openBuildDB = openPostgresDB  // test seam; sql.Open stays in db.go only
var buildDBConnStr = getDBConnStr // test seam

// resolveBuildChildVersions resolves child workflow versions for a build.
// Priority: 1) the selected target (a worker, or the database through a
// tenant-scoped store), writing cleat.lock; 2) an existing cleat.lock;
// 3) warn and return nil (dynamic runtime resolution).
func resolveBuildChildVersions(children map[string]bool, channel string, jsonOut bool) map[string]int {
	var stdout io.Writer = os.Stdout
	if jsonOut {
		stdout = io.Discard
	}
	t := currentBuildTarget(os.Stderr)
	res, err := resolveBuildChildVersionsE(context.Background(), t, children, channel, jsonOut, stdout, os.Stderr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	return res
}

func usableLock() *wasm.LockFile {
	if lf, err := wasm.ReadLockFile("."); err == nil && (lf.Version == wasm.LockFileVersion || lf.Version == 1) {
		return lf
	}
	return nil
}

// resolveBuildChildVersionsE writes only to its stdout/stderr parameters and
// never exits. On any error nothing is written to cleat.lock.
func resolveBuildChildVersionsE(ctx context.Context, t cliTarget, children map[string]bool, channel string, jsonOut bool, stdout, stderr io.Writer) (map[string]int, error) {
	// With nothing to resolve, or no target, read the lock: no URL, key, tenant
	// or DSN is validated, so a childless build with a misconfigured ambient
	// CLEAT_API completes as it always did.
	if t.Kind == targetNone || len(children) == 0 {
		if lf := usableLock(); lf != nil {
			result := make(map[string]int, len(lf.Entries))
			for name, entry := range lf.Entries {
				result[name] = entry.Version
			}
			fmt.Fprintf(stdout, "  Read %s (%d child workflow version(s))\n", wasm.LockFileName, len(result))
			return result, nil
		}
		if len(children) == 0 {
			// Only a frozen build gets here with nothing found. Say what the scan
			// cannot see rather than imply it found children it could not pin.
			fmt.Fprintf(stderr, "  Warning: --channel frozen found no child workflow in this package and there is no %s. "+
				"A child started from an imported package is not visible to the build and will NOT be pinned.\n", wasm.LockFileName)
			return nil, nil
		}
		fmt.Fprintf(stderr, "  Warning: no %s and no target (--db or --worker-url). Child workflow versions will be resolved dynamically at runtime.\n", wasm.LockFileName)
		return nil, nil
	}

	var resolved map[string]int
	var pinned []string
	switch t.Kind {
	case targetDatabase:
		fmt.Fprintf(stderr, "  Resolving %d child workflow version(s) (channel %s) from the database named by %s\n", len(children), channel, t.Source)
		r, err := resolveChildrenFromDatabase(ctx, t, children, channel)
		if err != nil {
			return nil, err
		}
		resolved = r
	case targetWorker:
		if err := refuseTenantOnWorker(explicitGlobalFlags, os.Getenv, stderr); err != nil {
			return nil, err
		}
		c, err := newWorkerClient(t.WorkerURL, os.Getenv, os.ReadFile)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(stderr, "  Resolving %d child workflow version(s) (channel %s) from the worker at %s\n", len(children), channel, c.baseText())
		r, cannot, err := resolveChildVersionsOverWorker(ctx, c, children, channel)
		if err != nil {
			return nil, err
		}
		resolved = r
		pinned, err = keepLockPins(t, cannot, channel, resolved, stderr)
		if err != nil {
			return nil, err
		}
	}
	return writeMergedLock(resolved, pinned, channel, jsonOut, stdout, stderr), nil
}

func resolveChildrenFromDatabase(ctx context.Context, t cliTarget, children map[string]bool, channel string) (map[string]int, error) {
	connStr := buildDBConnStr()
	if connStr == "" {
		return nil, fmt.Errorf("%s selected the database but produced no connection string", t.Source)
	}
	wrap := func(err error) error {
		return fmt.Errorf("the database named by %s: %s", t.Source, redactDSN(err.Error(), connStr))
	}
	tenantID := buildTenantID
	if tenantID == "" {
		tenantID = os.Getenv("CLEAT_TENANT_ID")
	}
	if tenantID == "" {
		tenantID = engine.DefaultTenantUUID
	}
	db, err := openBuildDB(connStr)
	if err != nil {
		return nil, wrap(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	store := engine.NewPostgresStore(db).WithTenant(tenantID)
	resolved, err := resolveChildVersionsFromStore(ctx, store, children, channel)
	if err != nil {
		return nil, wrap(err)
	}
	return resolved, nil
}

// redactDSN replaces every occurrence of the DSN, and of its password, with ***.
func redactDSN(text, connStr string) string {
	if connStr == "" {
		return text
	}
	text = strings.ReplaceAll(text, connStr, "***")
	if u, err := url.Parse(connStr); err == nil && u.User != nil {
		if pw, ok := u.User.Password(); ok && pw != "" {
			text = strings.ReplaceAll(text, pw, "***")
		}
	}
	return text
}

// writeMergedLock merges resolved into the cleat.lock that is there, not
// writing from the scan alone (cleat#3508): the scan reads only this workflow's
// own package, so a child started from an imported package is in the lock only
// because someone added it by hand. Names in pinned are absent from resolved,
// so their entries are kept byte for byte.
func writeMergedLock(resolved map[string]int, pinned []string, channel string, jsonOut bool, stdout, stderr io.Writer) map[string]int {
	if resolved == nil {
		resolved = map[string]int{}
	}
	existing := usableLock()
	entries, kept := mergeLockEntries(existing, resolved)
	isPinned := map[string]bool{}
	for _, n := range pinned {
		isPinned[n] = true
	}
	var report []string
	for _, n := range kept {
		if !isPinned[n] {
			report = append(report, n)
		}
	}
	if len(report) > 0 {
		fmt.Fprintf(stderr, "  Kept %d %s entr%s the scan did not find: %s\n",
			len(report), wasm.LockFileName, map[bool]string{true: "y", false: "ies"}[len(report) == 1], strings.Join(report, ", "))
	}
	for _, name := range kept {
		resolved[name] = entries[name].Version
	}
	lf := &wasm.LockFile{Version: wasm.LockFileVersion, Policy: channel, Entries: entries}
	if err := wasm.WriteLockFile(".", lf); err != nil {
		fmt.Fprintf(stderr, "  Warning: could not write %s: %v\n", wasm.LockFileName, err)
	} else if !jsonOut {
		fmt.Fprintf(stdout, "  Wrote %s (%d child workflow version(s))\n", wasm.LockFileName, len(entries))
	}
	return resolved
}

// unresolvable is a child the worker cannot resolve BY NAME. Only two causes
// qualify: the name is not addressable, or the tags route answered 404 while
// /api/versions/{name} lists versions (an internal definition, cleat#1986).
// Every other failure is an error.
type unresolvable struct {
	Name, Reason string
	Internal     bool // cured by --channel latest
}

func latestOverWorker(ctx context.Context, c *workerClient, name string) (int, error) {
	best, _, err := latestAndInternalOverWorker(ctx, c, name)
	return best, err
}

// latestAndInternalOverWorker also reports whether ANY listed version is
// internal: the worker answers the name-scoped tags route 404 exactly then
// (cmd/cleat-worker/server.go, the exposure check over every version).
func latestAndInternalOverWorker(ctx context.Context, c *workerClient, name string) (best int, anyInternal bool, err error) {
	var vs []struct {
		Version    int     `json:"version"`
		DisabledAt *string `json:"disabled_at"`
		Exposure   string  `json:"exposure"`
	}
	if err := c.do(ctx, "GET", []string{"api", "versions", name}, nil, &vs); err != nil {
		return 0, false, err
	}
	for _, v := range vs {
		if v.Exposure == "internal" {
			anyInternal = true
		}
		if v.DisabledAt == nil && v.Version > best {
			best = v.Version
		}
	}
	return best, anyInternal, nil
}

func resolveChildVersionsOverWorker(ctx context.Context, c *workerClient, children map[string]bool, channel string) (map[string]int, []unresolvable, error) {
	names := make([]string, 0, len(children))
	for n := range children {
		names = append(names, n)
	}
	sort.Strings(names)
	resolved := map[string]int{}
	var cannot []unresolvable
	noVersions := func(n string) error {
		return fmt.Errorf("child workflow %q has no non-deprecated versions deployed", n)
	}
	for _, name := range names {
		if why := workerAddressable(name, true); why != "" {
			cannot = append(cannot, unresolvable{Name: name, Reason: why})
			continue
		}
		if channel == "" || channel == "latest" {
			v, err := latestOverWorker(ctx, c, name)
			if err != nil {
				return nil, nil, fmt.Errorf("resolve child %q: %w", name, err)
			}
			if v == 0 {
				return nil, nil, noVersions(name)
			}
			resolved[name] = v
			continue
		}
		var tags map[string]int
		err := c.do(ctx, "GET", []string{"api", "workflows", name, "tags"}, nil, &tags)
		var he *workerHTTPError
		switch {
		case err == nil && tags == nil:
			// A 200 whose body is null is not "tag absent": the worker returns an
			// object, so this is a malformed reply, never a reason to fall back.
			return nil, nil, fmt.Errorf("resolve child %q: the worker's tags reply was not an object", name)
		case err == nil:
			if v, ok := tags[channel]; ok {
				resolved[name] = v
				continue
			}
			// Confirmed absent: the latest rule, as the database path does.
			v, err := latestOverWorker(ctx, c, name)
			if err != nil {
				return nil, nil, fmt.Errorf("resolve child %q: %w", name, err)
			}
			if v == 0 {
				return nil, nil, noVersions(name)
			}
			resolved[name] = v
		case errors.As(err, &he) && he.Status == 404:
			v, internal, lerr := latestAndInternalOverWorker(ctx, c, name)
			if lerr != nil {
				return nil, nil, fmt.Errorf("resolve child %q: %w", name, lerr)
			}
			if v == 0 {
				return nil, nil, noVersions(name)
			}
			if !internal {
				// A 404 with no internal version listed is not the worker's
				// exposure refusal (a proxy, say): the lock's pin says nothing
				// about this target's channel, so do not keep it.
				return nil, nil, fmt.Errorf("resolve child %q: %w (no listed version is internal, so this is not the worker's exposure refusal and a committed pin is not kept)", name, err)
			}
			cannot = append(cannot, unresolvable{Name: name, Internal: true,
				Reason: fmt.Sprintf("the worker does not serve its channel tags: a definition with an internal version is not readable by name (cleat#1986, #%d)", issueInternalChildTags)})
		default:
			return nil, nil, fmt.Errorf("resolve child %q: %w", name, err)
		}
	}
	return resolved, cannot, nil
}

// keepLockPins keeps an existing cleat.lock pin for each child the worker
// cannot resolve, with a note, and refuses for any with no pin. A 5xx, 401,
// decode error or redirect never reaches here: those say nothing about whether
// the worker's answer would differ from the lock's.
func keepLockPins(t cliTarget, cannot []unresolvable, channel string, resolved map[string]int, stderr io.Writer) ([]string, error) {
	if len(cannot) == 0 {
		return nil, nil
	}
	lf := usableLock()
	var pinned []string
	var missing []unresolvable
	for _, u := range cannot {
		if lf != nil {
			if e, ok := lf.Entries[u.Name]; ok {
				fmt.Fprintf(stderr, "  Note: kept cleat.lock's pin for %q (version %d): the worker cannot resolve it: %s\n", u.Name, e.Version, u.Reason)
				pinned = append(pinned, u.Name)
				continue
			}
		}
		missing = append(missing, u)
	}
	if len(missing) == 0 {
		return pinned, nil
	}
	sort.Slice(missing, func(i, j int) bool { return missing[i].Name < missing[j].Name })
	var parts []string
	curable := true
	for _, u := range missing {
		parts = append(parts, fmt.Sprintf("%q (%s)", u.Name, u.Reason))
		if !u.Internal {
			curable = false
		}
	}
	msg := fmt.Sprintf("child workflow(s) the worker cannot resolve and cleat.lock does not pin: %s.\n"+
		"Add a pin for each to cleat.lock ({\"version\": 2, \"entries\": {%q: {\"version\": N}}}; an existing pin is used as is)",
		strings.Join(parts, ", "), missing[0].Name)
	if curable && channel != "latest" {
		msg += ", build with --channel latest"
	}
	msg += ", or resolve through the database with --db."
	if t.Source == "CLEAT_API" {
		msg += " Or unset CLEAT_API to build from cleat.lock alone, as before."
	}
	return nil, errors.New(msg)
}
