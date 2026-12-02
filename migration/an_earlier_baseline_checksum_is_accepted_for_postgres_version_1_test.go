package migration

// cleat#4683: the chain check accepts exactly one earlier identity, for
// PostgreSQL version 1, and only against the one shipped 001 it was granted
// against. These tests need no database; the database-backed ones are in
// a_database_that_applied_the_earlier_baseline_still_starts_test.go.

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	earlierBaselineChecksum = "00efd767db54d632c04e111681b2d3a29b43131e4c13beeffda94caec376f9aa"
	unrelatedChecksum       = "1111111111111111111111111111111111111111111111111111111111111111"
)

func shippedPostgresBaselineIdentity(t *testing.T) chainIdentity {
	t.Helper()
	// Read the way the runner reads it. readMigrations touches no database. The
	// worker embeds the same files (migrations/embed.go), so this is the bytes
	// it ships.
	ms, err := NewRunner(nil, DialectPostgres, migrationsRoot(t)).readMigrations()
	if err != nil {
		t.Fatalf("read the shipped chain: %v", err)
	}
	for _, m := range ms {
		if m.version == 1 {
			return identityOf(m)
		}
	}
	t.Fatal("the shipped PostgreSQL chain has no version 1")
	return chainIdentity{}
}

func TestAnEarlierIdentityIsAcceptedOnlyForPostgresVersionOneOfTheBaseline(t *testing.T) {
	shipped := shippedPostgresBaselineIdentity(t)
	old := chainIdentity{name: "001_schema.sql", checksum: earlierBaselineChecksum}
	cases := []struct {
		label    string
		d        Dialect
		version  string
		recorded chainIdentity
		shipped  chainIdentity
		want     bool
	}{
		{"accepted", DialectPostgres, "1", old, shipped, true},
		{"mysql", DialectMySQL, "1", old, shipped, false},
		{"mssql", DialectMSSQL, "1", old, shipped, false},
		{"version 2", DialectPostgres, "2", old, shipped, false},
		{"recorded name", DialectPostgres, "1", chainIdentity{"001_other.sql", earlierBaselineChecksum}, shipped, false},
		{"recorded checksum", DialectPostgres, "1", chainIdentity{"001_schema.sql", unrelatedChecksum}, shipped, false},
		{"shipped name", DialectPostgres, "1", old, chainIdentity{"001_a.sql", shipped.checksum}, false},
		{"shipped checksum", DialectPostgres, "1", old, chainIdentity{"001_schema.sql", unrelatedChecksum}, false},
	}
	for _, c := range cases {
		t.Run(c.label, func(t *testing.T) {
			if got := acceptsEarlierIdentity(c.d, c.version, c.recorded, c.shipped); got != c.want {
				t.Errorf("acceptsEarlierIdentity = %v, want %v", got, c.want)
			}
		})
	}
}

func TestTheAcceptedEarlierIdentitiesAreExactlyTheVersionOneBaselineValue(t *testing.T) {
	if len(acceptedEarlierIdentities) != 1 {
		t.Fatalf("%d accepted earlier identities, want exactly 1: a widening must change this test on purpose", len(acceptedEarlierIdentities))
	}
	e := acceptedEarlierIdentities[0]
	if e.dialect != DialectPostgres || e.version != "1" || e.name != "001_schema.sql" || e.checksum != earlierBaselineChecksum {
		t.Errorf("the entry is %+v, want PostgreSQL version 1, 001_schema.sql, %s", e, earlierBaselineChecksum)
	}
}

// The entry names a PAST file, and is pinned to the shipped file it was granted
// against: both must stay true for it to be safe.
func TestThePostgresBaselineIsNoLongerTheAcceptedEarlierFile(t *testing.T) {
	e := acceptedEarlierIdentities[0]
	b, err := os.ReadFile(filepath.Join(migrationsRoot(t), "postgres", e.name))
	if err != nil {
		t.Fatalf("read the shipped %s: %v", e.name, err)
	}
	sum := sha256.Sum256(b)
	got := hex.EncodeToString(sum[:])
	if got == e.checksum {
		t.Errorf("the shipped %s has checksum %s, the entry's earlier value: the entry names a file that is no longer a past one", e.name, got)
	}
	// Fail-closed when 001 changes again: the entry was granted against one
	// shipped checksum, and a later change must be decided on purpose
	// (docs/contributor/migrations.md), not admitted by an entry that never
	// looked at it.
	if got != e.shippedChecksum {
		t.Errorf("the shipped %s has checksum %s but the entry was granted against %s. "+
			"001 changed after the earlier checksum was accepted: decide whether databases that "+
			"recorded the earlier file still have the same schema, then update shippedChecksum or "+
			"remove the entry (docs/contributor/migrations.md)", e.name, got, e.shippedChecksum)
	}
}

func TestTheShippedPostgresBaselineAndItsEarlierChecksumAreBothAcceptedForVersionOne(t *testing.T) {
	shipped := shippedPostgresBaselineIdentity(t)
	old := chainIdentity{name: shipped.name, checksum: earlierBaselineChecksum}
	if !identityAccepted(DialectPostgres, "1", shipped, shipped) {
		t.Error("a database that recorded the shipped 001 is refused")
	}
	if !identityAccepted(DialectPostgres, "1", old, shipped) {
		t.Error("a database that recorded the earlier 001 is refused against the file this binary ships")
	}
	// The negative control: the two trues above are not a predicate that always answers yes.
	if identityAccepted(DialectPostgres, "1", chainIdentity{name: shipped.name, checksum: strings.Repeat("0", 64)}, shipped) {
		t.Error("an unrelated checksum is accepted")
	}
}
