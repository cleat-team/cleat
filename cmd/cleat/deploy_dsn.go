package main

// Which database a connection string names (cleat#4878 S5).
//
// `cleat deploy --db` accepts a PostgreSQL, MySQL or SQL Server string, and the three drivers read
// three different grammars. Some strings are valid in more than one of them, and each driver reads
// the SAME bytes as a different destination:
//
//	server=first;uid=u;pwd=P;app=x:Q;server=h;y=@tcp(m)/d
//
// is a SQL Server string to msdsn (the last `server` wins: h), and a MySQL string to go-sql-driver
// (user `...app=x`, password `Q;server=h;y=`, address m). Guessing wrong deploys to a database the
// operator did not name, with credentials meant for another.
//
// The rule here is therefore: classify by scheme prefix first, and otherwise by which grammars CLAIM
// the string; when two grammars of different dialects claim it, REFUSE, and say how to write each
// dialect unambiguously. Refusing is always safe; guessing is not. The unambiguous spellings are
// provable by construction, which is what the advice relies on (see errAmbiguousDSN):
//
//   - a `postgres://` / `postgresql://` URL is PostgreSQL, a `sqlserver://` URL is SQL Server, by
//     prefix, before any other rule looks at the string;
//   - a MySQL native DSN with no `;`, no white space, and no `=` before its first `?` cannot be
//     claimed by either keyword grammar: lib/pq splits on white space and ends a key at `=`, msdsn
//     splits on `;` and ends a key at `=`, so each would have to read a key that contains `@`, `(`,
//     `/` or `?`, which is none of their key names.

import (
	"errors"
	"reflect"
	"strings"
	"unicode"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
	"github.com/microsoft/go-mssqldb/msdsn"
)

// dsnClass is classifyDSN's decision.
type dsnClass struct {
	// Dialect is zero when Refused is set.
	Dialect dbDialect
	// Refused is fixed text (never derived from the string) for a string that cannot be used.
	Refused string
	// SchemeRefusal is true when Refused is an unsupported scheme rather than an ambiguity.
	SchemeRefusal bool
}

const (
	errMySQLURLText = "the mysql:// URL form is not accepted: the MySQL driver reads its own native form, user:password@tcp(host:3306)/database"
	errMSSQLURLText = "this SQL Server form is not accepted: use sqlserver://user:password@host:1433?database=name, or an ADO string starting with server="
	errODBCText     = "the odbc: connection string form is not accepted by cleat deploy; use sqlserver://user:password@host:1433?database=name, or an ADO string starting with server="
	errSchemeCase   = "write the sqlserver:// scheme in lower case: the SQL Server driver reads any other spelling as an ADO string"
	// errAmbiguousDSN names, for each dialect, a spelling no other dialect can claim.
	errAmbiguousDSN = "this connection string can be read as more than one database, so cleat will not guess which one you meant. " +
		"Write it so only one reading exists: a postgres:// URL for PostgreSQL; a sqlserver:// URL for SQL Server; " +
		"for MySQL the native form user:password@tcp(host:3306)/database?params with no ';' and no white space anywhere in it " +
		"and no '=' before the '?' (the MySQL driver does not decode percent-escapes in the user name or password, so " +
		"escaping them would change the credential; use a MySQL user and password without those characters)"
)

// pqParamNames is lib/pq's own parameter set: the `postgres:` struct tags of pq.Config, read by
// reflection, so a lib/pq release that adds one is picked up without an edit here.
var pqParamNames = func() map[string]bool {
	m := map[string]bool{}
	t := reflect.TypeOf(pq.Config{})
	for i := 0; i < t.NumField(); i++ {
		if tag := t.Field(i).Tag.Get("postgres"); tag != "" && tag != "-" {
			m[strings.Split(tag, ",")[0]] = true
		}
	}
	return m
}()

// Keys that name a destination. A destination is where a connection goes; a string in which two
// grammars name different ones is the dangerous kind.
var (
	pqDestinationKeys  = map[string]bool{"host": true, "hostaddr": true, "port": true, "service": true}
	adoDestinationKeys = map[string]bool{"server": true, "data source": true, "address": true, "addr": true, "network address": true, "port": true, "failoverpartner": true, "failover partner": true, "failoverport": true, "pipe": true, "protocol": true}
	// The catalog a connection writes to. The SQL Server parser keeps the LAST assignment, so one
	// in the MySQL password or database zone beats a catalog written in the head. A catalog that
	// appears only after the head is what the genuine ADO control looks like, and is not refused.
	adoCatalogKeys = map[string]bool{"database": true, "initial catalog": true}
	adoServerKeys  = map[string]bool{"server": true, "data source": true, "address": true, "addr": true, "network address": true}
)

