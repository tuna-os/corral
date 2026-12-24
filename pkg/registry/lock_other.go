//go:build !unix

package registry

// lockDir is a no-op where flock is unavailable. Store.mu still serializes
// writers within the process.
func lockDir(string) (func(), error) { return func() {}, nil }
