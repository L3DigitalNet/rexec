# Contributing to rexec

Use [GitHub Issues](https://github.com/L3DigitalNet/rexec/issues) for bugs and feature requests. Include the rexec version, client and worker operating systems, the expected result, and what happened. Share a small example with synthetic files and a sanitized copy of any relevant configuration or output. Follow the [security policy](SECURITY.md) for suspected vulnerabilities.

## Build and test

Use Linux for the development checks. Install the Go toolchain declared in [go.mod](go.mod) and have Make, a C compiler for the Go race detector, curl, Git, rsync, OpenSSH, and standard Linux utilities such as `flock` available on your PATH.

Run these commands at the root of your checkout. They use your development machine and require neither an installed rexec CLI nor a remote worker.

```bash
make go-tools
make go-check
```

`make go-tools` installs the pinned lint tool under `.tools/bin`. For a shorter test run, use `make go-test`. To format Go files, run `make go-format`. To build the CLI, run `make build` and then use `./bin/rexec --version` to check the result.

The editor and agent integrations are optional. The Go build and test commands work without the `example-cli` CLI or agent session hooks.

## Open a pull request

Keep the change focused. Describe what users will observe, include regression coverage for behavior changes, and list the checks you ran. Update the CLI help and [usage reference](docs/usage.md) when a change affects commands, options, or configuration. Use the [repository's Markdown checks](AGENTS.md#markdown-and-structured-text-tooling) for documentation changes.
