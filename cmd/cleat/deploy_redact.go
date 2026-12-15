package main

// Credentials in a deploy diagnostic (cleat#4878 S5).
//
// A driver's message can echo the string it was given, or a name taken from it: lib/pq quotes the
// user it tried, SQL Server's login error names the login, and a user or database name can itself
// contain the password. `cleat deploy` prints that message, so every cause passes this redactor
// first.
//
// The rule is WITHHOLD, not mask. Masking has to find where a credential starts and stops in text a
// driver controls, and every way of getting that wrong leaves a suffix behind (a quoted value with
// an escaped quote, a doubled quote in an ADO value, a name that merely contains the password).
// Withholding has no boundary to get wrong: a cause that contains ANY spelling of the password, or
// the connection string itself, is replaced whole by fixed text. The stage, the class and the exit
// code are not part of the cause, so they still say what failed.
//
// The cost is stated plainly: where the password is an ordinary word (the CI databases use
// `cleat`), a driver message that happens to contain that word is withheld too. That fails closed.
// A password shorter than three bytes withholds every cause, because it would match almost any
// text. A PostgreSQL connection with no password in the string withholds every cause, because
// lib/pq may read one from a password file at connect time and cleat cannot know it.

import (
	"errors"
	"net/url"
	"strings"

	"github.com/cleat-team/cleat/engine"
)

// fixedCause is text the CLI wrote itself. It holds no byte of the string or the environment, so
// it passes the redactor as is.
type fixedCause string

func (f fixedCause) Error() string { return string(f) }

const (
	withheldMatchText = "the driver's message was withheld because it contained connection credentials; the stage and class above say what failed"
	withheldShortText = "the driver's message was withheld because the password is shorter than 3 bytes, so it could not be removed from text without damaging it; the stage and class above say what failed"
	withheldPassfile  = "the driver's message was withheld because the connection string has no password, and the PostgreSQL driver may read one from a password file that cleat cannot see; put the password in the connection string or PGPASSWORD to see the message"
	withheldUnparsed  = "the driver's message was withheld because the password could not be read out of the connection string to check the message against"
)

type credRedactor struct {
	spellings []string
	literals  []string
	reason    string // when set, every non-fixed cause is withheld with this text
}

// newCredentialRedactor collects every spelling of the password that the driver, the URL escaper or
// the string itself could print.
func newCredentialRedactor(dialect dbDialect, s, decoded string, haveDecoded bool, class dsnClass) *credRedactor {
	r := &credRedactor{literals: []string{s}}
	raws, ok := rawPasswordSpellings(dialect, s)
	if !ok {
		r.reason = withheldUnparsed
		return r
	}
	if dialect == dialectPostgres && strings.TrimSpace(decoded) == "" {
		r.reason = withheldPassfile
		return r
	}
	add := func(p string) {
		if strings.TrimSpace(p) != "" {
			r.spellings = append(r.spellings, p)
		}
	}
	if haveDecoded {
		add(decoded)
		add(url.QueryEscape(decoded))
		add(url.PathEscape(decoded))
		add(url.UserPassword("", decoded).String()[1:]) // ":" + escaped
		if len(strings.TrimSpace(decoded)) > 0 && len(decoded) < 3 {
			r.reason = withheldShortText
		}
	}
	for _, raw := range raws {
		add(raw)
		if len(strings.TrimSpace(raw)) > 0 && len(raw) < 3 && !haveDecoded {
			r.reason = withheldShortText
		}
	}
	return r
}

// rawPasswordSpellings returns the password as it is WRITTEN in s, undecoded: what a driver that
// echoes the string would print. ok is false when s has a shape this cannot read.
func rawPasswordSpellings(d dbDialect, s string) (raws []string, ok bool) {
	switch d {
	case dialectMySQL:
		lay, found := mysqlLayoutAt(s)
		if !found {
			return nil, true
		}
		if lay.At >= 0 && lay.Colon >= 0 {
			return []string{s[lay.Colon+1 : lay.At]}, true
		}
		return nil, true
	case dialectMSSQL:
		if strings.HasPrefix(s, "sqlserver://") {
			return urlUserinfoPassword(s), true
		}
		for _, kv := range adoParts(s) {
			if kv.Key == "password" || kv.Key == "pwd" {
				raws = append(raws, s[kv.ValStart:kv.ValEnd], strings.TrimSpace(s[kv.ValStart:kv.ValEnd]), kv.Value)
			}
		}
		return raws, true
	}
	if strings.HasPrefix(s, "postgres://") || strings.HasPrefix(s, "postgresql://") {
		raws = urlUserinfoPassword(s)
		// lib/pq also reads a password given as a query parameter.
		if u, err := url.Parse(s); err == nil {
			if p := u.Query().Get("password"); p != "" {
				raws = append(raws, p)
			}
		}
		if i := strings.Index(s, "?"); i >= 0 {
			for _, part := range strings.Split(s[i+1:], "&") {
				if strings.HasPrefix(part, "password=") {
					raws = append(raws, strings.TrimPrefix(part, "password="))
				}
			}
		}
		return raws, true
	}
	pairs, err := pqKeywordPairs(s)
	if err != nil {
		return nil, false
	}
	for _, kv := range pairs {
		if kv.Key == "password" {
			raw := s[kv.ValStart:kv.ValEnd]
			raws = append(raws, raw, kv.Value)
			if kv.Quoted && len(raw) >= 2 {
				raws = append(raws, raw[1:len(raw)-1])
			}
		}
	}
	return raws, true
}

