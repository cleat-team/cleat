package kvstore

// The duplicate-key classifier (design 5.4). The token insert's collision is
// the expected case in a re-execution, and this is the only thing that can tell
// it from a real failure.
//
// The 2601 arm cannot be reached by the real concurrent-duplicate test: the
// token's primary key raises 2627, not 2601. The 2601 case here is therefore
// the ONLY thing that turns "remove 2601 from the classifier" red, which is why
// it is a unit test with a hand-built error rather than only an integration
// case.

import (
	"errors"
	"fmt"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
	mssql "github.com/microsoft/go-mssqldb"

	"github.com/cleat-team/cleat/plugin"
)

func TestADuplicateKeyErrorIsRecognisedOnEveryDialect(t *testing.T) {
	positives := []struct {
		name string
		err  error
		d    plugin.Dialect
	}{
		{"postgres 23505", &pq.Error{Code: "23505"}, plugin.DialectPostgres},
		{"postgres 23505 wrapped", fmt.Errorf("inserting token: %w", &pq.Error{Code: "23505"}), plugin.DialectPostgres},
		{"mysql 1062", &mysql.MySQLError{Number: 1062}, plugin.DialectMySQL},
		{"mysql 1062 wrapped", fmt.Errorf("inserting token: %w", &mysql.MySQLError{Number: 1062}), plugin.DialectMySQL},
		{"mssql 2627 (primary key)", mssql.Error{Number: 2627}, plugin.DialectMSSQL},
		{"mssql 2601 (unique index row)", mssql.Error{Number: 2601}, plugin.DialectMSSQL},
		{"mssql 2601 wrapped", fmt.Errorf("inserting token: %w", mssql.Error{Number: 2601}), plugin.DialectMSSQL},
	}
	for _, tc := range positives {
		t.Run(tc.name, func(t *testing.T) {
			if !isDuplicateKeyError(tc.err, tc.d) {
				t.Fatalf("%v on %s was not recognised as a duplicate key", tc.err, tc.d)
			}
		})
	}

	negatives := []struct {
		name string
		err  error
		d    plugin.Dialect
	}{
		{"nil", nil, plugin.DialectPostgres},
		{"postgres foreign key 23503", &pq.Error{Code: "23503"}, plugin.DialectPostgres},
		{"mysql deadlock 1205", &mysql.MySQLError{Number: 1205}, plugin.DialectMySQL},
		{"mssql deadlock 1205", mssql.Error{Number: 1205}, plugin.DialectMSSQL},
		{
			// engine/mssql_errors.go records this exact string as a
			// misclassification a number-in-text check made. It is the
			// known-negative that keeps the bare-number fallback out.
			"a business value that LOOKS like a duplicate-key number",
			errors.New("workflow input rejected: amount 2601 exceeds the limit"),
			plugin.DialectMSSQL,
		},
		{
			"the right code on the wrong dialect",
			&pq.Error{Code: "23505"},
			plugin.DialectMSSQL,
		},
	}
	for _, tc := range negatives {
		t.Run(tc.name, func(t *testing.T) {
			if isDuplicateKeyError(tc.err, tc.d) {
				t.Fatalf("%v on %s was classified as a duplicate key", tc.err, tc.d)
			}
		})
	}
}
