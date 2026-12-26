package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// cleat#4936: docs/reference/cli.md carries a section naming the cleatctl
// commands that are storage-tier-only. This guard fails when that section
// names a command cleatctl does not dispatch, or states a dialect note that
// disagrees with portedOn. It reuses dispatchedSubcommands (an AST walk over
// main.go's `switch cmd`) rather than parsing main.go a second time.

const storageTierHeading = "## cleatctl: storage-tier-only commands"

var storageTierBullet = regexp.MustCompile(
	"^- `cleatctl ([a-z][a-z0-9-]*)` — (.+?)(?: \\(([A-Za-z ,]+) only\\))?\\.?$")

// storageTierProse is the only other line shape the section admits: column 0,
// starting with a letter, a backtick or "[".
var storageTierProse = regexp.MustCompile("^[A-Za-z`\\[]")

var dialectWords = map[string]string{"PostgreSQL": "postgres", "MySQL": "mysql", "SQL Server": "mssql"}

type storageTierClaim struct {
	Name     string
	Line     int
	Dialects []string // nil = no note; else sorted engine names
}

// storageTierClaims parses the section: from the line after the heading to the
// next "# " or "## " line, to a "---" line whose next non-blank line is such a
// heading (the house separator before a section), or to EOF. A "---" followed
// by anything else is refused, so a thematic break cannot hide later bullets.
// The section's syntax is a whitelist: every non-blank line is a canonical
// bullet or column-0 prose; anything else is an error quoting the line.
func storageTierClaims(doc string) ([]storageTierClaim, error) {
	lines := strings.Split(doc, "\n")
	start := -1
	for i, l := range lines {
		if l == storageTierHeading {
			start = i + 1
			break
		}
	}
	if start < 0 {
		return nil, fmt.Errorf("heading %q not found", storageTierHeading)
	}
	var claims []storageTierClaim
	seen := map[string]bool{}
	for i := start; i < len(lines); i++ {
		l := strings.TrimRight(lines[i], "\r")
		if strings.TrimSpace(l) == "" {
			continue
		}
		if strings.HasPrefix(l, "# ") || strings.HasPrefix(l, "## ") {
			break
		}
		if l == "---" {
			j := i + 1
			for j < len(lines) && strings.TrimSpace(lines[j]) == "" {
				j++
			}
			if j < len(lines) && (strings.HasPrefix(lines[j], "# ") || strings.HasPrefix(lines[j], "## ")) {
				break
			}
			return nil, fmt.Errorf("line %d is not a bullet or prose: %q (a --- must be followed by a heading)", i+1, l)
		}
		if strings.HasPrefix(l, "- ") {
			m := storageTierBullet.FindStringSubmatch(l)
			if m == nil {
				return nil, fmt.Errorf("line %d is a malformed bullet: %q", i+1, l)
			}
			if seen[m[1]] {
				return nil, fmt.Errorf("line %d: duplicate command %q", i+1, m[1])
			}
			seen[m[1]] = true
			c := storageTierClaim{Name: m[1], Line: i + 1}
			if m[3] != "" {
				for _, w := range strings.Split(strings.ReplaceAll(m[3], " and ", ", "), ", ") {
					e, ok := dialectWords[strings.TrimSpace(w)]
					if !ok {
						return nil, fmt.Errorf("line %d: unknown dialect %q in %q", i+1, w, l)
					}
					c.Dialects = append(c.Dialects, e)
				}
				sort.Strings(c.Dialects)
			}
			claims = append(claims, c)
			continue
		}
		if storageTierProse.MatchString(l) && !strings.HasPrefix(l, "```") {
			continue
		}
		return nil, fmt.Errorf("line %d is not a bullet or prose: %q", i+1, l)
	}
	if len(claims) == 0 {
		return nil, fmt.Errorf("section %q has no bullets", storageTierHeading)
	}
	return claims, nil
}

func unknownClaims(claims []storageTierClaim, dispatched []string) []string {
	have := map[string]bool{}
	for _, d := range dispatched {
		have[d] = true
	}
	var out []string
	for _, c := range claims {
		if !have[c.Name] {
			out = append(out, c.Name)
		}
	}
	sort.Strings(out)
	return out
}

// dialectMismatches: if portedOn holds the name with fewer than all three
// dialects, the note must equal that set; otherwise there must be no note.
func dialectMismatches(claims []storageTierClaim, ported map[string][]string) []string {
	var out []string
	for _, c := range claims {
		var want []string
		if p, ok := ported[c.Name]; ok && len(p) < 3 {
			want = append(want, p...)
			sort.Strings(want)
		}
		if !reflect.DeepEqual(want, c.Dialects) && (len(want) > 0 || len(c.Dialects) > 0) {
			out = append(out, fmt.Sprintf("cli.md line %d: `%s` dialect note is %v, portedOn says %v", c.Line, c.Name, c.Dialects, want))
		}
	}
	return out
}

func readCLIDoc(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(cleatctlRepoRoot(t), "docs", "reference", "cli.md"))
	if err != nil {
		t.Fatalf("read docs/reference/cli.md: %v", err)
	}
	return string(b)
}

