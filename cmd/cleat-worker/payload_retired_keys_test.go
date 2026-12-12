package main

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/internal/tenantctx"
	"github.com/google/uuid"
)

// cleat#4843: the worker loads an open-only list of retired payload keys.
// No database, no container: every key is a generated 32-byte value.

const retiredTestTenant = "tenant-4843"

// writeKeyBytes writes key (base64) to dir/name and returns the path.
func writeKeyBytes(t *testing.T, dir, name string, key []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(base64.StdEncoding.EncodeToString(key)), 0o600); err != nil {
		t.Fatalf("write key file: %v", err)
	}
	return p
}

// writeManifest writes the lines to dir/retired.txt and returns its path.
func writeManifest(t *testing.T, dir string, lines ...string) string {
	t.Helper()
	p := filepath.Join(dir, "retired.txt")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	return p
}

func ringOf(t *testing.T, cur engine.VersionedKey, prev ...engine.VersionedKey) *engine.PayloadEncryption {
	t.Helper()
	kr, err := engine.NewKeyRing(cur, prev...)
	if err != nil {
		t.Fatalf("NewKeyRing: %v", err)
	}
	pe, err := engine.NewPayloadEncryptionWithRing(kr)
	if err != nil {
		t.Fatalf("NewPayloadEncryptionWithRing: %v", err)
	}
	return pe
}

// opensAs reports the form (and error) pe opens ct with.
func opensAs(pe *engine.PayloadEncryption, ct []byte) (engine.PayloadForm, error) {
	_, form, err := pe.OpenAndClassify(retiredTestTenant, ct)
	return form, err
}

func TestRetiredKeys_AreNeverUsedToSeal(t *testing.T) {
	for _, tc := range []struct {
		name     string
		versions payloadKeyVersions
		curVer   int
		want     []int
	}{
		{"default_versions", payloadKeyVersions{}, 2, []int{1, 2, 3, 4}},
		{"nondefault_current", payloadKeyVersions{current: "7"}, 7, []int{1, 3, 4, 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			k1, kc, k3, k4 := sighupKey(1), sighupKey(0x20), sighupKey(3), sighupKey(4)
			cur := writeKeyBytes(t, dir, "cur.b64", kc)
			prev := writeKeyBytes(t, dir, "prev.b64", k1)
			writeKeyBytes(t, dir, "k3.b64", k3)
			writeKeyBytes(t, dir, "k4.b64", k4)
			tc.versions.retiredFile = writeManifest(t, dir, "3 k3.b64", "4 k4.b64")

			pe, reloadable, err := loadPayloadEncryption(cur, prev, tc.versions)
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			kr := reloadable.Load()
			if got := kr.Current(); got.Version != tc.curVer || !reflect.DeepEqual(got.Key, kc) {
				t.Fatalf("current = v%d (key match %v), want v%d with the --encryption-key-file bytes", got.Version, reflect.DeepEqual(got.Key, kc), tc.curVer)
			}
			if got := kr.Versions(); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("versions = %v, want %v", got, tc.want)
			}

			// Engine seal path.
			ct, err := pe.Encrypt(retiredTestTenant, []byte("engine payload"))
			if err != nil {
				t.Fatalf("Encrypt: %v", err)
			}
			curOnly := ringOf(t, engine.VersionedKey{Version: tc.curVer, Key: kc})
			if form, err := opensAs(curOnly, ct); err != nil || form != engine.PayloadFormDerived {
				t.Errorf("a ring holding only the current key opens the seal as (%v, %v), want PayloadFormDerived", form, err)
			}
			for v, k := range map[int][]byte{3: k3, 4: k4} {
				only := ringOf(t, engine.VersionedKey{Version: v, Key: k})
				if _, err := opensAs(only, ct); err == nil {
					t.Errorf("a seal made with retired keys loaded opens under the retired v%d key alone: a retired key sealed", v)
				}
			}

			// Plugin seal path (what audit-log seals through).
			tid := uuid.New()
			ctx := tenantctx.With(context.Background(), tid)
			sealed, err := engine.NewPluginPayloads(pe).Seal(ctx, []byte("plugin payload"))
			if err != nil {
				t.Fatalf("plugin Seal: %v", err)
			}
			if _, err := engine.NewPluginPayloads(ringOf(t, engine.VersionedKey{Version: tc.curVer, Key: kc})).Open(ctx, sealed); err != nil {
				t.Errorf("plugin seal does not open under the current key alone: %v", err)
			}
			for v, k := range map[int][]byte{3: k3, 4: k4} {
				if _, err := engine.NewPluginPayloads(ringOf(t, engine.VersionedKey{Version: v, Key: k})).Open(ctx, sealed); err == nil {
					t.Errorf("plugin seal opens under retired v%d alone: a retired key sealed", v)
				}
			}
		})
	}
}

