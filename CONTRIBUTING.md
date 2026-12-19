# Contributing to rexec

Use the [issue chooser](https://github.com/L3DigitalNet/rexec/issues/new/choose) to report a bug or request a feature. For bugs, include the rexec version, client and worker operating systems, the expected result, and what happened. Share a small example with synthetic files and a sanitized copy of any relevant configuration or output. Follow the [security policy](SECURITY.md) for suspected vulnerabilities.

## Build and test

Use Linux for the development checks. Install the Go toolchain declared in [go.mod](go.mod) and have Make, a C compiler for the Go race detector, curl, Git, rsync, OpenSSH, and standard Linux utilities such as `flock` available on your PATH.

Run these commands at the root of your checkout. They use your development machine and require neither an installed rexec CLI nor a remote worker.

```bash
make go-tools
make go-check
```

`make go-tools` installs the pinned lint tool under `.tools/bin`. For a shorter test run, use `make go-test`. To format Go files, run `make go-format`. To build the CLI, run `make build` and then use `./bin/rexec --version` to check the result.

On Linux with OpenSSH server installed at `/usr/sbin/sshd`, run `make loopback-check` as an unprivileged user. The tests start their own loopback listeners with temporary keys. They exercise connection reuse, interrupted transfers and cleanup. The regular Go gate omits these tests.

To exercise the packaged installer, run `make worker-check VERSION=check` on a Linux x86-64 machine with Docker Engine and the Go toolchain above. It builds both release binaries, checks the package contents and runs a disposable Debian 13 container with a loopback SSH server. Allow network access for Go module downloads, the Debian image, Debian packages and GitHub releases. The test never uses your SSH account or keys.

The [Public installation workflow](.github/workflows/adoption.yml) checks the published v0.11.0 and v0.12.0 clients against a disposable Debian 13 VM. Run it from the Actions tab after changing the release pair or image pin. It also runs on pushes to main that change the workflow or its scripts. Only the harness comes from the checkout. The workflow downloads the releases, clones the public tag anonymously and starts QEMU with fresh SSH keys. The scripts assume a disposable runner and deliberately break guest settings. Keep them off personal machines.

Use the [first installation checklist](docs/installation-trial.md) to collect feedback from someone new to rexec.

## Documentation and handoff

Run `make docs-check` from a Linux checkout with Git, Make, Node.js 24 and npm. The first run downloads pinned versions of Prettier and markdownlint-cli2. It checks tracked Markdown and structured files and verifies the specification identifiers. The Go tests also check that the [CLI reference](docs/usage.md) covers the commands, flags and configuration.

Read the [maintainer handoff](docs/handoff/state.md) before resuming work. Update the linked notes when decisions, priorities or deployment evidence change. No editor extension, agent integration or automatic startup command is required.

## Open a pull request

Keep the change focused. Describe what users will observe, include regression coverage for behavior changes, and list the checks you ran. Update the CLI help and [usage reference](docs/usage.md) when a change affects commands, options, or configuration. Use the documentation checks above for documentation changes.
