package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

var randRead = rand.Read

// ErrTenantNotFound is returned by a write keyed on a tenant id that matched
// no row, so a caller can tell "changed" from "there is no such tenant"
// rather than getting the same nil error for both. A background sweep
// reading a stale id (a tenant deleted between its read and its write) needs
// this distinction as much as an HTTP caller eventually will.
var ErrTenantNotFound = errors.New("auth: tenant not found")

// TenantStore provides CRUD operations for tenants and their API keys.
//
// It carries a dialect because its statements cannot be written once. The
// three databases disagree about all four things this file touches:
//
//	                 postgres                 mysql                 mssql
//	table            admin.tenant_api_keys    tenant_api_keys       admin.tenant_api_keys
//	placeholders     $1 $2 …                  ? ? …                 @p1 @p2 …
//	key_id           DEFAULT gen_random_uuid  no default            DEFAULT NEWID()
//	now()            now()                    NOW(6)                SYSUTCDATETIME()
//
// MySQL has no `admin` schema -- schema and database are the same namespace
// there, so `admin.tenant_api_keys` is read as a database called `admin` and
// fails with "Error 1049 (42000): Unknown database 'admin'". And MySQL's
// key_id has no default, so the INSERT has to supply one.
//
// The engine's READ path already knew all this: MySQLStore.ResolveTenantFromAPIKey
// queries an unqualified `tenant_api_keys` with `?`, and the MSSQL one carries a
// comment about the schema qualifier specifically. Only the write side was
// PostgreSQL-only -- IMPROVEMENT-PLAN issue #769's shape exactly, an unwired
// write path behind a complete read path.
type TenantStore struct {
	db      *sql.DB
	dialect string

	// afterTombstonePrecheck, when set, runs in ProvisionTenant between the early tombstone check and
	// everything that follows. It exists so a test can drop a tenant in exactly that gap; it is nil in
	// production and nothing outside this package can set it.
	afterTombstonePrecheck func()

	afterDropHeadLock func(string)
	beforeDropCount   func()
	beforeDropDelete  func()
	afterDropRoutine  func()
	beforeDropCommit  func()

	afterReleaseInventory func()
	beforeTombstoneDelete func()

	// Synchronization points of the drained routes and the recovery mint (cleat#3552 S5c-2b). Nil in
	// production and set only by a test through export_test.go.
	//
	// afterDrainedLock runs after a drained request has locked the tenant's row and before it reads the
	// database clock; beforeDrainedCommit runs after the write and before the commit; afterRecoveryCompare
	// runs after MintRecoveryKey's incarnation compare, which is itself after the row lock.
	afterDrainedLock     func()
	beforeDrainedCommit  func()
	afterRecoveryCompare func()
}

// NewTenantStore creates a TenantStore for PostgreSQL.
//
// Kept for callers that know they are on PostgreSQL. Anything reachable from a
// --driver flag must use NewTenantStoreForDialect instead, or it writes
// PostgreSQL SQL to whatever it was actually given.
func NewTenantStore(db *sql.DB) *TenantStore {
	return &TenantStore{db: db, dialect: DialectPostgres}
}

// Dialect names for NewTenantStoreForDialect. They match cmd/cleat-worker's
// --driver values so a caller can pass the flag through unchanged.
const (
	DialectPostgres = "postgres"
	DialectMySQL    = "mysql"
	DialectMSSQL    = "mssql"
)

// NewTenantStoreForDialect creates a TenantStore for a named dialect.
//
// An unrecognised dialect is an error rather than a silent fallback to
// PostgreSQL: falling back is what produced the original defect's symptom, a
// message about a missing database rather than about the driver.
func NewTenantStoreForDialect(db *sql.DB, dialect string) (*TenantStore, error) {
	switch dialect {
	case DialectPostgres, DialectMySQL, DialectMSSQL:
		return &TenantStore{db: db, dialect: dialect}, nil
	default:
		return nil, fmt.Errorf("auth: unknown dialect %q (want %q, %q or %q)",
			dialect, DialectPostgres, DialectMySQL, DialectMSSQL)
	}
}

