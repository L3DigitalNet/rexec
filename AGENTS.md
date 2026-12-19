# Working on rexec

Start with the [maintainer handoff](docs/handoff/state.md). Check the current branch, working tree, and recent commits before resuming work.

Use the Go toolchain declared in `go.mod`. Run `make go-tools` to install the pinned lint tool, `make go-format` to format Go files, and `make go-check` to verify Go changes.

## Documentation and maintenance

Run `make docs-check` for documentation and structured-text changes. See the [contribution guide](CONTRIBUTING.md) for setup and verification.

When work changes project status, decisions, or follow-up tasks, update the relevant Markdown records listed in the handoff. Use credential references only.