// kvSpan is one key/value pair read out of a keyword-style string, with byte offsets into it.
type kvSpan struct {
	Key                        string
	KeyStart, ValStart, ValEnd int
	Quoted                     bool
	Value                      string // decoded
}

// pqKeywordPairs tokenizes s as lib/pq's fromDSN does (connector.go, v1.12.3): a key runs to white
// space or '='; a value is single-quoted with '\' escapes, or bare to white space with '\' escapes.
func pqKeywordPairs(s string) ([]kvSpan, error) {
	var rs []rune
	var offs []int
	for i, r := range s {
		rs = append(rs, r)
		offs = append(offs, i)
	}
	offs = append(offs, len(s))
	i := 0
	next := func() (rune, bool) {
		if i >= len(rs) {
			return 0, false
		}
		r := rs[i]
		i++
		return r, true
	}
	skipSpaces := func() (rune, bool) {
		r, ok := next()
		for unicode.IsSpace(r) && ok {
			r, ok = next()
		}
		return r, ok
	}
	// off is the byte offset of the rune most recently returned by next.
	off := func() int { return offs[i-1] }
	var out []kvSpan
	for {
		var keyRunes, valRunes []rune
		r, ok := skipSpaces()
		if !ok {
			break
		}
		keyStart := off()
		for !unicode.IsSpace(r) && r != '=' {
			keyRunes = append(keyRunes, r)
			if r, ok = next(); !ok {
				break
			}
		}
		if r != '=' {
			r, ok = skipSpaces()
		}
		if r != '=' || !ok {
			return nil, errors.New("missing = after a key")
		}
		if r, ok = skipSpaces(); !ok {
			out = append(out, kvSpan{Key: string(keyRunes), KeyStart: keyStart, ValStart: len(s), ValEnd: len(s)})
			break
		}
		sp := kvSpan{Key: string(keyRunes), KeyStart: keyStart, ValStart: off()}
		if r != '\'' {
			for !unicode.IsSpace(r) {
				if r == '\\' {
					if r, ok = next(); !ok {
						return nil, errors.New("missing character after backslash")
					}
				}
				valRunes = append(valRunes, r)
				if r, ok = next(); !ok {
					sp.ValEnd = len(s)
					break
				}
				sp.ValEnd = off()
			}
		} else {
			sp.Quoted = true
		quote:
			for {
				if r, ok = next(); !ok {
					return nil, errors.New("unterminated quoted string literal")
				}
				switch r {
				case '\'':
					break quote
				case '\\':
					r, _ = next()
					fallthrough
				default:
					valRunes = append(valRunes, r)
				}
			}
			sp.ValEnd = off() + 1
		}
		sp.Value = string(valRunes)
		out = append(out, sp)
	}
	return out, nil
}

// adoParts splits s as msdsn's splitAdoConnectionStringParts does (';' outside double quotes ends
// a part; '""' inside quotes is one quote) and reads each part as msdsn's splitConnectionString
// does: the key is the text before the first '=', trimmed and lower-cased.
func adoParts(s string) []kvSpan {
	var out []kvSpan
	inQuotes := false
	start := 0
	flush := func(end int) {
		part := s[start:end]
		if len(part) == 0 {
			return
		}
		sp := kvSpan{KeyStart: start, ValStart: end, ValEnd: end}
		key := part
		if eq := strings.IndexByte(part, '='); eq >= 0 {
			key = part[:eq]
			sp.ValStart = start + eq + 1
			v := strings.TrimSpace(part[eq+1:])
			if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
				v = strings.ReplaceAll(v[1:len(v)-1], `""`, `"`)
				sp.Quoted = true
			}
			sp.Value = v
		}
		sp.Key = strings.TrimSpace(strings.ToLower(key))
		if sp.Key != "" {
			out = append(out, sp)
		}
	}
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '"':
			if inQuotes && i+1 < len(s) && s[i+1] == '"' {
				i++
			} else {
				inQuotes = !inQuotes
			}
		case s[i] == ';' && !inQuotes:
			flush(i)
			start = i + 1
		}
	}
	flush(len(s))
	return out
}