func TestTheStorageTierOnlyListNamesOnlyDispatchedCommands(t *testing.T) {
	claims, err := storageTierClaims(readCLIDoc(t))
	if err != nil {
		t.Fatalf("the check did not run: %v", err)
	}
	for _, n := range unknownClaims(claims, dispatchedSubcommands(t)) {
		t.Errorf("cli.md: cleatctl does not dispatch `%s`; fix the doc", n)
	}
	for _, m := range dialectMismatches(claims, portedOn) {
		t.Error(m)
	}
}

func TestTheStorageTierOnlyListCoversTheIssuesCommands(t *testing.T) {
	claims, err := storageTierClaims(readCLIDoc(t))
	if err != nil {
		t.Fatalf("the check did not run: %v", err)
	}
	have := map[string]bool{}
	for _, c := range claims {
		have[c.Name] = true
	}
	// cleat#4936's list
	for _, n := range []string{
		"quota", "set-tenant-trial", "set-policy-bounds", "set-tenant-setting", "egress-allow",
		"service-grant", "oauth-allow", "allow-public-exposure", "revoke-public-exposure",
		"operator-key", "set-secret", "retire-secret", "set-deployment-secret",
		"retire-deployment-secret", "reseal-secrets", "reseal-deployment-secrets",
		"reseal-payloads", "queue", "change-feed", "slack", "backup", "revoke-api-key",
	} {
		if !have[n] {
			t.Errorf("cli.md storage-tier-only list is missing `%s`", n)
		}
	}
}

func TestTheStorageTierGuardRefusesWhatItShould(t *testing.T) {
	const quota = "- `cleatctl quota` — get, set or list a tenant's quota rows.\n"
	doc := func(body string) string { return "# cli\n\n" + storageTierHeading + "\n\n" + body }

	t.Run("control: valid section gives one claim", func(t *testing.T) {
		cs, err := storageTierClaims(doc(quota))
		if err != nil || len(cs) != 1 || cs[0].Name != "quota" {
			t.Fatalf("claims=%v err=%v", cs, err)
		}
	})
	t.Run("undispatched name", func(t *testing.T) {
		cs, err := storageTierClaims(doc(quota + "- `cleatctl no-such-command` — x.\n"))
		if err != nil {
			t.Fatal(err)
		}
		got := unknownClaims(cs, dispatchedSubcommands(t))
		if !reflect.DeepEqual(got, []string{"no-such-command"}) {
			t.Fatalf("unknownClaims = %v", got)
		}
	})
	t.Run("malformed bullet", func(t *testing.T) {
		for _, b := range []string{"- `cleatctl no_such_command` — x.\n", "- cleatctl backup — x.\n"} {
			_, err := storageTierClaims(doc(quota + b))
			if err == nil || !strings.Contains(err.Error(), strings.TrimSpace(b)) {
				t.Errorf("%q: err=%v", b, err)
			}
		}
	})
	t.Run("noncanonical list syntax cannot bypass", func(t *testing.T) {
		bad := "`cleatctl no-such-command` — x."
		for _, b := range []string{
			"+ " + bad, "* " + bad, "  - " + bad, "\t- " + bad, "1. " + bad, "> - " + bad,
			"---\n- " + bad, "### more\n- " + bad,
		} {
			_, err := storageTierClaims(doc(quota + b + "\n"))
			if err == nil {
				t.Errorf("%q parsed cleanly", b)
				continue
			}
			first := strings.SplitN(b, "\n", 2)[0]
			if !strings.Contains(err.Error(), fmt.Sprintf("%q", first)) {
				t.Errorf("%q: error does not quote the refused line: %v", b, err)
			}
		}
	})
	t.Run("a separator before the next heading ends the section", func(t *testing.T) {
		cs, err := storageTierClaims(doc(quota + "\n---\n\n## next\n\n- `cleatctl no-such-command` — x.\n"))
		if err != nil || len(cs) != 1 || cs[0].Name != "quota" {
			t.Fatalf("claims=%v err=%v", cs, err)
		}
	})
	t.Run("missing dialect note", func(t *testing.T) {
		cs, _ := storageTierClaims(doc("- `cleatctl oauth-allow` — x.\n"))
		if m := dialectMismatches(cs, portedOn); len(m) != 1 {
			t.Fatalf("mismatches = %v", m)
		}
	})
	t.Run("wrong dialect note", func(t *testing.T) {
		cs, _ := storageTierClaims(doc("- `cleatctl quota` — x. (PostgreSQL only)\n"))
		if m := dialectMismatches(cs, portedOn); len(m) != 1 {
			t.Fatalf("mismatches = %v", m)
		}
	})
	t.Run("unknown dialect word", func(t *testing.T) {
		if _, err := storageTierClaims(doc("- `cleatctl quota` — x. (Postgres only)\n")); err == nil {
			t.Fatal("want error")
		}
	})
	t.Run("no heading and no bullets", func(t *testing.T) {
		if _, err := storageTierClaims("# cli\n"); err == nil {
			t.Error("no heading: want error")
		}
		if _, err := storageTierClaims(doc("prose only.\n")); err == nil {
			t.Error("no bullets: want error")
		}
	})
	t.Run("prose is not a claim", func(t *testing.T) {
		cs, err := storageTierClaims(doc(quota + "`cleatctl library publish` is author-facing.\n"))
		if err != nil || len(cs) != 1 {
			t.Fatalf("claims=%v err=%v", cs, err)
		}
	})
}
