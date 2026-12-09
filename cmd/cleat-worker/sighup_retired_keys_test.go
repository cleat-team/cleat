package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4843: the SIGHUP reload carries the retired-key manifest. No database.
//
// reloadKeyRingsOnSIGHUP reloads the payload ring first and only then needs
// the worker registry (a database). Each test therefore makes step 2 fail
// deterministically -- CLEAT_SECRET_MASTER_KEY_VERSION set with no master key,
// engine.SecretKeyRingFromEnv refuses -- so step 1 runs for real and its log
// lines are observable, and the handler returns before touching a database.

const (
	haltLine   = "the secret master key configuration is unusable"
	revertLine = "reverted the payload ring after the secrets half refused"
	droppedMsg = "dropped a key version"
	readFail   = "failed to read the payload encryption key, keeping the live one"
	refusedMsg = "payload encryption key reload refused, keeping the live one"
)

type retiredEnv struct {
	dir      string
	manifest string
	w        *Worker
	pe       *engine.PayloadEncryption
	reload   *engine.ReloadableKeyRing
	log      *syncLogBuf
}

// newRetiredEnv boots a worker ring from current + (no previous) + the
// manifest listing the given lines. The manifest is set at boot: the flag is
// fixed for the process's life, so a worker can only re-read a manifest it
// started with.
func newRetiredEnv(t *testing.T, lines ...string) *retiredEnv {
	t.Helper()
	t.Setenv("CLEAT_SECRET_MASTER_KEY", "")
	t.Setenv("CLEAT_SECRET_MASTER_KEY_FILE", "")
	t.Setenv("CLEAT_SECRET_MASTER_KEY_VERSION", "7")
	t.Setenv("CLEAT_SECRET_MASTER_KEY_VERSION_FILE", "")
	dir := t.TempDir()
	cur := writeKeyBytes(t, dir, "cur.b64", sighupKey(0x20))
	for _, n := range []byte{3, 4, 5} {
		writeKeyBytes(t, dir, "k"+string('0'+n)+".b64", sighupKey(n))
	}
	m := writeManifest(t, dir, lines...)
	v := payloadKeyVersions{retiredFile: m}
	pe, r, err := loadPayloadEncryption(cur, "", v)
	if err != nil {
		t.Fatalf("boot: %v", err)
	}
	lb := &syncLogBuf{}
	return &retiredEnv{dir: dir, manifest: m, pe: pe, reload: r, log: lb, w: &Worker{
		id:             "retired-keys-test",
		ctx:            context.Background(),
		logger:         slog.New(slog.NewTextHandler(lb, nil)),
		payloadRing:    r,
		payloadKeyFile: cur, payloadKeyVersions: v,
	}}
}

func (e *retiredEnv) sealUnder(t *testing.T, v int, b byte) []byte {
	t.Helper()
	ct, err := ringOf(t, engine.VersionedKey{Version: v, Key: sighupKey(b)}).Encrypt(retiredTestTenant, []byte("p"))
	if err != nil {
		t.Fatal(err)
	}
	return ct
}

// rewriteManifest replaces the manifest atomically (sibling + rename).
func (e *retiredEnv) rewriteManifest(t *testing.T, lines ...string) {
	t.Helper()
	tmp := filepath.Join(e.dir, "retired.new")
	if err := os.WriteFile(tmp, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, e.manifest); err != nil {
		t.Fatal(err)
	}
}

func (e *retiredEnv) mustContain(t *testing.T, s string) {
	t.Helper()
	if !strings.Contains(e.log.String(), s) {
		t.Errorf("log lacks %q:\n%s", s, e.log.String())
	}
}

func (e *retiredEnv) mustNotContain(t *testing.T, s string) {
	t.Helper()
	if strings.Contains(e.log.String(), s) {
		t.Errorf("log has %q:\n%s", s, e.log.String())
	}
}