// mysqlLayout is go-sql-driver/mysql's cut of a native DSN (dsn.go ParseDSN), without validating:
// Slash is the last '/'; At the last '@' before it; Colon the first ':' before At; the user is
// s[:Colon] (or s[:At]), and the password s[Colon+1:At]. It percent-decodes only what follows Slash.
type mysqlLayout struct{ Slash, At, Colon int }

// userEnd is where the user name ends. Bytes before it can select a dialect (the user name may
// hold any byte but ':'); bytes from it to Slash are the password, network and address, which a
// MySQL server reads as data and so can hold any byte at all.
func (l mysqlLayout) userEnd() int {
	switch {
	case l.Colon >= 0:
		return l.Colon
	case l.At >= 0:
		return l.At
	}
	return 0
}

func mysqlCut(s string) (mysqlLayout, bool) {
	slash := strings.LastIndexByte(s, '/')
	if slash < 0 {
		return mysqlLayout{}, false
	}
	l := mysqlLayout{Slash: slash, At: strings.LastIndexByte(s[:slash], '@'), Colon: -1}
	if l.At >= 0 {
		l.Colon = strings.IndexByte(s[:l.At], ':')
	}
	return l, true
}

// mysqlNativePrefix is the shape the driver's grammar has: an '@', or a bare network prefix.
func mysqlNativePrefix(s string) bool {
	if strings.Contains(s, "@") {
		return true
	}
	for _, p := range []string{"(", "tcp(", "tcp4(", "tcp6(", "unix(", "/", "tcp/", "unix/"} {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// mysqlLayoutAt is the layout the zones use: the cut at the LAST '/' whose prefix the real
// mysql.ParseDSN accepts. A suffix error (a bad %-escape, an unknown parameter) therefore cannot
// turn the data zone back into the head.
func mysqlLayoutAt(s string) (mysqlLayout, bool) {
	if !mysqlNativePrefix(s) {
		return mysqlLayout{}, false
	}
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] != '/' {
			continue
		}
		if _, err := mysql.ParseDSN(s[:i+1]); err != nil {
			continue
		}
		return mysqlCut(s[:i+1])
	}
	return mysqlLayout{}, false
}

type zone int

const (
	zoneHead     zone = iota // the user name: may select a dialect
	zoneVerbatim             // password, network, address: MySQL data
	zoneData                 // after the last '/': the database name and parameters: MySQL data
)

type dsnScan struct {
	native bool // a MySQL native layout ends at some '/'
	lay    mysqlLayout
	pairs  []kvSpan
	pairOK bool
	ado    []kvSpan
}

func (sc *dsnScan) zoneOf(p int) zone {
	if !sc.native {
		return zoneHead
	}
	switch {
	case p > sc.lay.Slash:
		return zoneData
	case p >= sc.lay.userEnd():
		return zoneVerbatim
	}
	return zoneHead
}

func scanDSN(s string) *dsnScan {
	sc := &dsnScan{ado: adoParts(s)}
	sc.lay, sc.native = mysqlLayoutAt(s)
	sc.pairs, sc.pairOK = nil, false
	if p, err := pqKeywordPairs(s); err == nil {
		sc.pairs, sc.pairOK = p, true
	}
	return sc
}

// insidePQQuotedValue: a server key inside custom.setting='x;server=h' is text in a PostgreSQL
// value, not an ADO assignment.
func (sc *dsnScan) insidePQQuotedValue(p int) bool {
	for _, kv := range sc.pairs {
		if kv.Quoted && kv.ValStart <= p && p < kv.ValEnd {
			return true
		}
	}
	return false
}

// adoKeys lists the ADO parts whose key is in keys, outside every quoted lib/pq value, by zone.
func (sc *dsnScan) adoKeys(keys map[string]bool) (head, verb, data bool) {
	for _, kv := range sc.ado {
		if !keys[kv.Key] || sc.insidePQQuotedValue(kv.KeyStart) {
			continue
		}
		switch sc.zoneOf(kv.KeyStart) {
		case zoneHead:
			head = true
		case zoneVerbatim:
			verb = true
		default:
			data = true
		}
	}
	return
}

// pqKeys lists the lib/pq pairs whose key is a lib/pq parameter, by zone. dest limits it to the
// destination keys (host, hostaddr, port, service).
func (sc *dsnScan) pqKeys(dest bool) (head, verb, data bool) {
	for _, kv := range sc.pairs {
		if !pqParamNames[kv.Key] || (dest && !pqDestinationKeys[kv.Key]) {
			continue
		}
		switch sc.zoneOf(kv.KeyStart) {
		case zoneHead:
			head = true
		case zoneVerbatim:
			verb = true
		default:
			data = true
		}
	}
	return
}

