package sync

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/L3DigitalNet/rexec/internal/exec"
)

type preserveCleanup struct {
	root  string
	paths []string
}

// cleanupPreservedPaths handles the one deletion shape filter ordering cannot:
// rsync deletes a locally absent directory wholesale before an exact child
// protect rule is consulted. An empty skeleton makes that first absent ancestor
// visible for one bounded pass, so rsync deletes its non-preserved receiver
// children while retaining only the declared paths and directories holding them.
func (s *Syncer) cleanupPreservedPaths(ctx context.Context) (invocations int, retErr error) {
	groups, err := s.preserveCleanupGroups()
	if err != nil || len(groups) == 0 {
		return 0, err
	}
	tmp, err := os.MkdirTemp("", "rexec-preserve-")
	if err != nil {
		return 0, fmt.Errorf("sync: create preserve skeleton: %w", err)
	}
	defer func() {
		if cleanupErr := os.RemoveAll(tmp); cleanupErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("sync: remove preserve skeleton: %w", cleanupErr))
		}
	}()

	for _, group := range groups {
		source := filepath.Join(tmp, filepath.FromSlash(group.root))
		for _, rel := range group.paths {
			if err := os.MkdirAll(filepath.Join(source, filepath.FromSlash(path.Dir(rel))), 0o700); err != nil {
				return invocations, fmt.Errorf("sync: create preserve skeleton for %q: %w", group.root, err)
			}
		}
		rules := make([]FilterRule, 0, len(group.paths)*2)
		for _, rel := range group.paths {
			pattern := "/" + rel
			rules = append(rules,
				FilterRule{Kind: KindHide, Pattern: pattern},
				FilterRule{Kind: KindProtect, Pattern: pattern},
			)
		}
		destPath := path.Join(s.RemoteWorktree, group.root)
		if s.Host != "" && s.VerifyRemotePath == nil {
			return invocations, errors.New("sync: preserve cleanup containment verifier is unavailable")
		}
		if err := s.verifyPassDest(ctx, s.RemoteWorktree, destPath); err != nil {
			return invocations, fmt.Errorf("sync: refuse preserve cleanup destination %q: %w", group.root, err)
		}
		dest := remoteSpec(s.Host, withTrailingSlash(destPath))
		argv := BuildArgs(s.rsyncPath(), withTrailingSlash(source), dest, s.RemoteShell, rules, false)
		_, code, runErr := s.runProgress(ctx, exec.Cmd{Argv: argv, Stderr: s.Stderr}, "mirror-recovery")
		invocations++
		if runErr != nil {
			return invocations, fmt.Errorf("sync: rsync preserve cleanup: %w", runErr)
		}
		if code != 0 {
			return invocations, &RsyncError{Argv: argv, Code: code}
		}
	}
	return invocations, nil
}

func (s *Syncer) preserveCleanupGroups() ([]preserveCleanup, error) {
	var groups []preserveCleanup
	byRoot := make(map[string]int)
	for _, rel := range s.Preserve {
		parts := strings.Split(rel, "/")
		current := s.LocalRoot
		for i := 0; i < len(parts)-1; i++ {
			current = filepath.Join(current, parts[i])
			info, err := os.Lstat(current)
			switch {
			case errors.Is(err, os.ErrNotExist):
				root := strings.Join(parts[:i+1], "/")
				remainder := strings.Join(parts[i+1:], "/")
				if at, ok := byRoot[root]; ok {
					groups[at].paths = append(groups[at].paths, remainder)
				} else {
					byRoot[root] = len(groups)
					groups = append(groups, preserveCleanup{root: root, paths: []string{remainder}})
				}
				i = len(parts)
			case err != nil:
				return nil, fmt.Errorf("sync: inspect preserve ancestor %q: %w", strings.Join(parts[:i+1], "/"), err)
			case !info.IsDir():
				return nil, fmt.Errorf("sync: preserve path %q has non-directory ancestor %q", rel, strings.Join(parts[:i+1], "/"))
			}
		}
	}
	return groups, nil
}
