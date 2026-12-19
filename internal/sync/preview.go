package sync

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/L3DigitalNet/rexec/internal/exec"
)

// Preview uses the push filters against an empty local directory. Running the
// push itself, even with --dry-run, would contact SSH and run receiver cleanup.
func (s *Syncer) Preview(ctx context.Context) (string, error) {
	if _, err := s.preserveCleanupGroups(); err != nil {
		return "", err
	}
	tmp, err := filepath.Abs(os.TempDir())
	if err != nil {
		return "", err
	}
	tmp, err = filepath.EvalSymlinks(tmp)
	if err != nil {
		return "", err
	}
	if rel, err := filepath.Rel(s.LocalRoot, tmp); err != nil || filepath.IsLocal(rel) {
		return "", fmt.Errorf("preview requires an absolute checkout path and TMPDIR outside the checkout")
	}
	dest, err := os.MkdirTemp(tmp, "rexec-preview-*")
	if err != nil {
		return "", err
	}

	argv := []string{s.rsyncPath(), modeFlags, secludedArgs, "--dry-run", "--out-format=%n"}
	for _, rule := range s.filterRules() {
		argv = append(argv, rule.Arg())
	}
	argv = append(argv, "--", s.source(), withTrailingSlash(dest))
	out, code, err := s.run(ctx, exec.Cmd{Argv: argv, Stderr: s.Stderr})
	cleanupErr := os.Remove(dest)
	if err != nil {
		return "", fmt.Errorf("preview: run local rsync: %w", err)
	}
	if code != 0 {
		return "", &RsyncError{Argv: argv, Code: code}
	}
	if cleanupErr != nil {
		return "", fmt.Errorf("remove preview directory: %w", cleanupErr)
	}
	return out, nil
}
