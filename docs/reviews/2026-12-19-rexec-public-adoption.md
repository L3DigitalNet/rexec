# Can someone else deploy rexec?

Assessment of `L3DigitalNet/rexec` at `rev-344` on 2026-12-19, using the released Linux client `v0.10.1`.

**The execution model travels well. The worker installation procedure is missing.** Someone with a spare Debian machine, SSH access and the released CLI still has to reverse-engineer the worker before the first command can run. The highest-value change is to ship one tested way to turn that machine into a worker alongside every compatible client release.

There is also an immediate distribution issue. GitHub's authenticated repository API reported **private**, and anonymous requests to the repository API and the releases page both returned HTTP 404. An authenticated release lookup found both binaries and `SHA256SUMS`. If a separate public mirror exists, its contents and accessibility need independent verification.

## Recommended order

| Priority | Change | Who benefits and how to tell it worked |
| --- | --- | --- |
| P0 before publication | Resolve access, license, disclosure and CI placement together | A signed-out user can clone, obtain a release and find reuse terms. A fork can run checks without access to private machines. |
| P0 before recommending installation | Ship a versioned worker installer, static manifest and operator guide | A new operator can prepare a clean Debian 13 x86-64 VM twice, with no changes on the second pass and no private files. |
| P0 with the installer | Replace the quick start and test it end to end | A user can review what will leave the laptop, run a command and retrieve a matching file in a disposable project. |
| P1 next | Improve diagnostics, package defaults and operating guidance | A user can identify which prerequisite failed, see proposed changes before granting privilege and recover or upgrade independently. |
| P2 on evidence of demand | Expand the runtime matrix | Each newly advertised combination has a repeatable installation and runtime test. |

The first audience should be **one developer running trusted projects on a dedicated Linux machine or VM**. This covers a spare workstation, a LAN server and a rented VM using the same procedure. Keep the existing LXC deployment as a reference implementation. A shared public build service would require a different isolation model.

## What actually binds rexec to this installation?