// CreateTenant creates a new tenant under the given org. Returns the tenant ID.
//
// orgID IS REQUIRED, and immutable once set -- enforced by a database
// trigger (cleat#1898's migration), not just this signature. Every tenant
// records its org at creation; the alternative is a backfill over tenants
// whose org nobody recorded, which is exactly what this avoids. See
// cleat-internal/org-model-design-2026-09-18.md for the model:
// a microservice maps to a tenant, an org groups a customer's tenants and
// is the billing and ownership entity.
func (s *TenantStore) CreateTenant(ctx context.Context, name, displayName string, orgID uuid.UUID) (uuid.UUID, error) {
	stmt, err := createTenantStmt(s.dialect)
	if err != nil {
		return uuid.Nil, err
	}
	// The id is made here rather than returned by the database. That is what
	// lets this run on SQL Server: PostgreSQL's RETURNING has no MySQL
	// equivalent and SQL Server spells it OUTPUT, so a statement that asks the
	// database for the id needs a different shape per dialect. One that
	// supplies it needs only a different placeholder (cleat#3552). It is also
	// the shape a caller-chosen id needs, so that is a parameter away.
	tid := uuid.New()
	// String(), not the uuid.UUID: SQL Server's driver is handed the text form
	// and converts it to a uniqueidentifier, as seedTenant in this package's
	// tests already does.
	if _, err := s.db.ExecContext(ctx, stmt, tid.String(), name, displayName, orgID.String()); err != nil {
		return uuid.Nil, err
	}
	return tid, nil
}

// createTenantStmt returns the INSERT for a dialect. A function so the shapes
// can be asserted without a database, like createAPIKeyStmt below.
//
// MySQL is refused, not given a shape: it is single-tenant by decision
// (tiers.yaml, which also says where it is enforced: a database constraint would reject
// a second tenant anyway), so a statement for it would be one that cannot succeed.
func createTenantStmt(dialect string) (string, error) {
	switch dialect {
	case DialectPostgres:
		return `INSERT INTO admin.tenants (tenant_id, name, display_name, org_id) VALUES ($1, $2, $3, $4)`, nil
	case DialectMSSQL:
		return `INSERT INTO admin.tenants (tenant_id, name, display_name, org_id) VALUES (@p1, @p2, @p3, @p4)`, nil
	default:
		return "", fmt.Errorf("auth: CreateTenant is not supported for %s: multi-tenancy is PostgreSQL and SQL Server only", dialect)
	}
}

// CreateAPIKey creates an API key for a tenant, with no expiry and no OAuth
// identity. Returns the plaintext key (only returned once — caller must store
// it). The database stores sha256(key).
//
// This is the permanent-service-key path. OAuth login mints through
// CreateOAuthAPIKey below, which cannot produce a key without an expiry.
//
// rawKey must be a high-entropy, randomly generated value — in practice
// always the output of GenerateAPIKey below (32 bytes from crypto/rand).
// SHA-256 is used, not a slow password KDF, because every production caller
// passes a GenerateAPIKey() value: a 256-bit random token has no meaningful
// offline brute-force surface even hashed with a fast function, unlike a
// low-entropy user-chosen password. The hash exists so the plaintext key
// is never persisted and so lookups can use a DB equality index
// (ResolveTenantFromAPIKey does `WHERE key_hash = $1`); it is not a
// password-verification barrier. CodeQL's go/weak-sensitive-data-hashing
// rule flags this call; dismissed with that reasoning, and the RULE ID is
// the anchor here deliberately rather than an alert number.
//
// A dismissal is keyed to a fingerprint that includes the location, so a
// refactor that moves this call re-raises it as a NEW alert carrying no
// memory of the decision. That has already happened once: alert #12 was
// dismissed against line 53, the hash moved here when it was factored into
// the shared createAPIKey below, and the same finding returned as alert #16.
// An earlier version of this comment named #12, which was closed -- so a
// reader who followed it found a dismissed alert and concluded nothing was
// outstanding, while #16 sat open for three weeks.
//
// Go has no inline CodeQL suppression (the // codeql[...] form covers C/C++,
// C#, Java, JS/TS, Python, Ruby, Swift and Kotlin, not Go), so a future
// refactor can re-raise this again. CHECK FOR AN OPEN ALERT rather than
// trusting a number recorded in this comment.
//
// If a caller is ever added that lets a tenant supply their own key text,
// that precondition breaks and this needs to move to bcrypt/scrypt/argon2
// (golang.org/x/crypto is already a dependency) with a versioned-hash
// migration path for existing rows.
func (s *TenantStore) CreateAPIKey(ctx context.Context, tenantID uuid.UUID, description, rawKey string) error {
	return s.createAPIKey(ctx, tenantID, description, rawKey, nil, nil)
}

