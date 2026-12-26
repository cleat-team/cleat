package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"time"

	"github.com/google/uuid"
)

// A tenant's own API keys: mint, list, revoke. cleat#3552, B2c.
//
// Rotation and revocation belong to the tenant, not to whoever created it (design on #3552, guard
// rule 2). Rotate is mint, deploy, revoke the old; many keys per tenant were always legal, and what
// was missing was the API. These methods are scoped to ONE tenant by construction: every statement
// carries tenant_id, so a key_id that belongs to another tenant is indistinguishable from one that
// does not exist, and no caller can reach across.
//
// All three dialects, unlike RevokeAPIKey and RevokeAPIKeyByHash, which refuse all but PostgreSQL
// because nothing called them. This is the caller. MySQL is single-tenant but a single-tenant
// deployment rotates keys too, and its key table has the same columns bar provisional.

// MaxLiveTenantKeys bounds the keys a tenant may hold at once, so a leaked key cannot be used to
// fill the table. Generous: rotation needs two, and an app with a key per replica needs few more.
const MaxLiveTenantKeys = 25

// maxListedTenantKeys bounds the history listing. Revoked and expired keys stay in the table as history.
const maxListedTenantKeys = 200

// listLimit is the same bound as the text a statement carries.
var listLimit = strconv.Itoa(maxListedTenantKeys)

var (
	// ErrKeyNotFound: the key id is not one of this tenant's. The same error for a key that belongs to
	// another tenant, so the answer is no oracle for which key ids exist.
	ErrKeyNotFound = errors.New("auth: api key not found")
	// ErrLastKey: revoking the tenant's last live key would lock it out. Rotation mints the new key
	// first; a caller that really means it passes force.
	ErrLastKey = errors.New("auth: that is the tenant's last live api key")
	// ErrKeyLimit: the tenant already holds MaxLiveTenantKeys live keys.
	ErrKeyLimit = errors.New("auth: the tenant already holds the maximum number of live api keys")
)

// OnBehalfGrant is a key's act_on_behalf grant (docs/design/attested-actor.md rows 9, 11 and 12): the
// one issuer, the audience and the largest token age under which a request made with the key may present an
// end-user subject token (header X-Cleat-Subject-Token). A key with no grant is a nil *OnBehalfGrant.
//
// A grant changes by minting a new key with the new grant and revoking the old one. Nothing updates the
// columns after the insert.
type OnBehalfGrant struct {
	// Issuer is an https URL. It is "" on a grant written by SQL without one, and the verifier refuses
	// every token for such a grant.
	Issuer string
	// Audience is the app's client id the token's aud claim must name.
	Audience string
	// MaxAge is the largest accepted now-minus-iat.
	MaxAge time.Duration
}

const (
	// MaxOnBehalfMaxAge is the largest max age a grant may carry. A proposal (cleat#4514 S3), not a value
	// the design gives: the design says "a maximum" without a number.
	MaxOnBehalfMaxAge = 24 * time.Hour
	// MinOnBehalfMaxAge is the smallest.
	MinOnBehalfMaxAge = time.Second

	maxOnBehalfIssuer   = 2048
	maxOnBehalfAudience = 512
)

// ErrInvalidOnBehalfGrant: the grant a mint asked for is not acceptable. The message says which part.
var ErrInvalidOnBehalfGrant = errors.New("auth: invalid act_on_behalf grant")

// ValidateOnBehalfGrant is the mint-time check on a grant: an https issuer whose host is a name and not an
// IP literal, with no userinfo, query or fragment; a non-empty audience; and a max age between
// MinOnBehalfMaxAge and MaxOnBehalfMaxAge. The error wraps ErrInvalidOnBehalfGrant.
//
// An IP-literal issuer is refused because the verifier refuses every IP-literal host before it asks the
// tenant's egress allowlist, so such a grant could never verify anything.
func ValidateOnBehalfGrant(g OnBehalfGrant) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidOnBehalfGrant, fmt.Sprintf(format, args...))
	}
	if g.Issuer == "" {
		return bad("issuer is required")
	}
	if len(g.Issuer) > maxOnBehalfIssuer {
		return bad("issuer is longer than %d bytes", maxOnBehalfIssuer)
	}
	u, err := url.Parse(g.Issuer)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return bad("issuer must be an https URL with a host")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return bad("issuer must not carry userinfo, a query or a fragment")
	}
	if _, err := netip.ParseAddr(u.Hostname()); err == nil {
		return bad("issuer host must be a name, not an IP address")
	}
	if g.Audience == "" {
		return bad("audience is required")
	}
	if len(g.Audience) > maxOnBehalfAudience {
		return bad("audience is longer than %d bytes", maxOnBehalfAudience)
	}
	if g.MaxAge < MinOnBehalfMaxAge || g.MaxAge > MaxOnBehalfMaxAge {
		return bad("max age must be between %s and %s", MinOnBehalfMaxAge, MaxOnBehalfMaxAge)
	}
	return nil
}

