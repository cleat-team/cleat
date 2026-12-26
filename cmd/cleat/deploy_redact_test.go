package main

import (
	"errors"
	"strings"
	"testing"
)

// cleat#4878 S5: a driver's message reaches the operator only if it holds no spelling of the
// password. These canaries are RENDERED: each builds a DSN around a password no fixed text
// contains, builds a cause the way a driver would phrase it, and checks that no piece of the
// password survives in what is printed.

func redactorFor(t *testing.T, dsn string) (*credRedactor, directTarget) {
	t.Helper()
	dt, derr := resolveDirectTarget(dsn)
	if derr != nil {
		t.Fatalf("fixture %q is refused: %v", dsn, derr)
	}
	return dt.red, dt
}

func TestADriverMessageHoldsNoPieceOfThePassword(t *testing.T) {
	const pw = "Q7xZk9pLm"
	cases := []struct {
		name, dsn string
		causes    []string // each must be withheld
	}{
		{"PostgreSQL URL, echoed whole", "postgres://app:" + pw + "@h:5432/d", []string{
			`pq: password authentication failed for user "app_` + pw + `_user"`, // embedded in a reported user name
			`dial tcp: lookup ` + pw + `: no such host`,                         // embedded in a word
			`FATAL: database "` + pw + `x" does not exist`,
			`failed for user "app_Q7xZk9`, // cut off by the server's name limit
		}},
		{"PostgreSQL keyword, quoted with an escaped quote", `host=h user=app password='Q7xZk9\'pLm' dbname=d`, []string{
			`password authentication failed for user "x_Q7xZk9'pLm_y"`,
			`got Q7xZk9'pLm`,
			`echoed as written: Q7xZk9\'pLm`, // only the raw spelling matches this one
		}},
		{"MySQL native", "app:" + pw + "@tcp(h:3306)/d", []string{
			`Error 1045 (28000): Access denied for user 'app_` + pw + `'@'h'`,
			`dial tcp h:3306: ` + pw,
		}},
		{"SQL Server URL, percent-encoded password", "sqlserver://app:Q7xZk9%40pLm@h:1433?database=d", []string{
			`login error: Login failed for user 'app_Q7xZk9@pLm'`,
			`raw Q7xZk9%40pLm`,
		}},
		{"SQL Server ADO, quoted with a doubled quote", `Server=h;User Id=app;Password="Q7xZk9""pLm";Database=d`, []string{
			`Login failed for user 'a_Q7xZk9"pLm'`,
			`Q7xZk9""pLm`,
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			red, dt := redactorFor(t, c.dsn)
			for _, cause := range c.causes {
				out := red.cause(errors.New(cause)).Error()
				for _, piece := range []string{"Q7xZk9", "pLm", "Q7x"} {
					// "Q7x" is a prefix of the password and must not appear except inside the fixed text.
					if strings.Contains(out, piece) {
						t.Errorf("cause %q rendered as %q: it holds %q", cause, out, piece)
					}
				}
				if out != withheldMatchText {
					t.Errorf("cause %q rendered as %q, want the fixed withheld text", cause, out)
				}
			}
			// The connection string itself.
			if out := red.cause(errors.New("bad string " + dt.ConnStr)).Error(); out != withheldMatchText {
				t.Errorf("a cause holding the connection string rendered as %q", out)
			}
			// Control: a cause with nothing of the password passes through untouched, so the
			// redactor cannot be passing the tests above by withholding everything.
			const clean = "dial tcp 127.0.0.1:1: connect: connection refused"
			if out := red.cause(errors.New(clean)).Error(); out != clean {
				t.Errorf("a clean cause was altered: %q", out)
			}
		})
	}
}

// A string with no password has nothing for the spelling matchers to find, so the literal matcher
// is what keeps the rest of the string (user, address, settings) out of a driver message.
func TestACauseHoldingAPasswordlessStringIsWithheld(t *testing.T) {
	red, dt := redactorFor(t, "svc_user@tcp(db.internal:3306)/orders")
	if out := red.cause(errors.New("cannot parse " + dt.ConnStr)).Error(); out != withheldMatchText {
		t.Errorf("a cause that echoes the string rendered as %q", out)
	}
	if out := red.cause(errors.New("dial tcp db.internal:3306: refused")).Error(); out == withheldMatchText {
		t.Error("a cause that holds only part of the string was withheld")
	}
}

func TestAFixedCauseIsNeverWithheld(t *testing.T) {
	red, _ := redactorFor(t, "postgres://u:cleat@h/d")
	// The fixed text contains the CI password "cleat" on purpose: it is the CLI's own words.
	f := fixedCause("start a worker once against the cleat database")
	if got := red.cause(f); got != error(f) {
		t.Errorf("a fixed cause was altered: %v", got)
	}
}

func TestACauseIsWithheldWhenThePasswordCannotBeChecked(t *testing.T) {
	// Short password: it would match almost any text.
	if red, _ := redactorFor(t, "postgres://u:ab@h/d"); red.cause(errors.New("anything")).Error() != withheldShortText {
		t.Error("a 2-byte password did not withhold")
	}
	// PostgreSQL with no password in the string: lib/pq may read one from a password file.
	if red, _ := redactorFor(t, "postgres://u@h/d"); red.cause(errors.New("anything")).Error() != withheldPassfile {
		t.Error("a passwordless PostgreSQL string did not withhold")
	}
	// MySQL and SQL Server read no password file: a blank password there is complete.
	if red, _ := redactorFor(t, "u@tcp(h)/d"); red.cause(errors.New("anything")).Error() != "anything" {
		t.Error("a passwordless MySQL string withheld")
	}
}

// A redactor that never matched would pass the tests above if they only asserted absence, so this
// is the known-positive for the redactor itself: take the match away and the canary must be red.
func TestTheRedactorCanaryCanFail(t *testing.T) {
	red, _ := redactorFor(t, "postgres://app:Q7xZk9pLm@h:5432/d")
	red.spellings = nil // a redactor that knows no spelling
	out := red.cause(errors.New(`user "app_Q7xZk9pLm_user"`)).Error()
	if !strings.Contains(out, "Q7xZk9pLm") {
		t.Fatalf("with no spellings the password still did not appear (%q): the canary above cannot detect a broken redactor", out)
	}
}