// CreateOAuthAPIKey creates an API key that expires, and records the OAuth
// identity it was minted for. cleat#2340.
//
// expiresAt IS A VALUE, NOT A *time.Time, and that is why this is a separate
// entry point rather than two more parameters on CreateAPIKey. The design's
// rule is that an OAuth-minted key must never be permanent: an IdP that omits
// expires_in must not produce a forever credential by omission, and the sweep
// (design item 7, cleat#2340) selects on `expires_at < now()`, so a key without one is
// never collected. A pointer parameter would leave "no expiry" expressible at
// this call site; a value makes it unrepresentable, so the invariant is
// enforced by the signature rather than by every future caller remembering it.
//
// oauthIdentity is "<provider>:<identity>" (migrations/postgres/105,
// migrations/mysql/104). A key that carries one IS an OAuth-minted key --
// design item 4 (cleat#2340) revokes on it when an identity leaves the
// allowlist, and item 7's sweep selects on it -- so there is no second flag that
// could disagree.
//
// Both entry points share one INSERT, below, so they cannot drift on the
// per-dialect spellings that createAPIKeyStmt's own comment is about.
func (s *TenantStore) CreateOAuthAPIKey(ctx context.Context, tenantID uuid.UUID, description, rawKey string, expiresAt time.Time, oauthIdentity string) error {
	return s.createAPIKey(ctx, tenantID, description, rawKey, &expiresAt, &oauthIdentity)
}

// createAPIKey is the single INSERT behind both entry points. expiresAt and
// oauthIdentity are nil for a permanent, non-OAuth key; the drivers write NULL
// for a nil pointer, which is what those columns hold for every row created
// before they existed.
func (s *TenantStore) createAPIKey(ctx context.Context, tenantID uuid.UUID, description, rawKey string, expiresAt *time.Time, oauthIdentity *string) error {
	if err := CheckKeyExpiry(expiresAt); err != nil {
		return err
	}
	keyHash := sha256.Sum256([]byte(rawKey))
	stmt, needsKeyID := createAPIKeyStmt(s.dialect)
	args := []any{tenantID, keyHash[:], description, expiresAt, oauthIdentity}
	if needsKeyID {
		// MySQL's key_id column has no default, unlike PostgreSQL's
		// gen_random_uuid() and SQL Server's NEWID(), so the caller supplies
		// one. Generated here rather than added as a column DEFAULT in a
		// migration: the value is a UUID either way, and changing the schema
		// would make every existing deployment migrate for something the
		// caller can provide.
		args = append([]any{uuid.New()}, args...)
	}
	_, err := s.db.ExecContext(ctx, stmt, args...)
	return err
}

// createAPIKeyStmt returns the INSERT for a dialect, and whether that dialect
// needs key_id supplied.
//
// A function so the three statements can be asserted without a database. What
// they differ in is not cosmetic: the table is admin-qualified on two dialects
// and unqualified on the third, the placeholders differ three ways, and only
// MySQL needs key_id. Getting any one of them wrong fails at run time on a
// dialect the author probably is not running.
func createAPIKeyStmt(dialect string) (stmt string, needsKeyID bool) {
	switch dialect {
	case DialectMySQL:
		return `INSERT INTO tenant_api_keys (key_id, tenant_id, key_hash, description, expires_at, oauth_identity) VALUES (?, ?, ?, ?, ?, ?)`, true
	case DialectMSSQL:
		return `INSERT INTO admin.tenant_api_keys (tenant_id, key_hash, description, expires_at, oauth_identity) VALUES (@p1, @p2, @p3, @p4, @p5)`, false
	default:
		return `INSERT INTO admin.tenant_api_keys (tenant_id, key_hash, description, expires_at, oauth_identity) VALUES ($1, $2, $3, $4, $5)`, false
	}
}

// ResolveTenantFromAPIKey turns an API key hash into a tenant, on a connection
// that is NOT scoped to any tenant.
//
// That is the whole point of it living here rather than only on the engine's
// per-tenant stores. Resolving the key is what TELLS you which tenant's store
// to open, so a lookup that must already know the tenant is circular.
//
// PostgreSQL defines admin.tenant_api_keys in migrations/postgres/001_schema.sql
// without an RLS policy. Authentication reads the table before it has identified
// a tenant and established the tenant context.
//
// On PostgreSQL and SQL Server a tenant-scoped pool reaches the table anyway --
// one database, isolation by RLS or by session context -- so running the lookup
// through such a pool was harmless and stayed invisible. On MySQL, tenant
// isolation IS a database boundary (one database per tenant), so the same code
// wrote keys to the base database and read them from the tenant's, and every
// authenticated request 401'd. See cleat#866.
func (s *TenantStore) ResolveTenantFromAPIKey(ctx context.Context, keyHash []byte) (uuid.UUID, error) {
	tenantID, _, err := s.ResolveAPIKey(ctx, keyHash)
	return tenantID, err
}

