// Package parallel owns every decision rexec makes about remote concurrency:
// parsing the CPU count reported by the remote host, choosing the effective job
// count, and rewriting argv so that build and test tools actually saturate that
// host.
//
// Every symbol here is a pure function. Remote probing (nproc, xdist detection)
// belongs to the callers; keeping this package free of exec and SSH is what
// makes the adapter matrix in Transform exhaustively testable, as required by
// spec §27.7.
package parallel

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ErrInvalidCPUCount reports output that did not carry a usable logical CPU
// count. Callers treat this as "detection failed": remote execution may still
// proceed, but with automatic parallelism disabled (spec §11.9.1).
var ErrInvalidCPUCount = errors.New("parallel: invalid remote CPU count")

// ParseCPUCount interprets the stdout of a remote `nproc` or
// `getconf _NPROCESSORS_ONLN` probe. Surrounding whitespace, including the
// trailing newline every such probe emits, is ignored. Only an integer strictly
// greater than zero is accepted; anything else yields ErrInvalidCPUCount.
func ParseCPUCount(out string) (int, error) {
	trimmed := strings.TrimSpace(out)
	if trimmed == "" {
		return 0, fmt.Errorf("%w: empty output", ErrInvalidCPUCount)
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil {
		return 0, fmt.Errorf("%w: %q is not an integer", ErrInvalidCPUCount, trimmed)
	}
	if n <= 0 {
		return 0, fmt.Errorf("%w: %d is not greater than zero", ErrInvalidCPUCount, n)
	}
	return n, nil
}

// EffectiveJobs selects the job count exported as REXEC_JOBS and used for argv
// injection, applying spec §11.9.2 precedence: an explicit --jobs flag beats
// configuration, which beats the detected remote CPU count.
//
// A non-positive value at any level means "unset" — notably, detected == 0 is
// how a failed CPU probe reaches this function. The result is 0 when no level
// supplies a usable value, which callers must treat as "no parallelism".
func EffectiveJobs(detected, flagJobs, cfgJobs int) int {
	for _, candidate := range []int{flagJobs, cfgJobs, detected} {
		if candidate > 0 {
			return candidate
		}
	}
	return 0
}
