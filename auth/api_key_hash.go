package auth

// HashAPIKey returns the lookup hash of a raw API key: the value
// admin.tenant_api_keys stores in key_hash, and the value ResolveTenantFromAPIKey
// looks that row up by.
//
// It is the exported door to sha256Hash (middleware.go): the site whose single
// sha256.Sum256 carries the reviewed dismissal of CodeQL's
// go/weak-sensitive-data-hashing alert #13, with the reasoning recorded in that
// function's comment. A new sha256.Sum256 over a key at a caller would raise a
// new alert with no memory of that review, so a call site that wants the
// reviewed sink comes through here.
//
// This is NOT the only place in this package that turns a key into a lookup
// hash. createAPIKey (tenant_store.go) and operator key creation
// (operator_store.go) each sum a raw key themselves and do not come through
// this door; what alert status those sites carry is not recorded here. What
// this offers is the reviewed sink, not a monopoly on API-key hashing -- a
// reader looking for every hashing site must still find those two.
//
// Callers pass a key minted by GenerateAPIKey (tenant_store.go): 256 bits from
// crypto/rand, hex-encoded, never a user-chosen password. That is the caller's
// obligation, not something an exported function can enforce. A lower-entropy
// credential must not be hashed through this path; it needs a slow KDF
// (bcrypt/scrypt/argon2) and a versioned-hash migration instead.
//
// The first caller is the worker's --api-key-file liveness check
// (cmd/cleat-worker/apikeyfile.go), which asks the database whether the key in
// its file still resolves.
func HashAPIKey(rawKey string) []byte {
	return sha256Hash(rawKey)
}