// ResolveAPIKey is ResolveTenantFromAPIKey plus the key's own id (cleat#3623), which the middleware
// records as the request's subject. It answers through ResolveAPIKeyGrant, the one statement, so the
// tenant, the key id and the grant can never come from lookups that disagree, and the expiry and disabled
// clauses are written once. It drops the grant.
func (s *TenantStore) ResolveAPIKey(ctx context.Context, keyHash []byte) (tenantID, keyID uuid.UUID, err error) {
	tenantID, keyID, _, _, _, _, err = s.ResolveAPIKeyGrant(ctx, keyHash)
	return tenantID, keyID, err
}

// ResolveAPIKeyGrant is ResolveAPIKey plus the key's act_on_behalf grant (cleat#4514 S3), read in the same
// statement. It satisfies GrantResolver. actOnBehalf is false for a key with no grant, whatever the other
// three values hold (a NULL column scans as its zero value). It answers through ResolveAPIKeyIncarnation, the
// one scan of the one statement, and drops the incarnation.
func (s *TenantStore) ResolveAPIKeyGrant(ctx context.Context, keyHash []byte) (tenantID, keyID uuid.UUID, actOnBehalf bool, issuer, audience string, maxAgeSeconds int64, err error) {
	rk, err := s.ResolveAPIKeyIncarnation(ctx, keyHash)
	if err != nil {
		return uuid.Nil, uuid.Nil, false, "", "", 0, err
	}
	return rk.TenantID, rk.KeyID, rk.ActOnBehalf, rk.Issuer, rk.Audience, rk.MaxAgeSeconds, nil
}

// TenantStore is the only IncarnationResolver. Asserted in production code so it is always compiled: an
// optional interface that its one implementer quietly stops satisfying is a mechanism wired to nothing
// (cleat#3552 S5e).
var _ IncarnationResolver = (*TenantStore)(nil)

// ResolveAPIKeyIncarnation is ResolveAPIKeyGrant as a struct, plus the incarnation of the key's tenant row
// (cleat#3552 S5e). It is the only scan of resolveAPIKeyStmt, so the tenant, the key, the grant and the
// incarnation come from one statement and cannot disagree. On MySQL it reports HasIncarnation=false (D41):
// MySQL has no admin.tenants to join, and the guarded routes answer 501 there.
func (s *TenantStore) ResolveAPIKeyIncarnation(ctx context.Context, keyHash []byte) (ResolvedKey, error) {
	var (
		flag    sql.NullBool
		gIssuer sql.NullString
		gAud    sql.NullString
		gMaxAge sql.NullInt64
		inc     sql.NullInt64
	)
	rk := ResolvedKey{}
	switch s.dialect {
	case DialectMSSQL:
		// SQL Server returns UNIQUEIDENTIFIER in a byte order the uuid package does
		// not scan directly, so BOTH columns are converted in the projection and parsed
		// here -- the same shape as MSSQLStore.ResolveAPIKey (engine/mssql_deployment.go).
		// engine's TestMSSQLUUIDColumnsAreConvertedInProjections enforces this across
		// the tree and caught the first version of this function, which selected the
		// raw column.
		var rawTenant, rawKey string
		if err := s.db.QueryRowContext(ctx, resolveAPIKeyStmt(s.dialect), keyHash).Scan(&rawTenant, &rawKey, &flag, &gIssuer, &gAud, &gMaxAge, &inc); err != nil {
			return ResolvedKey{}, err
		}
		tenantID, err := uuid.Parse(rawTenant)
		if err != nil {
			return ResolvedKey{}, fmt.Errorf("resolve tenant from api key: parse tenant uuid: %w", err)
		}
		keyID, err := uuid.Parse(rawKey)
		if err != nil {
			return ResolvedKey{}, fmt.Errorf("resolve tenant from api key: parse key uuid: %w", err)
		}
		rk.TenantID, rk.KeyID = tenantID, keyID
	case DialectMySQL:
		// The MySQL statement selects no incarnation column and stays byte-identical to what shipped.
		if err := s.db.QueryRowContext(ctx, resolveAPIKeyStmt(s.dialect), keyHash).Scan(&rk.TenantID, &rk.KeyID, &flag, &gIssuer, &gAud, &gMaxAge); err != nil {
			return ResolvedKey{}, err
		}
	default:
		if err := s.db.QueryRowContext(ctx, resolveAPIKeyStmt(s.dialect), keyHash).Scan(&rk.TenantID, &rk.KeyID, &flag, &gIssuer, &gAud, &gMaxAge, &inc); err != nil {
			return ResolvedKey{}, err
		}
	}
	rk.ActOnBehalf = flag.Valid && flag.Bool
	rk.Issuer, rk.Audience, rk.MaxAgeSeconds = gIssuer.String, gAud.String, gMaxAge.Int64
	// A NULL incarnation (the LEFT JOIN found no tenant row, or the column is NULL) is "no incarnation",
	// never zero.
	rk.Incarnation, rk.HasIncarnation = inc.Int64, inc.Valid
	return rk, nil
}

