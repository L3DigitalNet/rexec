# Bug Index

| ID | Slug | Summary |
| --- | --- | --- |
| 001 | dnf5-rejects-double-dash-separator | dnf5 rejects `--`; fixed by dropping it, relying on name checks |
| 002 | transport-loss-reported-as-bare-137 | Killed ssh child mis-reported as bare 137, not exit 23 |
| 003 | repository-host-became-ssh-options | Repository host could inject local OpenSSH options |
| 004 | symlink-paths-crossed-trust-boundaries | Owned paths could follow links outside their roots |
| 005 | execution-logs-retained-command-secrets | Persistent logs retained argv and followed log links |
| 006 | testmain-leaked-a-build-directory-per-run | `os.Exit` skipped `TestMain`'s deferred cleanup |
| 007 | client-failure-evidence-was-overwritten | Exit-21 reasons were absent and later runs replaced diagnostics |
| 008 | git-context-treated-rsync-refs-churn-as-fatal | Concurrent ref deletion aborted an unrelated remote gate |
| 009 | mirror-exclude-rules-protected-content-from-delete | rsync excludes protected stale receiver content from `--delete` (#9/#10/#11) |
| 010 | tmp-tmpfs-scratch-oom-killed-worker | `/tmp` tmpfs scratch OOM-killed worker; scratch moved to the workspace volume (#12) |
| 011 | exec-redirection-kills-dash-uncatchably | Bare `exec N>file` kills dash before `\|\| exit N` runs; fixed with `command exec` + brace group (#17) |
| 012 | inode-reuse-falsified-repair-oracle | ext4 inode reuse made a bare before/after inode compare a false failure; fixed with a witness hardlink (#16) |
| 013 | shared-scratch-fixture-blocked-release | Shared `/tmp/rexec-s` fixtures interfered on the release runner; fixed with isolated paths (#20) |
| 014 | orphaned-worktree-workspaces-outran-reclaim | Leg-worktree teardown destroyed workspace identity; age-based `reclaim` cannot separate orphans from live claims (#21) |
| 015 | convergence-refusal-and-rsync-path-decoding | Convergence accepted retained refusal evidence and used display-escaped paths operationally |
| 016 | execution-certainty-and-session-protocol-bounds | Pre-go certainty and bounded session protocol failures were classified or reaped incorrectly |
| 017 | persistent-summaries-retained-caller-values | History, diagnostics, and lock summaries could retain caller-controlled values |
| 018 | input-and-metadata-exactness | Parent paths, holder metadata, Git roots, and option values lacked exact bounded handling |
| 019 | worker-transaction-receipt-and-probe-integrity | Worker receipts, transaction lifetime, warm bins, and probes could claim invalid readiness |
| 020 | subprocess-group-cancellation-and-output-drain | Descendants could survive cancellation and ordinary output drain could create a false failure |
| 021 | pull-canonicalization-lost-requested-basename | Canonical remote source resolution could lose the requested local artifact name |
| 022 | cleanup-custody-raced-workspace-publication | Orphan scratch cleanup observed absence before taking the workspace arbiter |
| 023 | release-completeness-was-not-validated | An existing release without every required asset could be treated as complete |
| 024 | read-only-trees-wedged-worker-removals | Owner `rm -rf` failed on 0555 dirs; scratch lost `.owner` and was refused forever |
| 025 | rust-tool-converged-outside-the-transaction | Core `rust` installed into the user ~/.cargo and ~/.rustup, so it never converged |
| 026 | abandoned-cold-install-held-the-worker-lock | sshd signals nothing on client loss, so an abandoned install held the lock to its deadline |
