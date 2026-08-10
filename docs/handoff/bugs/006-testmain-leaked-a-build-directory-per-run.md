# Bug 006 — TestMain leaked a build directory per run

## Symptom

Every `go test ./cmd/rexec` left a temporary directory holding the ~5 MB test binary. One workstation had accumulated 101 of them, roughly 500 MB of tmpfs, with no failure or diagnostic to indicate it.

## Cause

`TestMain` registered its cleanup with `defer` and then ended with `os.Exit(m.Run())`. `os.Exit` terminates the process without running deferred functions, so the cleanup never executed. The `panic` taken when the test binary fails to build skipped it as well.

## Fix

Cleanup is an explicit call on each path out of `TestMain`: after `m.Run()` returns and before `os.Exit`, and before the panic on a failed build. Returning from `TestMain` instead of calling `os.Exit` would also work, since the wrapper exits with `m.Run()`'s value, but the explicit form does not depend on that behavior.

## Verification

A full `cmd/rexec` package run leaves the temporary-directory count unchanged.

## Lesson

`defer` and `os.Exit` are mutually exclusive; a deferred call in a function that ends the process is dead code that reads as live. Cleanup there must be explicit on every path, panics included. Neither the compiler, `go vet`, nor golangci-lint reports this, and a leak with no failing test surfaces only as disk pressure much later.