// pgParamShaped: a key that could name a PostgreSQL run-time parameter. A MySQL native string's
// first key always holds ':', '@', '(', '/' or '?'.
func pgParamShaped(k string) bool {
	if k == "" {
		return false
	}
	for i, r := range k {
		switch {
		case r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'):
		case i > 0 && (r >= '0' && r <= '9' || r == '.'):
		default:
			return false
		}
	}
	return true
}

// classifyDSN decides which dialect s names, or refuses it. s is already trimmed.
func classifyDSN(s string) dsnClass {
	lower := strings.ToLower(s)
	switch {
	case strings.HasPrefix(lower, "mysql://"):
		return dsnClass{Refused: errMySQLURLText, SchemeRefusal: true}
	case strings.HasPrefix(lower, "mssql://"), strings.HasPrefix(lower, "jdbc:sqlserver:"):
		return dsnClass{Refused: errMSSQLURLText, SchemeRefusal: true}
	case strings.HasPrefix(lower, "odbc:"):
		return dsnClass{Refused: errODBCText, SchemeRefusal: true}
	case strings.HasPrefix(s, "sqlserver://"):
		return dsnClass{Dialect: dialectMSSQL}
	case strings.HasPrefix(lower, "sqlserver://"):
		return dsnClass{Refused: errSchemeCase, SchemeRefusal: true}
	case strings.HasPrefix(s, "postgres://"), strings.HasPrefix(s, "postgresql://"):
		return dsnClass{Dialect: dialectPostgres}
	}

	sc := scanDSN(s)
	adoHead, _, _ := sc.adoKeys(adoServerKeys)
	_, adoDestVerb, adoDestData := sc.adoKeys(adoDestinationKeys)
	catHead, catVerb, catData := sc.adoKeys(adoCatalogKeys)
	pqHead, _, pqData := sc.pqKeys(false)
	_, pqDestVerb, pqDestData := sc.pqKeys(true)

	refuse := dsnClass{Refused: errAmbiguousDSN}

	if sc.native {
		switch {
		// A destination of another grammar in the database name or parameters. The MySQL driver
		// reads all of it as the database name on the address before it.
		case adoDestData || pqDestData:
			return refuse
		// The head selects a grammar and a second destination for that grammar sits in the
		// MySQL password: the head driver would use the later one (msdsn keeps the last server;
		// lib/pq the last host).
		case adoHead && adoDestVerb, pqHead && pqDestVerb:
			return refuse
		// The head names the catalog and a later one sits in the MySQL password or database
		// zone: msdsn keeps the last.
		// A catalog in the MySQL password (the verbatim zone) is refused even when the head
		// names none: msdsn would still take it, and MySQL reads it as part of the password.
		case adoHead && (catVerb || catHead && catData):
			return refuse
		// Keys of both keyword grammars in the head.
		case adoHead && pqHead:
			return refuse
		// A lib/pq parameter in the database name with none in the head.
		case pqData && !pqHead:
			return refuse
		case adoHead:
			return dsnClass{Dialect: dialectMSSQL}
		case pqHead:
			return dsnClass{Dialect: dialectPostgres}
		}
		// Nothing in the head selects a grammar, and the driver reads the string as MySQL: a
		// string made only of parameter-shaped keys beside a native layout is not a PostgreSQL
		// claim worth guessing on.
		return dsnClass{Dialect: dialectMySQL}
	}

	adoClaims := adoHead
	pqClaims := pqHead
	switch {
	case adoClaims && pqClaims:
		return refuse
	case pqClaims:
		return dsnClass{Dialect: dialectPostgres}
	case adoClaims:
		return dsnClass{Dialect: dialectMSSQL}
	}
	if sc.pairOK && len(sc.pairs) > 0 {
		shaped := true
		for _, kv := range sc.pairs {
			if !pgParamShaped(kv.Key) {
				shaped = false
			}
		}
		if shaped {
			return dsnClass{Dialect: dialectPostgres}
		}
	}
	// A native-looking string whose layout the driver rejects keeps its hint: the other commands
	// say it is MySQL, and `cleat deploy` reports the parse failure.
	if strings.Contains(lower, "@tcp(") {
		return dsnClass{Dialect: dialectMySQL}
	}
	return dsnClass{Dialect: dialectPostgres}
}

// mssqlConfig parses an SQL Server string; the caller never prints the parser's message.
func mssqlConfig(s string) (msdsn.Config, error) { return msdsn.Parse(s) }