func TestReloadKeyRingsOnSIGHUP_RetiredListSurvivesReload(t *testing.T) {
	e := newRetiredEnv(t, "3 k3.b64", "4 k4.b64")
	e.w.reloadKeyRingsOnSIGHUP(context.Background())

	// Preconditions, so the absence below is not vacuous: step 1 accepted a
	// candidate (the revert only runs when the payload ring moved) and the
	// planned halt is what stopped the handler.
	e.mustContain(t, haltLine)
	e.mustContain(t, revertLine)
	// The load-bearing assertion: the candidate carried the retired list, so
	// nothing was dropped.
	e.mustNotContain(t, droppedMsg)

	// Pin the candidate directly with the worker's own bundle, the call the
	// handler makes. (The ring check below would also pass against the
	// reverted ring, so it is not the proof.)
	kr, err := loadPayloadKeyRing(e.w.payloadKeyFile, e.w.payloadKeyFilePrevious, e.w.payloadKeyVersions)
	if err != nil {
		t.Fatalf("candidate: %v", err)
	}
	for _, v := range []int{3, 4} {
		if _, ok := kr.Key(v); !ok {
			t.Errorf("candidate lacks retired v%d", v)
		}
	}
	if _, err := opensAs(e.pe, e.sealUnder(t, 4, 4)); err != nil {
		t.Errorf("v4 value no longer opens: %v", err)
	}
}

func TestReloadKeyRingsOnSIGHUP_ARetiredEntryRemovedIsDroppedAndSaidSo(t *testing.T) {
	e := newRetiredEnv(t, "3 k3.b64", "4 k4.b64")
	e.rewriteManifest(t, "3 k3.b64")
	e.w.reloadKeyRingsOnSIGHUP(context.Background())
	e.mustContain(t, droppedMsg)
	e.mustContain(t, "dropped_versions=[4]")
	e.mustContain(t, haltLine)
}

func TestRetiredKeys_RemovingAnEntryDropsTheKeyFromTheRing(t *testing.T) {
	e := newRetiredEnv(t, "3 k3.b64", "4 k4.b64")
	v3, v4 := e.sealUnder(t, 3, 3), e.sealUnder(t, 4, 4)
	e.rewriteManifest(t, "3 k3.b64")
	cand, err := loadPayloadKeyRing(e.w.payloadKeyFile, "", e.w.payloadKeyVersions)
	if err != nil {
		t.Fatalf("load candidate: %v", err)
	}
	res, err := e.reload.Reload(cand)
	if err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if !reflect.DeepEqual(res.Dropped, []int{4}) {
		t.Fatalf("Dropped = %v, want [4]", res.Dropped)
	}
	if _, err := opensAs(e.pe, v4); err == nil {
		t.Error("the dropped v4 value still opens")
	}
	if _, err := opensAs(e.pe, v3); err != nil {
		t.Errorf("v3 value stopped opening: %v", err)
	}
}

