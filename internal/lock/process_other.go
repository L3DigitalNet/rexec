//go:build !unix

package lock

// pidAlive has no portable implementation off unix, so it answers true and
// leaves attribution exactly as strong as the try-lock alone makes it. Failing
// closed instead would report every holder as unidentified on those platforms.
func pidAlive(_ int) bool { return true }
