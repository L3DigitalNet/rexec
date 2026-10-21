# 024 — Read-only trees wedged worker removals

Observed live 2026-10-20/21 on the worker (reference site), through the host's scheduled `rexec-reclaim.timer`.

## Symptom

- `rexec reclaim` reported scratch namespace `/srv/rexec/s/89f57a4aa5` failed on every run. Its token is sha256(`sample-config-e2335754d1b5`)[:10].
- `/srv/rexec/workspaces/.reclaim-fr031-t3-927401bd6ef1.2463978` had stayed in the workspaces root since 2026-09-28, on top of a read-only Go module cache.
- The live state was repaired by hand: `chmod u+w` on the directories, `.owner` restored, the grave removed. After that, reclaim exited 0.

## Cause

Every worker-side removal deleted with a bare `rm -rf`. An owner running `rm -rf` cannot unlink anything inside a directory that lacks the owner write bit, and ordinary worker content is full of such directories: Go's module cache publishes every directory `0555`, and a bats fixture left `dr-xr-xr-x .../home/.retired`.

1. The run wrapper's TMPDIR cleanup failed on the `.retired` tree, so the invocation directory stayed inside the namespace.
2. `remove_scratch` then ran `rm -rf` on the namespace in place. rm unlinked `.owner` first and then failed on the read-only directories, so that run correctly reported `failed`.

   Every later run found a namespace without its marker, and the collision fence (`[ -f "$scratch/.owner" ] ... || return 1`) refused it permanently. One partial delete made the workspace unremovable, the outcome FR-031 and D-009 forbid.

3. The grave delete (`rm -rf -- "$grave" || :`) and the leading `.reclaim-*` sweep failed the same way, but without any signal. Their outcome oracle saw the grave and reported it, and the sweep just retried and failed again on each run.

Every other removal had the same defect: `clean --all`, `clean --cache`, install-residue reclaim (`reclaimScript`), and the client's `RemoveUnderRoot`, `RemoveManyUnderRoot` and `RemoveManyUnderContainedRoot`.

## Fix

- `internal/remote/removetree.go` adds `RemoveTreeShellFunctions`. `rexec_remove_tree` runs `rm -rf` first.
  - Only when that fails, it runs `rexec_make_tree_writable` and tries `rm -rf` again. The repair is `find -P DIR -type d` adding owner `w`, plus `rx` where search is missing.
  - The repair changes directories only, because a regular file can be hard-linked to one outside the tree. `-P` and an lstat-based `-type d` never follow symlinks.
  - Residual: there is a same-account chmod-redirect race. It can only add owner bits, never remove or delete anything.
- Every removal path listed above now calls it. The contained loop reruns its ancestor walk before its second rm.
- `cmd/rexec/scratch_namespace.go` adds `rexec_remove_scratch_namespace`, shared by `reclaim`, `clean --all` and `clean --cache`.
  - It verifies the marker, `mv -T`s the namespace to `.reclaim-scratch-<token>.<pid>`, then deletes that grave.
  - The namespace and its marker disappear together, so no failure can leave an unmarked namespace behind.
- `reclaim` now also sweeps `.reclaim-scratch-*` in a non-symlinked scratch root.
- Regression tests: `cmd/rexec/readonly_tree_test.go` and `internal/remote/removetree_test.go`.
  - `TestReclaimScratchPartialDeleteStaysRetryable` replays the observed failure order, deleting `.owner` and then failing. It fails before the fix and passes after.
  - Every case also checks that a symlinked external `0555` directory keeps its mode.

Shipped in `rev-339`, after the Go toolchain bump `rev-167` that cleared GO-2026-6604 from the gate. Both are on the client side: every worker script is sent per invocation, so the worker needed no redeploy.

Residuals:

- A grave is swept only by a `reclaim` run that has at least one candidate. The client never invokes the removal script with an empty list.
- A sweep that still cannot delete a grave stays silent. Per-name outcomes are the only report the protocol carries.

## Lesson

- Deleting worker content as its owner must survive read-only directories, because toolchains create them on purpose.
- A removal must never destroy its own identity evidence before the removal is complete: rename the verified object out of its namespace first, then delete it.
