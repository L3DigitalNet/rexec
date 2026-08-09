# Bug 004 — Symlink paths crossed trust boundaries

## Symptom

Config scaffolding, run logs, `.rexecignore`, artifact pulls, and remote cleanup could follow links beyond their intended repository or remote root.

## Cause

Lexical containment and ordinary path opens do not constrain filesystem resolution. Several paths were checked before use, leaving final links, intermediate links, or replacement races outside the check.

## Fix

Local owned files use anchored no-follow operations and reject symbolic links. Remote destructive and pull sources are canonically resolved and rechecked below their canonical roots before use.

## Verification

Regression tests cover regular and dangling links, intermediate remote escapes, local artifact-parent escapes, and preservation of outside sentinel files.

## Lesson

Lexical cleaning proves path shape, not filesystem containment. Canonicalize remote operands and use anchored no-follow local operations at the point of access.
