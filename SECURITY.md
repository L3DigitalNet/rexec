# Security policy

## Report a vulnerability privately

Use [GitHub private vulnerability reporting](https://github.com/L3DigitalNet/rexec/security/advisories/new). If the form is unavailable, open an issue asking a maintainer for a private contact. Keep the public issue limited to that request and share the details only through the private channel.

Include the affected rexec version or commit, client and worker operating systems, what you observed, and the impact you suspect. Use a disposable environment and synthetic data for any evidence. Before sharing output, configuration, or excerpts from `.rexec/` logs, remove credentials, private hostnames, personal paths, and repository data unrelated to the report. Please coordinate public disclosure with the maintainers so users have a chance to update.

## Trust assumptions

Use rexec with a worker account and project code you trust. Commands run with the SSH account's permissions. Keep untrusted workloads, including code from public pull requests, off your trusted worker.

Review the destination and synchronization exclusions before running. Files ignored by Git, including local `.env` files, can transfer to the worker. Enabling Git context also sends repository history. Adding an exclusion can leave a previously transferred copy in the mirror. Save any worker-only outputs you need before running `rexec clean` to remove the mirror. See the [synchronization reference](docs/usage.md#synchronization-and-workspace-layout) for what rexec transfers and retains.
