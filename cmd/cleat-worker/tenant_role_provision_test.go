package main

import (
	"strings"
	"testing"
)

func TestTenantRoleProvisionConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		mode       tenantIsolationMode
		admin      bool
		want       string
	}{
		{"absent", "", isolationRLS, false, ""},
		{"role with admin API", "dsn", isolationRole, true, ""},
		{"RLS mode", "dsn", isolationRLS, true, "--tenant-isolation=role"},
		{"admin API disabled", "dsn", isolationRole, false, "--enable-admin-api"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateTenantRoleProvisionConfig(tc.file, tc.mode, tc.admin)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tenantRoleProvisionFlag) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("configuration result = %v, want refusal naming %s", err, tc.want)
			}
		})
	}
}

func TestTenantRoleProvisionDatabaseIdentity(t *testing.T) {
	engine := databaseIdentity{systemIdentifier: "10", databaseOID: "20", databaseName: "cleat"}
	for _, tc := range []struct {
		name      string
		candidate databaseIdentity
		same      bool
	}{
		{"same", engine, true},
		{"different database", databaseIdentity{"10", "21", "cleat"}, false},
		{"different cluster", databaseIdentity{"11", "20", "cleat"}, false},
	} {
		if got := sameTenantRoleDatabase(engine, tc.candidate); got != tc.same {
			t.Errorf("%s: compatible = %v, want %v", tc.name, got, tc.same)
		}
	}
}