// TenantKey is a key's metadata. It never carries the secret or the hash: the secret exists once, in
// the response to the mint, and the database holds only the hash.
type TenantKey struct {
	KeyID       uuid.UUID
	Description string
	CreatedAt   time.Time
	ExpiresAt   *time.Time
	DisabledAt  *time.Time
	// Provisional: minted by the provisioning handshake and not yet confirmed. Always false on MySQL,
	// which cannot provision.
	Provisional bool
	// OnBehalf is the key's act_on_behalf grant, or nil when it has none. Non-nil only when the flag
	// column is true; a grant written by SQL without an issuer is non-nil with an empty Issuer.
	OnBehalf *OnBehalfGrant
}

// Status is "revoked", "expired", "provisional" or "active". Computed against now, so it is a label
// for a listing, not a statement the database enforces; authentication decides by its own clock.
func (k TenantKey) Status(now time.Time) string {
	switch {
	case k.DisabledAt != nil:
		return "revoked"
	case k.ExpiresAt != nil && !k.ExpiresAt.After(now):
		return "expired"
	case k.Provisional:
		return "provisional"
	default:
		return "active"
	}
}

type keyStmts struct {
	lockTenant, liveCount, insertKey, list, listLive, keyRow, liveOthers, revoke string
}

func keyStatements(dialect string) (keyStmts, error) {
	switch dialect {
	case DialectPostgres:
		return keyStmts{
			lockTenant: `SELECT 1 FROM admin.tenants WHERE tenant_id = $1 FOR UPDATE`,
			liveCount:  `SELECT count(*) FROM admin.tenant_api_keys WHERE tenant_id = $1 AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at > now())`,
			insertKey:  `INSERT INTO admin.tenant_api_keys (key_id, tenant_id, key_hash, description, expires_at, act_on_behalf, on_behalf_issuer, on_behalf_audience, on_behalf_max_age_seconds) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
			list:       `SELECT key_id::text, description, created_at, expires_at, disabled_at, provisional, act_on_behalf, on_behalf_issuer, on_behalf_audience, on_behalf_max_age_seconds FROM admin.tenant_api_keys WHERE tenant_id = $1 ORDER BY created_at DESC, key_id LIMIT ` + listLimit,
			listLive:   `SELECT key_id::text, description, created_at, expires_at, disabled_at, provisional, act_on_behalf, on_behalf_issuer, on_behalf_audience, on_behalf_max_age_seconds FROM admin.tenant_api_keys WHERE tenant_id = $1 AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at > now()) ORDER BY created_at DESC, key_id`,
			keyRow:     `SELECT disabled_at FROM admin.tenant_api_keys WHERE tenant_id = $1 AND key_id = $2`,
			liveOthers: `SELECT count(*) FROM admin.tenant_api_keys WHERE tenant_id = $1 AND key_id <> $2 AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at > now())`,
			revoke:     `UPDATE admin.tenant_api_keys SET disabled_at = now(), updated_at = now() WHERE tenant_id = $1 AND key_id = $2 AND disabled_at IS NULL`,
		}, nil
	case DialectMSSQL:
		return keyStmts{
			lockTenant: `SELECT 1 FROM admin.tenants WITH (UPDLOCK, ROWLOCK) WHERE tenant_id = @p1`,
			liveCount:  `SELECT COUNT(*) FROM admin.tenant_api_keys WHERE tenant_id = @p1 AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at > SYSUTCDATETIME())`,
			insertKey:  `INSERT INTO admin.tenant_api_keys (key_id, tenant_id, key_hash, description, expires_at, act_on_behalf, on_behalf_issuer, on_behalf_audience, on_behalf_max_age_seconds) VALUES (@p1, @p2, @p3, @p4, @p5, @p6, @p7, @p8, @p9)`,
			list:       `SELECT TOP (` + listLimit + `) LOWER(CONVERT(NVARCHAR(36), key_id)), description, created_at, expires_at, disabled_at, provisional, act_on_behalf, on_behalf_issuer, on_behalf_audience, on_behalf_max_age_seconds FROM admin.tenant_api_keys WHERE tenant_id = @p1 ORDER BY created_at DESC, key_id`,
			listLive:   `SELECT LOWER(CONVERT(NVARCHAR(36), key_id)), description, created_at, expires_at, disabled_at, provisional, act_on_behalf, on_behalf_issuer, on_behalf_audience, on_behalf_max_age_seconds FROM admin.tenant_api_keys WHERE tenant_id = @p1 AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at > SYSUTCDATETIME()) ORDER BY created_at DESC, key_id`,
			keyRow:     `SELECT disabled_at FROM admin.tenant_api_keys WHERE tenant_id = @p1 AND key_id = @p2`,
			liveOthers: `SELECT COUNT(*) FROM admin.tenant_api_keys WHERE tenant_id = @p1 AND key_id <> @p2 AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at > SYSUTCDATETIME())`,
			revoke:     `UPDATE admin.tenant_api_keys SET disabled_at = SYSUTCDATETIME(), updated_at = SYSUTCDATETIME() WHERE tenant_id = @p1 AND key_id = @p2 AND disabled_at IS NULL`,
		}, nil
	case DialectMySQL:
		return keyStmts{
			lockTenant: `SELECT 1 FROM tenants WHERE tenant_id = ? FOR UPDATE`,
			liveCount:  `SELECT count(*) FROM tenant_api_keys WHERE tenant_id = ? AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at > NOW(6))`,
			insertKey:  `INSERT INTO tenant_api_keys (key_id, tenant_id, key_hash, description, expires_at, act_on_behalf, on_behalf_issuer, on_behalf_audience, on_behalf_max_age_seconds) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			list:       `SELECT key_id, description, created_at, expires_at, disabled_at, 0, act_on_behalf, on_behalf_issuer, on_behalf_audience, on_behalf_max_age_seconds FROM tenant_api_keys WHERE tenant_id = ? ORDER BY created_at DESC, key_id LIMIT ` + listLimit,
			listLive:   `SELECT key_id, description, created_at, expires_at, disabled_at, 0, act_on_behalf, on_behalf_issuer, on_behalf_audience, on_behalf_max_age_seconds FROM tenant_api_keys WHERE tenant_id = ? AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at > NOW(6)) ORDER BY created_at DESC, key_id`,
			keyRow:     `SELECT disabled_at FROM tenant_api_keys WHERE tenant_id = ? AND key_id = ?`,
			liveOthers: `SELECT count(*) FROM tenant_api_keys WHERE tenant_id = ? AND key_id <> ? AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at > NOW(6))`,
			revoke:     `UPDATE tenant_api_keys SET disabled_at = NOW(6), updated_at = NOW(6) WHERE tenant_id = ? AND key_id = ? AND disabled_at IS NULL`,
		}, nil
	default:
		return keyStmts{}, fmt.Errorf("auth: unknown dialect %q", dialect)
	}
}

