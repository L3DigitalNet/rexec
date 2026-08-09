# remote-execution

Perform heavy dev loads on a LAN workstation/server.

## Development

Go tooling is available for the planned `rexec` implementation. CI runs the Go gate whenever Go-owned files change.

```bash
# Go gate. Install pinned repository-local tools once per checkout.
make go-tools
make go-check
```