// urlUserinfoPassword returns the text after the first ':' of the userinfo of a URL string.
func urlUserinfoPassword(s string) []string {
	i := strings.Index(s, "://")
	if i < 0 {
		return nil
	}
	rest := s[i+3:]
	end := len(rest)
	if j := strings.IndexAny(rest, "/?#"); j >= 0 {
		end = j
	}
	at := strings.LastIndexByte(rest[:end], '@')
	if at < 0 {
		return nil
	}
	userinfo := rest[:at]
	if c := strings.IndexByte(userinfo, ':'); c >= 0 {
		return []string{userinfo[c+1:]}
	}
	return nil
}

// cause returns the cause to print for c: c itself when it holds no credential, otherwise fixed
// text. A nil cause stays nil.
func (r *credRedactor) cause(c error) error { return r.causeAt(0, c) }

// authoredCause reports whether c was written by the CLI or the engine rather than by a database
// driver: a typed refusal, or anything at a stage that runs before a connection exists or that
// only reads the artefact. Such text never echoes the connection string, so the blanket
// withholding reasons (no password to match, a password too short to match) do not apply to it.
// It still goes through the text match, which needs a password to match against.
func authoredCause(stage deployStage, c error) bool {
	if stage == stageSelect || stage == stageSchemas {
		return true
	}
	var inUse *engine.WorkflowDefInUseError
	return errors.As(c, &inUse) || errors.Is(c, engine.ErrWorkflowDefInUse) || errors.Is(c, engine.ErrUnmetPluginDeps)
}

// causeAt is cause for an error that arose at stage (0 when unknown, which is treated as a
// driver's).
func (r *credRedactor) causeAt(stage deployStage, c error) error {
	if c == nil || r == nil {
		return c
	}
	var f fixedCause
	if errors.As(c, &f) {
		return c
	}
	authored := authoredCause(stage, c)
	if r.reason != "" && !authored {
		return fixedCause(r.reason)
	}
	text := c.Error()
	// Under a blanket reason the spellings are empty or too short to tell a credential from
	// ordinary words, so an authored cause is checked against the whole string only.
	spellings := r.spellings
	if r.reason != "" {
		spellings = nil
	}
	for _, sp := range spellings {
		if strings.Contains(text, sp) {
			return fixedCause(withheldMatchText)
		}
	}
	for _, sp := range spellings {
		if cutOffPrefixAt(text, sp) {
			return fixedCause(withheldMatchText)
		}
	}
	for _, lit := range r.literals {
		if lit != "" && strings.Contains(text, lit) {
			return fixedCause(withheldMatchText)
		}
	}
	return c
}

// scrubbingTarget wraps a deploy target so that every cause it returns passes the redactor. Only
// the Cause is replaced: stage, class, exit code and advice are fixed text.
type scrubbingTarget struct {
	inner deployTarget
	red   *credRedactor
}

// cutOffPrefixAt reports whether text ends a word with a proper prefix (4 bytes or more) of the
// spelling: PostgreSQL truncates the user and database names in the startup packet to 63 bytes
// before it reports them, so a long name with the password near its end is echoed cut off. "Ends
// a word" is the end of the text, a quote, a bracket or white space, so an ordinary word that
// merely starts like the password is not withheld.
func cutOffPrefixAt(text, spelling string) bool {
	const minPrefix = 4
	for k := minPrefix; k < len(spelling); k++ {
		prefix := spelling[:k]
		for from := 0; ; {
			i := strings.Index(text[from:], prefix)
			if i < 0 {
				break
			}
			end := from + i + k
			if end == len(text) || strings.IndexByte("\"'`)]> \t\r\n", text[end]) >= 0 {
				return true
			}
			from += i + 1
		}
	}
	return false
}