func TestRetiredKeys_AReloadCanAddARetiredKey(t *testing.T) {
	t.Run("add", func(t *testing.T) {
		e := newRetiredEnv(t, "3 k3.b64")
		v5 := e.sealUnder(t, 5, 5)
		if _, err := opensAs(e.pe, v5); err == nil {
			t.Fatal("precondition: v5 must not open before the reload")
		}
		e.rewriteManifest(t, "3 k3.b64", "5 k5.b64")
		cand, err := loadPayloadKeyRing(e.w.payloadKeyFile, "", e.w.payloadKeyVersions)
		if err != nil {
			t.Fatal(err)
		}
		res, err := e.reload.Reload(cand)
		if err != nil {
			t.Fatalf("Reload: %v", err)
		}
		if len(res.Dropped) != 0 {
			t.Errorf("Dropped = %v, want none", res.Dropped)
		}
		if form, err := opensAs(e.pe, v5); err != nil || form != engine.PayloadFormPreviousKey {
			t.Errorf("after the reload v5 opens as (%v, %v), want PayloadFormPreviousKey", form, err)
		}
	})
	t.Run("demote_previous_in_one_step", func(t *testing.T) {
		// The worker booted WITH a manifest (the flag is fixed at start): that
		// is the only way a SIGHUP can ever read one.
		dir := t.TempDir()
		a, b, c := sighupKey(0x0a), sighupKey(0x0b), sighupKey(0x0c)
		curF := writeKeyBytes(t, dir, "cur.b64", b)
		prevF := writeKeyBytes(t, dir, "prev.b64", a)
		writeKeyBytes(t, dir, "old.b64", sighupKey(9))
		writeKeyBytes(t, dir, "a.b64", a)
		curV := filepath.Join(dir, "cur.ver")
		prevV := filepath.Join(dir, "prev.ver")
		_ = os.WriteFile(curV, []byte("3"), 0o600)
		_ = os.WriteFile(prevV, []byte("2"), 0o600)
		m := writeManifest(t, dir, "1 old.b64")
		v := payloadKeyVersions{currentFile: curV, previousFile: prevV, retiredFile: m}
		pe, r, err := loadPayloadEncryption(curF, prevF, v)
		if err != nil {
			t.Fatalf("boot: %v", err)
		}
		sealA, _ := ringOf(t, engine.VersionedKey{Version: 2, Key: a}).Encrypt(retiredTestTenant, []byte("p"))
		sealB, _ := ringOf(t, engine.VersionedKey{Version: 3, Key: b}).Encrypt(retiredTestTenant, []byte("p"))

		// One edit per file, then the candidate: C current at 4, B previous at 3, A retired at 2.
		writeKeyBytes(t, dir, "cur.b64", c)
		writeKeyBytes(t, dir, "prev.b64", b)
		_ = os.WriteFile(curV, []byte("4"), 0o600)
		_ = os.WriteFile(prevV, []byte("3"), 0o600)
		writeManifest(t, dir, "1 old.b64", "2 a.b64")
		cand, err := loadPayloadKeyRing(curF, prevF, v)
		if err != nil {
			t.Fatalf("candidate: %v", err)
		}
		res, err := r.Reload(cand)
		if err != nil {
			t.Fatalf("Reload: %v", err)
		}
		if len(res.Dropped) != 0 {
			t.Errorf("Dropped = %v, want none", res.Dropped)
		}
		kr := r.Load()
		if kr.Current().Version != 4 || !reflect.DeepEqual(kr.Versions(), []int{1, 2, 3, 4}) {
			t.Errorf("current=%d versions=%v, want 4 and [1 2 3 4]", kr.Current().Version, kr.Versions())
		}
		for n, ct := range map[string][]byte{"A": sealA, "B": sealB} {
			if _, err := opensAs(pe, ct); err != nil {
				t.Errorf("value sealed under %s no longer opens: %v", n, err)
			}
		}
	})
}

func TestReloadKeyRingsOnSIGHUP_ARetiredKeyFileThatDisappearsIsRefused(t *testing.T) {
	e := newRetiredEnv(t, "3 k3.b64", "4 k4.b64")
	v4 := e.sealUnder(t, 4, 4)
	if err := os.Remove(filepath.Join(e.dir, "k4.b64")); err != nil {
		t.Fatal(err)
	}
	e.w.reloadKeyRingsOnSIGHUP(context.Background())
	e.mustContain(t, readFail)
	e.mustContain(t, "line 2")
	e.mustNotContain(t, haltLine) // step 1 returned first
	if got := e.reload.Load().Versions(); !reflect.DeepEqual(got, []int{2, 3, 4}) {
		t.Errorf("live versions = %v, want [2 3 4]", got)
	}
	if _, err := opensAs(e.pe, v4); err != nil {
		t.Errorf("v4 value stopped opening: %v", err)
	}
}

func TestReloadKeyRingsOnSIGHUP_ARetiredManifestThatDisappearsIsRefused(t *testing.T) {
	e := newRetiredEnv(t, "3 k3.b64", "4 k4.b64")
	if err := os.Remove(e.manifest); err != nil {
		t.Fatal(err)
	}
	e.w.reloadKeyRingsOnSIGHUP(context.Background())
	e.mustContain(t, readFail)
	e.mustNotContain(t, haltLine)
	if got := e.reload.Load().Versions(); !reflect.DeepEqual(got, []int{2, 3, 4}) {
		t.Errorf("live versions = %v, want [2 3 4]", got)
	}
}

func TestReloadKeyRingsOnSIGHUP_ARetiredKeyWhoseBytesChangeIsRefused(t *testing.T) {
	e := newRetiredEnv(t, "3 k3.b64", "4 k4.b64")
	v4 := e.sealUnder(t, 4, 4)
	writeKeyBytes(t, e.dir, "k4.b64", sighupKey(0x44))
	e.w.reloadKeyRingsOnSIGHUP(context.Background())
	e.mustContain(t, refusedMsg) // step 1 returned at the refusal
	e.mustNotContain(t, haltLine)
	if _, err := opensAs(e.pe, v4); err != nil {
		t.Errorf("old v4 value stopped opening: %v", err)
	}
}