// MintKey creates a permanent key for the tenant and returns its metadata and its secret, which exists
// nowhere else. expiresAt is optional; a key with none does not expire.
//
// grant is the key's act_on_behalf grant, or nil for a key that has none (nil writes NULLs, which every
// reader takes as "no grant"). A non-nil grant is validated BEFORE the transaction begins, so a refused
// grant locks nothing and inserts nothing; the error wraps ErrInvalidOnBehalfGrant.
//
// The tenant's row is locked first, so the live-key count and the insert are one decision: two mints
// racing at the cap cannot both succeed.
func (s *TenantStore) MintKey(ctx context.Context, tenantID uuid.UUID, description string, expiresAt *time.Time, grant *OnBehalfGrant) (TenantKey, string, error) {
	if err := CheckKeyExpiry(expiresAt); err != nil {
		return TenantKey{}, "", err
	}
	if grant != nil {
		if err := ValidateOnBehalfGrant(*grant); err != nil {
			return TenantKey{}, "", err
		}
	}
	st, err := keyStatements(s.dialect)
	if err != nil {
		return TenantKey{}, "", err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TenantKey{}, "", err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockTenantRow(ctx, tx, st, tenantID); err != nil {
		return TenantKey{}, "", err
	}
	var live int
	if err := tx.QueryRowContext(ctx, st.liveCount, tenantID.String()).Scan(&live); err != nil {
		return TenantKey{}, "", err
	}
	if live >= MaxLiveTenantKeys {
		return TenantKey{}, "", ErrKeyLimit
	}
	secret := GenerateAPIKey()
	keyID := uuid.New()
	var exp any
	if expiresAt != nil {
		exp = expiresAt.UTC()
	}
	// Four nullable values: all NULL for a key with no grant.
	var gFlag, gIssuer, gAudience, gMaxAge any
	if grant != nil {
		gFlag, gIssuer, gAudience, gMaxAge = true, grant.Issuer, grant.Audience, int64(grant.MaxAge/time.Second)
	}
	if _, err := tx.ExecContext(ctx, st.insertKey, keyID.String(), tenantID.String(), sha256Hash(secret), description, exp, gFlag, gIssuer, gAudience, gMaxAge); err != nil {
		return TenantKey{}, "", err
	}
	if err := tx.Commit(); err != nil {
		return TenantKey{}, "", err
	}
	k := TenantKey{KeyID: keyID, Description: description, CreatedAt: time.Now().UTC()}
	if grant != nil {
		g := *grant
		k.OnBehalf = &g
	}
	if expiresAt != nil {
		e := expiresAt.UTC()
		k.ExpiresAt = &e
	}
	return k, secret, nil
}

func lockTenantRow(ctx context.Context, tx *sql.Tx, st keyStmts, tenantID uuid.UUID) error {
	var one int
	if err := tx.QueryRowContext(ctx, st.lockTenant, tenantID.String()).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrTenantNotFound
		}
		return err
	}
	return nil
}