func TestRetiredKeys_RetiredWithoutPrevious(t *testing.T) {
	dir := t.TempDir()
	kc, k3, k4 := sighupKey(0x20), sighupKey(3), sighupKey(4)
	cur := writeKeyBytes(t, dir, "cur.b64", kc)
	writeKeyBytes(t, dir, "k3.b64", k3)
	writeKeyBytes(t, dir, "k4.b64", k4)
	m := writeManifest(t, dir, "3 k3.b64", "4 k4.b64")

	pe, reloadable, err := loadPayloadEncryption(cur, "", payloadKeyVersions{retiredFile: m})
	if err != nil {
		t.Fatalf("a current key plus retired keys and no previous key must boot: %v", err)
	}
	kr := reloadable.Load()
	if kr.Current().Version != 2 || !reflect.DeepEqual(kr.Current().Key, kc) {
		t.Fatalf("current = v%d, want v2 with the current key", kr.Current().Version)
	}
	if got := kr.Versions(); !reflect.DeepEqual(got, []int{2, 3, 4}) {
		t.Fatalf("versions = %v, want [2 3 4]", got)
	}
	ct, err := pe.Encrypt(retiredTestTenant, []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := opensAs(ringOf(t, engine.VersionedKey{Version: 2, Key: kc}), ct); err != nil {
		t.Errorf("seal does not open under the current key: %v", err)
	}
	if _, err := opensAs(ringOf(t, engine.VersionedKey{Version: 3, Key: k3}), ct); err == nil {
		t.Error("seal opens under retired v3 alone")
	}
	old, _ := ringOf(t, engine.VersionedKey{Version: 3, Key: k3}).Encrypt(retiredTestTenant, []byte("old"))
	if form, err := opensAs(pe, old); err != nil || form != engine.PayloadFormPreviousKey {
		t.Errorf("a value sealed under retired v3 opens as (%v, %v), want PayloadFormPreviousKey", form, err)
	}
}

func TestRetiredKeys_AValueSealedUnderARetiredKeyOpensAsPreviousKey(t *testing.T) {
	dir := t.TempDir()
	k1, kc, k4 := sighupKey(1), sighupKey(0x20), sighupKey(4)
	cur := writeKeyBytes(t, dir, "cur.b64", kc)
	prev := writeKeyBytes(t, dir, "prev.b64", k1)
	writeKeyBytes(t, dir, "k4.b64", k4)
	m := writeManifest(t, dir, "4 k4.b64")

	sealed, err := ringOf(t, engine.VersionedKey{Version: 4, Key: k4}).Encrypt(retiredTestTenant, []byte("audit details"))
	if err != nil {
		t.Fatal(err)
	}

	pe, _, err := loadPayloadEncryption(cur, prev, payloadKeyVersions{retiredFile: m})
	if err != nil {
		t.Fatal(err)
	}
	pt, form, err := pe.OpenAndClassify(retiredTestTenant, sealed)
	if err != nil || form != engine.PayloadFormPreviousKey || string(pt) != "audit details" {
		t.Fatalf("OpenAndClassify = (%q, %v, %v), want (audit details, PayloadFormPreviousKey, nil)", pt, form, err)
	}

	// Known-positive control: without the manifest the same files cannot open it.
	peNo, _, err := loadPayloadEncryption(cur, prev, payloadKeyVersions{})
	if err != nil {
		t.Fatal(err)
	}
	if form, err := opensAs(peNo, sealed); err == nil || form != engine.PayloadFormUnreadable {
		t.Fatalf("without the manifest: (%v, %v), want PayloadFormUnreadable and an error", form, err)
	}
}

func TestRetiredKeys_PluginPayloadsOpenAValueSealedUnderARetiredKey(t *testing.T) {
	dir := t.TempDir()
	k1, kc, k4 := sighupKey(1), sighupKey(0x20), sighupKey(4)
	cur := writeKeyBytes(t, dir, "cur.b64", kc)
	prev := writeKeyBytes(t, dir, "prev.b64", k1)
	writeKeyBytes(t, dir, "k4.b64", k4)
	m := writeManifest(t, dir, "4 k4.b64")
	ctx := tenantctx.With(context.Background(), uuid.New())

	sealed, err := engine.NewPluginPayloads(ringOf(t, engine.VersionedKey{Version: 4, Key: k4})).Seal(ctx, []byte("details"))
	if err != nil {
		t.Fatal(err)
	}
	pe, _, err := loadPayloadEncryption(cur, prev, payloadKeyVersions{retiredFile: m})
	if err != nil {
		t.Fatal(err)
	}
	got, err := engine.NewPluginPayloads(pe).Open(ctx, sealed)
	if err != nil || string(got) != "details" {
		t.Fatalf("plugin Open = (%q, %v), want details", got, err)
	}
	peNo, _, _ := loadPayloadEncryption(cur, prev, payloadKeyVersions{})
	if _, err := engine.NewPluginPayloads(peNo).Open(ctx, sealed); err == nil {
		t.Fatal("control: without the manifest the plugin open must fail")
	}
}

func TestRetiredKeys_ValidationFailsClosed(t *testing.T) {
	type tc struct {
		name  string
		want  string // substring of the error
		build func(t *testing.T, dir string) (cur, prev string, v payloadKeyVersions)
	}
	k := func(b byte) []byte { return sighupKey(b) }
	std := func(t *testing.T, dir string) (string, string) {
		return writeKeyBytes(t, dir, "cur.b64", k(0x20)), writeKeyBytes(t, dir, "prev.b64", k(1))
	}
	// one wires a manifest of the given lines, with key files k3 (3), k4 (4) present.
	one := func(lines ...string) func(t *testing.T, dir string) (string, string, payloadKeyVersions) {
		return func(t *testing.T, dir string) (string, string, payloadKeyVersions) {
			cur, prev := std(t, dir)
			writeKeyBytes(t, dir, "k3.b64", k(3))
			writeKeyBytes(t, dir, "k4.b64", k(4))
			writeKeyBytes(t, dir, "k5.b64", k(5))
			return cur, prev, payloadKeyVersions{retiredFile: writeManifest(t, dir, lines...)}
		}
	}
	cases := []tc{
		{"retired_without_current", "--encryption-key-file-retired requires --encryption-key-file", func(t *testing.T, dir string) (string, string, payloadKeyVersions) {
			writeKeyBytes(t, dir, "k3.b64", k(3))
			return "", "", payloadKeyVersions{retiredFile: writeManifest(t, dir, "3 k3.b64")}
		}},
		{"manifest_missing", "read --encryption-key-file-retired", func(t *testing.T, dir string) (string, string, payloadKeyVersions) {
			cur, prev := std(t, dir)
			return cur, prev, payloadKeyVersions{retiredFile: filepath.Join(dir, "absent.txt")}
		}},
		{"manifest_empty", "lists no keys", one()},
		{"manifest_comments_only", "lists no keys", one("# nothing here", "", "   # nor here")},
		{"malformed_line", "line 1: want \"<version> <key-file>\", got 1 fields", one("3")},
		{"malformed_line_three_fields", "line 1: want \"<version> <key-file>\", got 3 fields", one("3 my key.b64")},
		{"version_not_integer", "line 1: version \"x\" is not an integer", one("x k3.b64")},
		{"version_zero", "line 1: version 0 must be a positive integer", one("0 k3.b64")},
		{"version_negative", "line 1: version -2 must be a positive integer", one("-2 k3.b64")},
		{"duplicate_version", "version 3 is listed on lines 2 and 4", func(t *testing.T, dir string) (string, string, payloadKeyVersions) {
			cur, prev, v := one("# header", "3 k3.b64", "4 k4.b64", "3 k5.b64")(t, dir)
			return cur, prev, v
		}},
		{"same_version_as_current", "line 1: version 2 is the current key's version", one("2 k3.b64")},
		{"same_version_as_previous", "line 1: version 1 is --encryption-key-file-previous's version", one("1 k3.b64")},
		{"same_version_as_current_nondefault", "line 1: version 7 is the current key's version", func(t *testing.T, dir string) (string, string, payloadKeyVersions) {
			cur, prev, v := one("7 k3.b64")(t, dir)
			v.current = "7"
			return cur, prev, v
		}},
		{"key_file_missing", "line 2: read key file \"gone.b64\"", one("3 k3.b64", "4 gone.b64")},
		{"key_not_base64", "line 1: decode key file \"bad.b64\"", func(t *testing.T, dir string) (string, string, payloadKeyVersions) {
			cur, prev := std(t, dir)
			if err := os.WriteFile(filepath.Join(dir, "bad.b64"), []byte("!!not base64!!"), 0o600); err != nil {
				t.Fatal(err)
			}
			return cur, prev, payloadKeyVersions{retiredFile: writeManifest(t, dir, "3 bad.b64")}
		}},
		{"key_wrong_length", "line 1: key file \"short.b64\" must hold 32 bytes after base64 decode, got 16", func(t *testing.T, dir string) (string, string, payloadKeyVersions) {
			cur, prev := std(t, dir)
			writeKeyBytes(t, dir, "short.b64", make([]byte, 16))
			return cur, prev, payloadKeyVersions{retiredFile: writeManifest(t, dir, "3 short.b64")}
		}},
		{"same_bytes_two_retired", "retired", func(t *testing.T, dir string) (string, string, payloadKeyVersions) {
			cur, prev, v := one("3 k3.b64", "4 k3.b64")(t, dir)
			return cur, prev, v
		}},
		{"same_bytes_as_current", "retired", func(t *testing.T, dir string) (string, string, payloadKeyVersions) {
			cur, prev := std(t, dir)
			writeKeyBytes(t, dir, "same.b64", k(0x20))
			return cur, prev, payloadKeyVersions{retiredFile: writeManifest(t, dir, "3 same.b64")}
		}},
		{"same_bytes_as_previous", "retired", func(t *testing.T, dir string) (string, string, payloadKeyVersions) {
			cur, prev := std(t, dir)
			writeKeyBytes(t, dir, "same.b64", k(1))
			return cur, prev, payloadKeyVersions{retiredFile: writeManifest(t, dir, "3 same.b64")}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			cur, prev, v := c.build(t, dir)
			pe, ring, err := loadPayloadEncryption(cur, prev, v)
			if err == nil {
				t.Fatalf("want a refusal containing %q, got none (pe=%v)", c.want, pe != nil)
			}
			if pe != nil || ring != nil {
				t.Errorf("a refused load must return nil pe and nil ring")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error = %q, want it to contain %q", err, c.want)
			}
			for b := byte(0); b < 0x30; b++ {
				if strings.Contains(err.Error(), base64.StdEncoding.EncodeToString(sighupKey(b))) {
					t.Errorf("error leaks key bytes: %q", err)
				}
			}
		})
	}
}

func TestRetiredKeys_RelativePathsResolveAgainstTheManifest(t *testing.T) {
	dir := t.TempDir()
	cur := writeKeyBytes(t, dir, "cur.b64", sighupKey(0x20))
	// "k.b64" exists only beside the manifest, never in the package directory.
	writeKeyBytes(t, dir, "k.b64", sighupKey(3))
	m := writeManifest(t, dir, "3 k.b64")
	_, reloadable, err := loadPayloadEncryption(cur, "", payloadKeyVersions{retiredFile: m})
	if err != nil {
		t.Fatalf("a key named relatively must resolve against the manifest's directory: %v", err)
	}
	if _, ok := reloadable.Load().Key(3); !ok {
		t.Fatal("v3 missing from the ring")
	}
}

func TestRetiredKeys_UnsetIsTodaysRing(t *testing.T) {
	dir := t.TempDir()
	cur := writeKeyBytes(t, dir, "cur.b64", sighupKey(0x20))
	prev := writeKeyBytes(t, dir, "prev.b64", sighupKey(1))
	t.Run("current_and_previous", func(t *testing.T) {
		_, r, err := loadPayloadEncryption(cur, prev, payloadKeyVersions{})
		if err != nil {
			t.Fatal(err)
		}
		if got := r.Load().Versions(); !reflect.DeepEqual(got, []int{1, 2}) || r.Load().Current().Version != 2 {
			t.Fatalf("versions = %v current = %d, want [1 2] and 2", got, r.Load().Current().Version)
		}
	})
	t.Run("current_only", func(t *testing.T) {
		_, r, err := loadPayloadEncryption(cur, "", payloadKeyVersions{})
		if err != nil {
			t.Fatal(err)
		}
		if got := r.Load().Versions(); !reflect.DeepEqual(got, []int{2}) {
			t.Fatalf("versions = %v, want [2]", got)
		}
	})
}

func TestPayloadKeyVersionsFromFlagsCarriesTheRetiredManifest(t *testing.T) {
	old := *encryptionKeyFileRetired
	t.Cleanup(func() { *encryptionKeyFileRetired = old })
	*encryptionKeyFileRetired = "/some/manifest.txt"
	if got := payloadKeyVersionsFromFlags().retiredFile; got != "/some/manifest.txt" {
		t.Fatalf("retiredFile = %q, want the flag's value", got)
	}
}
