package auth

// HashAPIKey returns the lookup hash of a raw API key: the value
// admin.tenant_api_keys stores in key_hash, and the value ResolveTenantFromAPIKey
// looks that row up by.
//
// This is the exported door to sha256Hash (middleware.go), so a caller outside
// this package reaches the ONE sha256.Sum256 that turns a key into a lookup
// hash. A second sha256.Sum256 at a new call site would raise its own
// go/weak-sensitive-data-hashing alert carrying no memory of the dismissal
// recorded on that one; sha256Hash's comment holds the reasoning, and it
// applies unchanged here because every key this hashes is a GenerateAPIKey
// value -- 256 bits from crypto/rand, never a user-chosen password.
//
// The first caller is the worker's --api-key-file liveness check
// (cmd/cleat-worker/apikeyfile.go), which asks the database whether the key in
// its file still resolves.
func HashAPIKey(rawKey string) []byte {
	return sha256Hash(rawKey)
}