// ListKeys returns the tenant's keys, newest first, revoked and expired ones included as history. It
// never selects the hash.
func (s *TenantStore) ListKeys(ctx context.Context, tenantID uuid.UUID) ([]TenantKey, error) {
	st, err := keyStatements(s.dialect)
	if err != nil {
		return nil, err
	}
	return s.queryTenantKeys(ctx, st.list, tenantID)
}

// ListLiveKeys returns the complete set of enabled, unexpired keys for the tenant, newest first.
// The database clock determines expiry. The result includes provisional keys and has no row limit.
func (s *TenantStore) ListLiveKeys(ctx context.Context, tenantID uuid.UUID) ([]TenantKey, error) {
	st, err := keyStatements(s.dialect)
	if err != nil {
		return nil, err
	}
	return s.queryTenantKeys(ctx, st.listLive, tenantID)
}

func (s *TenantStore) queryTenantKeys(ctx context.Context, stmt string, tenantID uuid.UUID) ([]TenantKey, error) {
	rows, err := s.db.QueryContext(ctx, stmt, tenantID.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TenantKey
	for rows.Next() {
		var (
			raw, desc   string
			created     time.Time
			exp, dis    sql.NullTime
			provisional bool
			flag        sql.NullBool
			gIssuer     sql.NullString
			gAudience   sql.NullString
			gMaxAge     sql.NullInt64
		)
		if err := rows.Scan(&raw, &desc, &created, &exp, &dis, &provisional, &flag, &gIssuer, &gAudience, &gMaxAge); err != nil {
			return nil, err
		}
		id, err := uuid.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("auth: list keys: parse key id: %w", err)
		}
		k := TenantKey{KeyID: id, Description: desc, CreatedAt: created.UTC(), Provisional: provisional}
		if exp.Valid {
			t := exp.Time.UTC()
			k.ExpiresAt = &t
		}
		if dis.Valid {
			t := dis.Time.UTC()
			k.DisabledAt = &t
		}
		if flag.Valid && flag.Bool {
			k.OnBehalf = &OnBehalfGrant{Issuer: gIssuer.String, Audience: gAudience.String, MaxAge: time.Duration(gMaxAge.Int64) * time.Second}
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// RevokeResult says what a revoke did.
type RevokeResult struct {
	// AlreadyRevoked: the key had been revoked before this call, which is not an error.
	AlreadyRevoked bool
}

// RevokeKey revokes one of the tenant's keys. A key id that is not this tenant's is ErrKeyNotFound.
// Revoking the last live key is ErrLastKey unless force. Revoking a key that is already revoked, or
// that has already expired, never counts as removing a live key.
//
// The tenant's row is locked, so two revokes of the last two keys cannot each see the other as still
// live and both succeed.
func (s *TenantStore) RevokeKey(ctx context.Context, tenantID, keyID uuid.UUID, force bool) (RevokeResult, error) {
	st, err := keyStatements(s.dialect)
	if err != nil {
		return RevokeResult{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RevokeResult{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockTenantRow(ctx, tx, st, tenantID); err != nil {
		return RevokeResult{}, err
	}
	var disabled sql.NullTime
	if err := tx.QueryRowContext(ctx, st.keyRow, tenantID.String(), keyID.String()).Scan(&disabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return RevokeResult{}, ErrKeyNotFound
		}
		return RevokeResult{}, err
	}
	if disabled.Valid {
		return RevokeResult{AlreadyRevoked: true}, nil
	}
	if !force {
		var others int
		if err := tx.QueryRowContext(ctx, st.liveOthers, tenantID.String(), keyID.String()).Scan(&others); err != nil {
			return RevokeResult{}, err
		}
		if others == 0 {
			// The target may itself be expired, in which case it is not a live key and revoking it removes
			// nothing. That case is rare enough, and a lock-out costly enough, that it is refused too:
			// the caller passes force to say it means it.
			return RevokeResult{}, ErrLastKey
		}
	}
	if _, err := tx.ExecContext(ctx, st.revoke, tenantID.String(), keyID.String()); err != nil {
		return RevokeResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return RevokeResult{}, err
	}
	return RevokeResult{}, nil
}