// resolveAPIKeyStmt mirrors createAPIKeyStmt: same table per dialect, same
// placeholder style. The two must agree about WHERE the row lives, and cleat#866
// is what happens when the write and the read disagree.
//
// cleat#2352: each statement also excludes an expired key, the same way it
// already excludes a disabled one. expires_at IS NULL means "no expiry" (the
// default for every key created before migration 105/104/105 landed, and for
// any manually-provisioned service key since), so that half of the OR is what
// keeps every existing key authenticating exactly as before this change.
//
// cleat#3552 S5e: the PostgreSQL and SQL Server statements also return the tenant row's incarnation, so the
// key names the incarnation it authenticated as in the SAME statement. The join is a LEFT JOIN on purpose:
// it exists for one more column, and no key may change whether it authenticates (the WHERE is untouched, and
// is deliberately left unqualified: of the names it uses, only tenant_id exists on both tables and the
// projection and the ON qualify that one). A missing tenant row reads as a NULL incarnation, which is "no
// incarnation". On SQL Server the table hint holds the key row's shared lock to the end of the statement, so
// a concurrent UPDATE of that key row waits for it; the statement's cost is UNMEASURED.
func resolveAPIKeyStmt(dialect string) string {
	switch dialect {
	case DialectMySQL:
		// No admin schema: schema and database are one namespace in MySQL, and
		// the keys live in the base database the DSN names.
		return `SELECT tenant_id, key_id, act_on_behalf, on_behalf_issuer, on_behalf_audience, on_behalf_max_age_seconds FROM tenant_api_keys WHERE key_hash = ? AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at > NOW(6))`
	case DialectMSSQL:
		return `SELECT LOWER(CONVERT(NVARCHAR(36), k.tenant_id)), LOWER(CONVERT(NVARCHAR(36), key_id)), act_on_behalf, on_behalf_issuer, on_behalf_audience, on_behalf_max_age_seconds, t.incarnation FROM admin.tenant_api_keys k WITH (REPEATABLEREAD) LEFT JOIN admin.tenants t ON t.tenant_id = k.tenant_id WHERE key_hash = @p1 AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at > SYSUTCDATETIME())`
	default:
		return `SELECT k.tenant_id, key_id, act_on_behalf, on_behalf_issuer, on_behalf_audience, on_behalf_max_age_seconds, t.incarnation FROM admin.tenant_api_keys k LEFT JOIN admin.tenants t ON t.tenant_id = k.tenant_id WHERE key_hash = $1 AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at > now())`
	}
}

// RevokeAPIKey revokes an API key.
func (s *TenantStore) RevokeAPIKey(ctx context.Context, keyID uuid.UUID) error {
	// Same reasoning as CreateTenant: no production caller, and now() /
	// NOW(6) / SYSUTCDATETIME() differ alongside the placeholders. Refuses
	// rather than guessing.
	if s.dialect != DialectPostgres {
		return fmt.Errorf("auth: RevokeAPIKey is not implemented for %s", s.dialect)
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE admin.tenant_api_keys SET disabled_at = now() WHERE key_id = $1 AND disabled_at IS NULL`, keyID)
	return err
}

// RevokeAPIKeyByHash revokes an API key by its sha256 hash rather than its
// key_id.
//
// cleat#2352. RevokeAPIKey exists for an operator who has a key_id from
// --list; this is for a caller that only ever has the hash -- oauthprovider's
// planned logout path (#2340 design v2 §(1)) computes rawKey's hash at mint
// time and links it via oauth_sessions.api_key_hash, and never sees the
// DB-generated key_id (CreateAPIKey does not return it -- see that function's
// own comment on why). Same Postgres-only scope as RevokeAPIKey, for the same
// reason: no production caller on another dialect yet, and now() / NOW(6) /
// SYSUTCDATETIME() differ alongside the placeholders. Refuses rather than
// guessing.
func (s *TenantStore) RevokeAPIKeyByHash(ctx context.Context, keyHash []byte) error {
	if s.dialect != DialectPostgres {
		return fmt.Errorf("auth: RevokeAPIKeyByHash is not implemented for %s", s.dialect)
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE admin.tenant_api_keys SET disabled_at = now() WHERE key_hash = $1 AND disabled_at IS NULL`, keyHash)
	return err
}

