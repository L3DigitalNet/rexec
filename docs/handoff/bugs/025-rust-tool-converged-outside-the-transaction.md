# 025 — Core rust tool converged outside the transaction

GitHub #26, fixed in `rev-319`.

## Symptom

- The core `rust` tool could never converge on the worker.

## Cause

- mise's rust backend installs into the worker user's `~/.cargo` and `~/.rustup`, outside the transaction data directory.
- The transaction therefore had no contribution to publish and could not activate or verify the toolchain from the identity.

## Fix

- The converge transaction exports `CARGO_HOME` and `RUSTUP_HOME` under `$data` for the `rust` key.
- It publishes the single `rustup/toolchains/<ver>-*` directory as the `.rexec-contribution`.
  - Real binaries land on PATH, not rustup proxies.
  - A repository `rust-toolchain.toml` and `+toolchain` overrides do not apply.
  - The cargo registry stays in the user's default `CARGO_HOME`.
- The golden `testdata/worker-contract/client-protocol-v2-converge.sh` was regenerated.
- Live acceptance used a candidate build against worker-baseline-v2 and mise 2026.8.3.
  - rust 1.96.0 cold-converged into store-v2; the activated rustc and cargo ran from the identity and compiled and ran a program.
  - A warm rerun reused it and `doctor` was ready.

## Lesson

- Any tool whose backend writes to a per-user home must be redirected under the transaction data directory, or convergence cannot own its bytes.
