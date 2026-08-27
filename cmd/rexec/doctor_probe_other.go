//go:build !unix

package main

import osexec "os/exec"

// isolateProbeProcessGroup is a no-op on platforms without POSIX process
// groups: cancellation there reaches only the direct child, so a probe's
// surviving descendant is bounded by WaitDelay alone (which still closes the
// output plumbing and releases Output()).
func isolateProbeProcessGroup(_ *osexec.Cmd) {}
