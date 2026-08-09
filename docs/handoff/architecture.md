# Architecture

## Component map

- `go.mod` defines the future `rexec` module and toolchain.
- `Makefile` is the canonical Go command owner; editor and CI entry points delegate to it.

## Standing backlog

- Add Go packages only as the implementation specification is executed.
