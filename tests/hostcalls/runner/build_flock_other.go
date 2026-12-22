//go:build cgo && !unix

package runner

// lockFile is a no-op where there is no flock: the csharp leg runs on linux and macOS, and a build elsewhere is not serialised.
func lockFile(string) (func(), error) { return func() {}, nil }