| Concern | Present behavior | Consequence for adopters |
| --- | --- | --- |
| Provider and network | The [worker check](../../internal/worker/compat.go) compares schemas, mise, platform, paths and backends. [Tailscale](../../cmd/rexec/doctor_reach.go) supplies extra diagnostics on some connection failures. | No runtime check for a hosting company, Proxmox, LXC, Tailscale or a 40-core machine. An ordinary SSH path can work. |
| Destination | One root configuration and an [OpenSSH alias](../../internal/config/root.go) defaulting to `rexec`. | Each developer can map the same alias to a different machine, key, user and port. Show this before adding another configuration layer. |
| Transport | Git working tree, local Git, OpenSSH and rsync. Runs and sync use a private control socket and need at least three concurrent SSH sessions. | An interactive login or a successful direct SSH check alone cannot establish readiness. See [transport](../usage.md#transport). |
| Client | [Release evidence](../evidence/rexec-v0.10.1/release-acceptance.md) and [client specification, §18](../specs/rexec-tool.md) distinguish Linux amd64 runtime verification from Darwin arm64 build-only distribution. | Label support beside each download. A macOS binary exists without a verified macOS runtime. No native Windows or Linux arm64 client asset in this release. |
| Worker | [Platform allowlist](../../internal/worker/worker.go) accepts Linux x86-64 and AArch64. The [reference worker](../specs/rexec-worker-lxc.md) runs Debian 13. Package mutation uses [Debian apt](../../internal/provision/debian.go). | Architecture acceptance and distribution detection alone give no installation proof. Start with Debian 13 x86-64. Qualify ARM and other distributions independently. |
| Resources | [CPU discovery](../../internal/worker/protocol.go) reads online, affinity and quota values. [Setup](../../cmd/rexec/manage.go) requires 5 GiB free on the tool volume before apply. | Small workers can cap `[execution].jobs`. Document storage separately from CPU, including the advisory 20 GiB warning and growth from retained tools. |

Keep remote-only execution, explicit artifact retrieval, a local authoritative checkout, typed package operations and exact compatibility checks. The agentless design already avoids a resident service and a provider API.

## 1. Prepare the repository for outside users

**Make publication a deliberate cutover.** Check which repository is intended for distribution. The reviewed tree has no project license file and GitHub reported no license. Have the owner choose reuse terms and publish a root license with a README link. For broad reuse, consider a standard permissive license if consistent with ownership and dependency obligations. [GitHub explains the distinction between visibility and licensing](https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/customizing-your-repository/licensing-a-repository).

At review time all five workflows used a private runner pool. The staged repository now contains standalone GitHub-hosted workflows. Verify them on hosted runners after the visibility change.

Review tracked content, Git history, issues, release assets and prior Actions logs for publication suitability. [Changing visibility exposes Actions history and logs](https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/managing-repository-settings/setting-repository-visibility). Deployment records, workstation paths and operational evidence need an owner decision about what belongs in public history. This review found site-specific material and did not establish a credential leak. If retaining that history privately is essential, consider a reviewed public source export with a single clearly designated upstream.

Keep the README focused on users. Of 85 tracked Markdown files under `docs/` at the reviewed commit, 71 were in handoff or evidence directories. Preserve useful engineering records and give operators a short route from installation to troubleshooting. Add a contribution guide with Go prerequisites and test commands, a private vulnerability reporting route and a support template asking for versions and redacted diagnostics. Explain which standards tools and [agent hooks](../../.codex/config.toml) are optional for contributors.

## 2. Give operators the missing worker installation

The [README](../../README.md) proceeds from configuration to `doctor` and `setup`. In [cmdSetupTarget](../../cmd/rexec/manage.go), both setup modes call `openWorker` before surveying packages. The [worker specification, FR-011 and FR-014](../specs/rexec-worker-lxc.md) assigns baseline preparation to the operator. The [paired release record](../evidence/rexec-v0.7.0/release-acceptance.md) locates the actual baseline and check scripts in another repository. Installing SSH and rsync alone leaves a gap that no rexec subcommand closes.

**Publish one operator-run Debian recipe** in this repository, with a reviewable script, a manual equivalent and release checksums. Keep VM creation, networking, key distribution, backups and site-specific configuration in the operator's infrastructure tooling. Have the existing deployment consume the same portable recipe, so changes are exercised in both environments.

The installer should perform these steps.

1. Check architecture, distribution, storage and the chosen non-root SSH account. Show planned changes before applying them. Keep the manifest and installer under administrator control. Grant the execution account access to its state directories without requiring routine root login or unrestricted sudo.
2. Install the worker prerequisites and verify them over a noninteractive login. Cover Git, rsync, a POSIX shell, GNU utilities, `flock`, `setsid`, process and CPU discovery, and certificate trust. Verify the [pinned mise release](../../internal/config/tools.go), currently `2026.8.3`, by architecture and checksum and make it visible on that login's PATH. Even projects with no tools require mise.
3. Create writable workspace, cache, tool, receipt, temporary and lock directories. Use separate `store-v2` paths for tools, receipts and temporary installs. The [layout validator](../../internal/worker/layout.go) limits scratch to 12 bytes and forbids overlap. Use a real disk-backed directory such as `/srv/rexec/s`. Check permissions as the SSH account, including traversal of parent directories.
4. Publish the static manifest at `/opt/rexec/worker/manifest` after the prerequisites pass. Generate it from the same version constants used by the client. Verify the required backends, lock behavior and complete compatibility result. A second apply should leave a working installation unchanged and preserve existing state.

**Do not copy the [compatibility fixture](../../testdata/worker-contract/worker-compatibility-v2.txt) into the manifest.** It contains the result of the probe. The [probe](../../internal/worker/protocol.go) appends the mise version, platform, CPU measurements and free bytes at runtime. Duplicating them fails parsing. The [test manifest writer](../../internal/worker/fixture_test.go) demonstrates the static subset. Ship a validated template so nobody needs to infer this distinction.

A release should state the client version, compatible worker schemas, mise pin, supported platforms and whether the worker needs changing. Include the matching recipe with older releases. For incompatible changes, document how to drain jobs, preserve the prior manifest and store, switch the pair, verify it and restore the prior pair if needed. The [v0.7.0 rehearsal](../evidence/rexec-v0.7.0/release-acceptance.md) provides a starting point. The v0.10.1 update was client-only.

## 3. Rewrite the first ten minutes

The current [quick start](../../README.md#quick-start) uses a GitHub SSH clone, leaves the user in rexec's own checkout and then asks for `config init`. That checkout already has a [configuration](../../.rexec.toml). The final command assumes `uv`, pytest and a suitable project. Each step can fail for reasons unrelated to the worker.

Lead with a versioned Linux binary, a checksum verification command for the selected asset, creation of the installation directory, a PATH check and `rexec --version`. Offer an HTTPS clone of the matching tag and `make build` in a separate directory as the source alternative. Link to the worker guide before configuring a project.

Show one OpenSSH example with a logical alias such as `build-box`. Keep endpoint details in each user's SSH configuration. Have the operator verify the host key through a trusted channel, confirm the resolved destination with `ssh -G build-box`, then check `ssh -o BatchMode=yes build-box true`. Explain that first contact, private repository credentials for builds and outbound access to package registries are separate concerns.

### Proposed quick-start example for a prepared worker

Use a new, empty Git working tree with this `.rexec.toml`. The example uses current syntax and requests no project packages. The operator must already have installed the worker prerequisites.

```toml
schema = 1

[remote]
host = "build-box"

[provision.debian]
packages = []

[sync]
exclude = [".env", ".env.*"]
```

```bash
printf 'hello from the checkout\n' > input.txt
rexec config show
rexec setup --check
rexec doctor
rexec --pull result.txt --shell 'cat input.txt > result.txt'
cmp input.txt result.txt
```

Expect `converged`, `ready` and a silent, successful comparison. Stop on an unexpected result. A check status of 3 means drift. Review the plan, run `rexec setup` only for intended changes, and check again. A missing manifest requires the worker guide. Add a second tutorial with one pinned tool, a project bootstrap step and a warm repeat run.

### Put the trust decision before the first sync

- Review the repository-selected destination, environment, tools and package requests. Use a dedicated account for mutually trusted code. Shared writable state and arbitrary commands rule out isolation between untrusted projects. Keep public pull-request code away from this worker.
- The [mirror](../usage.md#synchronization-and-workspace-layout) can send modified, untracked and Git-ignored files. The starter's [exclusion examples](../../cmd/rexec/config_init.go) are comments. Make common sensitive-file exclusions visible and active in new examples. Explain that the sample also excludes files such as `.env.example`, and that other sensitive paths need review.
- Offer a local transfer preview using the actual filter rules. Show the destination, included paths and Git-context setting before any transfer. Keep Git context opt-in because it also transfers object history. Explain that adding an exclusion can leave a previous copy in the mirror. Save any needed worker-only outputs before running `rexec clean`. The next sync rebuilds the mirror.
- Explain that the checkout stays authoritative. A later sync can delete worker-only files. Use [artifact pull](../usage.md#artifact-pull) for outputs and deliberate preservation rules for caches. A pulled path can update local files even after a nonzero command exit.

## 4. Reduce avoidable surprises after installation

| Finding | Recommended change |
| --- | --- |
| Omitting packages selects [38 Debian packages](../../internal/config/root.go), including database headers, BLAS and Fortran. The repository's own configuration repeats that list and still says the host has no default. | Correct the example and start newly generated minimal configurations with explicit `packages = []`. Offer the broad development set as an opt-in example. Preserve schema 1 omission semantics for existing repositories. Show when apt and sudo are needed. |
| The [probe](../../internal/worker/protocol.go) identifies a missing command, unreadable manifest or bad scratch directory. [Transport](../../internal/worker/transport.go) collapses status 9 to one generic message. | Return a bounded, recognized reason and a specific remedy for each. Give missing paths and expected versions where safe. Keep generic SSH guidance first and show Tailscale advice only when relevant. |
| [Doctor](../../cmd/rexec/manage.go) checks local command presence and direct SSH. [Run](../../cmd/rexec/run.go) also requires multiplexing, a safe socket directory and compatible [rsync options](../../internal/sync/args.go). Doctor can repair an existing rejected tool. | Provide a read-only worker check usable before project setup. Exercise the actual connection and session requirements, rsync features on both sides, worker PATH, permissions, free space and locking. Label checks that can change state. |
| In [doctorPackages and surveySetup](../../cmd/rexec/manage.go), a detected non-Debian worker with an explicit nonempty base list can fail doctor while setup skips the list and can report convergence. Additions already trigger rejection. | Align all three paths for explicit requirements. Test omitted, empty, explicit and additive lists separately. Keep the implicit baseline skip distinct from an unsatisfied declaration. This finding is from source inspection. |
| [Workspace identity](../../internal/workspace/workspace.go) uses source hostname and canonical checkout path. [Writer serialization](../../cmd/rexec/app.go) uses a client-local lock. Cloned machines can share both inputs and have independent locks. | Document the unique-hostname assumption and use separate workers across trust boundaries. Test identical client identities before advertising shared team use. Evaluate a worker-side writer lock if that use case is needed. |

Give operators a one-page recovery guide. Map [exit codes and logged reasons](../usage.md#exit-codes) to the next action, especially unknown completion after transport loss and failed retrieval after a successful command. Explain when to use `clean`, `clean --cache`, `clean --all` and `reclaim --dry-run`. Workspace removal leaves shared tools and downloads behind. Cover disk monitoring, retiring the account, removing access and rebuilding from the pinned recipe.

## 5. Prove the public workflow

Use a clean, disposable environment with no maintainer SSH configuration, prewarmed tools, private network or operations checkout. The existing [loopback OpenSSH harness](../../internal/sshtest/loopback.go) and [33-case transport matrix](../evidence/issue-27-channel-loss/loopback-proof-summary.md) cover important transport behavior. The standard [Go gate](../../Makefile) omits the loopback build tag. Run it explicitly in Linux CI and add a separate fresh-worker test with real mise and the released installation inputs.

| Test | Release criterion |
| --- | --- |
| Install from outside the organization | Anonymous clone and checksum-verified download work. Bootstrap a stock Debian 13 x86-64 VM with a nondefault alias and non-root account. Repeat with no drift. |
| Follow the README exactly | No undeclared project dependency, no package privilege for the minimal example, correct remote exit status and byte-identical pulled output. Confirm excluded synthetic files never arrive. |
| Exercise the full lifecycle | Add one exact tool, observe cold install then warm reuse, check a deliberate nonzero command, inspect history, clean the workspace and run again. |
| Exercise expected failures | Remove the manifest in the disposable fixture, vary the mise pin, deny scratch access, limit sessions and simulate low storage. Each failure names the right action and prevents an unsafe run. |
| Upgrade and recover | Rehearse a compatible client upgrade and a mismatched pair. Show rejection before execution and successful restoration of the prior pair. |

Ask one person outside the deployment team to follow only the published instructions. Record time to first retrieved artifact, every undocumented intervention and the first failing command. Use those observations to prioritize the next release. Defer new package managers, container images and fleet scheduling until this path works independently.

## Evidence and limits

I compared the tracked source, user documentation, specifications, workflows and release records with GitHub metadata. The installed Linux binary matched the [published digest](../evidence/rexec-v0.10.1/release-acceptance.md). The following checks used disposable Git directories.

| Check | Observed result |
| --- | --- |
| Run `config init` with a copy of rexec's tracked configuration | Exit 21 because the file exists. A fresh directory accepted initialization. |
| Inspect `schema = 1` alone, then the proposed configuration | The default alias was `rexec` with 38 packages. The example resolved to `build-box` with no packages and both exclusions. |
| Simulate an SSH probe returning the missing-manifest diagnostic and status 9 | Both setup modes returned rexec status 20 with the same generic compatibility message. This was a stubbed failure. |
| Use the existing prepared worker with the default alias, empty package list and no declared tools | Setup check and doctor exited 0. The command found a synthetic Git-ignored `.env` and returned a file identical to the local input. |
| Add the exclusions after that transfer | The marker remained. After `rexec clean` and another sync it was absent. The disposable workspace was removed with `clean --all`. |

The live check demonstrates the existing worker path. A clean independent deployment, alternate operating systems, fork CI and a full historical disclosure audit remain unverified. The recommendations are proposals. No runtime, deployment, license, runner or visibility change was made.
