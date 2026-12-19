# First installation trial

Can someone new to rexec retrieve a file using only the public instructions? Use this checklist if you have never worked on the reference installation. A failed attempt is useful. Stop if a step would put your data, credentials or systems at risk.

## Try it

1. Start with an x86-64 Linux client and a disposable Debian 13 x86-64 VM you can administer. Use a fresh account, no cached tools and no existing rexec configuration. Use only synthetic files. Keep the VM separate from production systems.
2. Start a timer when you open the [quick start](../README.md#quick-start). Follow its links to the [worker guide](worker.md) and the release. Use a dedicated non-root SSH account for jobs. Review the proposed installation before applying it.
3. Stop the timer when `cmp input.txt output.txt` first succeeds. If you get stuck, record the first failure before trying a fix. Include any step you had to work out, even if you finished successfully.
4. Save your notes. Run `rexec clean --all` in each test directory you created. Discard the test VM and temporary access keys.

## Record the result

Copy the following fields into your notes. To share a sanitized summary, open a [blank public issue](https://github.com/L3DigitalNet/rexec/issues/new) titled “First installation trial”. Review everything before posting. Omit real addresses, account names, credentials, SSH configuration and raw logs. Report security concerns through the [security policy](../SECURITY.md).

```text
Release and client OS:
Documentation revision or date followed:
SSH and rsync versions if a transfer failed:
Worker image and architecture:
Installation method and result of the final --plan:
Optional signed tag check (passed / failed / skipped):
Result (file matched / stopped at step):
Minutes to first matching file or time spent before stopping:
First failing command and error, with private details removed:
Every extra step, workaround or source of help:
Which instruction would you change first?
```
