//go:build !linux && !darwin

package main

// isTerminal reports "not a terminal" where this program has no portable way to
// ask the terminal driver, mirroring the platform split in internal/exec's
// process_*.go. Only the linux and darwin release targets carry a real probe;
// everything else — Windows and the BSDs — lands here.
//
// The consequence is deliberate and one-directional: every prompt is refused
// rather than shown, so a destructive command on such a platform demands --yes
// instead of silently proceeding without an answerable confirmation.
func isTerminal(_ uintptr) bool { return false }