// RevokeOAuthAPIKeys soft-disables every live key minted for one OAuth
// identity, and reports how many it disabled. cleat#2340, design item 4.
//
// THE CALLER RENDERS THE TAG, and the only safe renderer is oauthprovider's
// OAuthIdentityTag. The WHERE below is exact string equality against what the
// MINT wrote, and the mint normalises both the value and the type; a caller
// that assembles "provider:identity" by hand from a stored row -- which is
// whatever an operator typed -- matches nothing, silently, and the keys it
// meant to kill keep authenticating until they expire on their own. That is
// cleat#2410, measured, and it is only fixed while every caller uses the
// renderer rather than the layout it produces.
//
// Postgres-only, matching RevokeAPIKeyByHash's scope AND its explicit refusal:
// OAuth login answers 501 on the other two dialects, so no key this could
// disable exists there. A silent fallback would emit PostgreSQL SQL at a
// database that reads `admin.` as a DATABASE name.
func (s *TenantStore) RevokeOAuthAPIKeys(ctx context.Context, oauthIdentity string) (int64, error) {
	if s.dialect != DialectPostgres {
		return 0, fmt.Errorf("auth: RevokeOAuthAPIKeys is not implemented for %s", s.dialect)
	}
	if oauthIdentity == "" {
		// LOUD RATHER THAN EMPTY-HANDED. An empty tag means a caller failed to
		// render one, and the statement would then disable every row an
		// operator had happened to write with an empty oauth_identity -- a
		// revocation nobody asked for, reported as success. Revoking nothing
		// is the correct answer to "revoke the keys of the empty identity",
		// and a caller that meant that can say so directly.
		return 0, fmt.Errorf("auth: RevokeOAuthAPIKeys needs an identity tag")
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE admin.tenant_api_keys SET disabled_at = now()
		 WHERE oauth_identity = $1 AND disabled_at IS NULL`, oauthIdentity)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// RevokeExpiredOAuthAPIKeys soft-disables every OAuth-minted key whose expiry
// has passed, across every tenant, and reports how many it disabled.
// cleat#2340, design v2 §(7).
//
// IT IS NOT WHAT ENFORCES EXPIRY. resolveAPIKeyStmt carries
// `AND (expires_at IS NULL OR expires_at > now())`, so an expired key is
// already refused at read time and this changes no request's outcome. What it
// keeps true is the invariant the table's other readers assume: for a key
// OAuth login minted, `disabled_at IS NULL` means "this key authenticates".
// Without it, an operator asking how many live keys an identity holds -- and
// RevokeOAuthAPIKeys' own rows-affected count, which filters on disabled_at
// alone -- counts credentials that stopped working whenever their expiry went
// by, and that number only ever grows.
//
// THE PREDICATE IS SCOPED TO oauth_identity IS NOT NULL, so a
// manually-provisioned key with an operator-set expires_at is left exactly as
// it is, disabled_at NULL and all. That asymmetry is chosen rather than
// overlooked: un-revoking is not a supported operation in this release, so
// flipping an operator's service key would be a surprise with no supported way
// back, while the read-time check already refuses it correctly.
//
// NO TENANT PARAMETER AND NO RLS CONTEXT, matching the resolver above it: this
// table is read before a tenant is known (migration 061 declined it a policy
// for exactly that reason), so there is nothing to scope by.
//
// IT IS HERE RATHER THAN IN oauthprovider BECAUSE OF A GRANT, and that was
// measured rather than assumed. A plugin reaching this table through
// plugin.AcrossAllTenants runs `SET LOCAL ROLE cleat_sweep` (engine's
// plugin_secrets.go), and cleat_sweep holds no privilege on
// admin.tenant_api_keys at all -- not SELECT, not UPDATE:
//
//	SELECT r.rolname, has_table_privilege(r.rolname, 'admin.tenant_api_keys', 'UPDATE')
//	FROM pg_roles r WHERE r.rolname IN ('cleat_app','cleat_sweep');
//	-- cleat_app  | t
//	-- cleat_sweep| f
//
// So the design's statement, written into the plugin's cross-tenant sweep,
// fails with `permission denied for table tenant_api_keys (42501)` on every
// tick and disables nothing, while logging an error into a background loop
// nobody reads. The worker's own connection is the one that holds the grant --
// the same connection, and the same reason, that Environment.MintOAuthAPIKey
// exists for. The sweep is the same operation on the same table, so it belongs
// on the same side of that boundary.
//
// Postgres-only, matching RevokeOAuthAPIKeys' scope and its explicit refusal:
// OAuth login answers 501 on the other two dialects, so no key this could
// disable exists there, and a silent fallback would emit PostgreSQL SQL at a
// database that reads `admin.` as a DATABASE name.
func (s *TenantStore) RevokeExpiredOAuthAPIKeys(ctx context.Context) (int64, error) {
	if s.dialect != DialectPostgres {
		return 0, fmt.Errorf("auth: RevokeExpiredOAuthAPIKeys is not implemented for %s", s.dialect)
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE admin.tenant_api_keys SET disabled_at = now()
		 WHERE oauth_identity IS NOT NULL
		   AND expires_at < now()
		   AND disabled_at IS NULL`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// TenantFence is what a write of a tenant's suspended flag leaves on its row: the tenant's drain fence and
// its incarnation (cleat#3552, S5c-2a). PostgreSQL and SQL Server only; MySQL's tenants has neither column
// (D41), so a MySQL write answers the zero value.
type TenantFence struct {
	// DrainFence is a value of one global sequence. Every write of suspended = false moves it, to the
	// sequence's next value and whatever the old value was; a write of suspended = true never does.
	DrainFence int64

	// Incarnation is the tenant's incarnation, which no write of the flag changes.
	Incarnation int64
}

// SetTenantSuspended sets or clears a tenant's suspended flag. It is SetTenantSuspendedReturning without
// the row it answers: every caller that does not need the fence still bumps it, because there is one
// statement.
//
// Extracted from cmd/cleatctl/suspendtenant.go, which used to inline this
// UPDATE directly. cleatctl calls this now, and so does
// plugins/tenantlifecycle's trial-expiry sweep, through
// plugin.Environment.SetTenantSuspended -- one implementation instead of two.
// cleat#866 is what two implementations of one write path disagreeing about
// where a row lives looks like; this table has no reason to risk it a second
// time.
//
// Works on every dialect.
//
// Returns ErrTenantNotFound when the update affects zero rows, rather than
// succeeding silently. A caller acting on a tenant id it did not just read
// from this same table -- the sweep, eventually an admin route -- needs to
// be able to tell "suspended" from "no such tenant" rather than getting the
// same nil error for both.
func (s *TenantStore) SetTenantSuspended(ctx context.Context, tenantID uuid.UUID, suspended bool) error {
	_, err := s.SetTenantSuspendedReturning(ctx, tenantID, suspended)
	return err
}

// SetTenantSuspendedReturning is SetTenantSuspended, and answers the tenant's drain fence and incarnation as
// the write left them (cleat#3552, S5c-2a).
//
// Every write of suspended = false moves the drain fence to the next value of admin.tenant_drain_fence_seq,
// including a resume of a tenant that was never suspended and a repeated resume; a write of true leaves it
// alone. "Idempotent" therefore describes the flag only, not the fence. Until S5c-2a a resume wrote one bit
// and needed no RETURNING-shaped workaround; it now does on PostgreSQL and SQL Server, and MySQL keeps the
// old write.
//
// On MySQL the answer is the zero TenantFence: MySQL's tenants has no such columns (D41).
//
// Returns ErrTenantNotFound when no row matches.
func (s *TenantStore) SetTenantSuspendedReturning(ctx context.Context, tenantID uuid.UUID, suspended bool) (TenantFence, error) {
	switch s.dialect {
	case DialectMySQL:
		res, err := s.db.ExecContext(ctx, `UPDATE tenants SET suspended = ? WHERE tenant_id = ?`, suspended, tenantID)
		if err != nil {
			return TenantFence{}, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return TenantFence{}, err
		}
		if n == 0 {
			return TenantFence{}, fmt.Errorf("%w: %s", ErrTenantNotFound, tenantID)
		}
		return TenantFence{}, nil
	case DialectMSSQL:
		// One transaction: the statement draws a sequence value and then writes it or not.
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return TenantFence{}, err
		}
		defer func() { _ = tx.Rollback() }()
		f, err := setTenantSuspendedOn(ctx, tx, s.dialect, suspended, tenantID)
		if err != nil {
			return TenantFence{}, err
		}
		if err := tx.Commit(); err != nil {
			return TenantFence{}, err
		}
		return f, nil
	default:
		return setTenantSuspendedOn(ctx, s.db, s.dialect, suspended, tenantID)
	}
}

// setTenantSuspendedOn is the one statement that writes admin.tenants.suspended on PostgreSQL and SQL Server,
// run on q, which is the pool or a transaction. It scans the row the statement answers, so no caller leaves it
// unread.
//
// PostgreSQL moves the fence in a CASE, which evaluates nextval only for a resume. SQL Server does not take
// NEXT VALUE FOR inside a CASE, so the batch draws @f first: a suspend spends a sequence value and writes
// none, and a gap is harmless because a fence only has to differ. The SQL Server UPDATE answers through
// OUTPUT ... INTO a table variable: admin.tenants has an AFTER UPDATE trigger
// (admin.trg_tenants_org_id_immutable), and SQL Server refuses a bare OUTPUT on such a table (Msg 334).
//
// MySQL has neither column and is refused here, so that a caller cannot route it through a statement whose
// no-row answer is not an UPDATE's.
func setTenantSuspendedOn(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, dialect string, suspended bool, id uuid.UUID) (TenantFence, error) {
	var stmt string
	switch dialect {
	case DialectMSSQL:
		stmt = `DECLARE @f bigint = NEXT VALUE FOR admin.tenant_drain_fence_seq;
DECLARE @out TABLE (drain_fence bigint NOT NULL, incarnation bigint NOT NULL);
UPDATE admin.tenants
   SET suspended = @p1, drain_fence = CASE WHEN @p1 = 1 THEN drain_fence ELSE @f END
OUTPUT INSERTED.drain_fence, INSERTED.incarnation INTO @out
 WHERE tenant_id = @p2;
SELECT drain_fence, incarnation FROM @out;`
	case DialectMySQL:
		return TenantFence{}, errors.New("auth: the drain fence does not exist on MySQL")
	default:
		stmt = `UPDATE admin.tenants SET suspended = $1, drain_fence = CASE WHEN $1 THEN drain_fence ELSE nextval('admin.tenant_drain_fence_seq') END WHERE tenant_id = $2 RETURNING drain_fence, incarnation`
	}
	var f TenantFence
	if err := q.QueryRowContext(ctx, stmt, suspended, id).Scan(&f.DrainFence, &f.Incarnation); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return TenantFence{}, fmt.Errorf("%w: %s", ErrTenantNotFound, id)
		}
		return TenantFence{}, err
	}
	return f, nil
}

// SetTenantAllowsPublicExposure sets or clears a tenant's operator opt-in for
// the `public` exposure class (cleat#1986). The write half of
// engine.TenantExposurePolicyReader -- this works on all three dialects,
// unlike the read interface, for the same reason SetTenantSuspended does: an
// `UPDATE ... WHERE tenant_id = ?` needs no RETURNING-shaped workaround, so
// there is no dialect this refuses. MySQL's row simply has no multi-tenant
// read path consulting it (D1), not a write path that cannot reach it.
//
// Returns ErrTenantNotFound when the update affects zero rows, same
// reasoning as SetTenantSuspended: an operator acting on a tenant id it did
// not just read from this same table needs to be able to tell "granted" from
// "there is no such tenant".
func (s *TenantStore) SetTenantAllowsPublicExposure(ctx context.Context, tenantID uuid.UUID, allow bool) error {
	res, err := s.db.ExecContext(ctx, setTenantAllowsPublicExposureStmt(s.dialect), allow, tenantID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%w: %s", ErrTenantNotFound, tenantID)
	}
	return nil
}

// setTenantAllowsPublicExposureStmt mirrors the per-dialect table naming of
// setTenantSuspendedOn: admin.tenants on PostgreSQL and SQL Server, the unqualified
// tenants on MySQL.
func setTenantAllowsPublicExposureStmt(dialect string) string {
	switch dialect {
	case DialectMySQL:
		return `UPDATE tenants SET allow_public_exposure = ? WHERE tenant_id = ?`
	case DialectMSSQL:
		return `UPDATE admin.tenants SET allow_public_exposure = @p1 WHERE tenant_id = @p2`
	default:
		return `UPDATE admin.tenants SET allow_public_exposure = $1 WHERE tenant_id = $2`
	}
}

// GenerateAPIKey generates a random API key string.
func GenerateAPIKey() string {
	// cleat_sk_ prefix for easy identification in logs
	b := make([]byte, 32)
	_, _ = randRead(b)
	return fmt.Sprintf("cleat_sk_%x", b)
}
