package worker

import (
	"context"
	"io"
	"strings"
)

// Warm Git validation repeats the install-time metadata check against the
// immutable final address. Receipts alone cannot detect later tree corruption.
const gitWarmScript = `set -u
tools="$1"; dg="$2"; pydg="$3"; package="$4"; package_version="$5"
executable="$6"; source_url="$7"; commit="$8"; script="$9"
shift 9
expected_hash="$1"
uvdg="$2"
root="$tools/$dg/.rexec-contribution"
python="$tools/$pydg/.rexec-contribution/bin/python3"
uvroot="$tools/$uvdg/.rexec-contribution"
[ -x "$python" ] && [ -d "$root" ] && { [ -x "$uvroot/bin/uv" ] || [ -x "$uvroot/uv" ]; } || exit 1
observed=$(REXEC_GIT_WHERE="$root" REXEC_GIT_PACKAGE="$package" REXEC_GIT_PACKAGE_VERSION="$package_version" \
  REXEC_GIT_EXECUTABLE="$executable" REXEC_GIT_SOURCE="$source_url" REXEC_GIT_COMMIT="$commit" \
  REXEC_GIT_PYTHON="$python" "$python" -c "$script" 2>/dev/null) || exit 1
[ "$observed" = "$expected_hash" ]`

const gitWarmPython = `import ast
import configparser
import hashlib
import json
import os
import re
import shlex
import sys
from email.parser import Parser
from pathlib import Path

root = Path(os.environ["REXEC_GIT_WHERE"])
package = re.sub(r"[-_.]+", "-", os.environ["REXEC_GIT_PACKAGE"]).lower()
matches = []
for direct_path in root.rglob("direct_url.json"):
    metadata = Parser().parsestr((direct_path.parent / "METADATA").read_text())
    name = re.sub(r"[-_.]+", "-", metadata.get("Name", "")).lower()
    if name == package:
        matches.append((direct_path, metadata))
assert len(matches) == 1
direct_path, metadata = matches[0]
info = json.loads(direct_path.read_text())
assert metadata.get("Version") == os.environ["REXEC_GIT_PACKAGE_VERSION"]
assert info.get("url") == os.environ["REXEC_GIT_SOURCE"]
assert info.get("vcs_info", {}).get("commit_id") == os.environ["REXEC_GIT_COMMIT"]
entries = configparser.ConfigParser()
entries.read(direct_path.parent / "entry_points.txt")
assert os.environ["REXEC_GIT_EXECUTABLE"] in entries["console_scripts"]
entrypoint = entries["console_scripts"][os.environ["REXEC_GIT_EXECUTABLE"]]
module, separator, function = entrypoint.partition(":")
assert separator and all(part.isidentifier() for part in module.split("."))
assert function.isidentifier()
venv = direct_path.parents[4]
assert os.path.samefile(venv / "bin/python", os.environ["REXEC_GIT_PYTHON"])
command = root / "bin" / os.environ["REXEC_GIT_EXECUTABLE"]
resolved_root = root.resolve(strict=True)
resolved_venv = venv.resolve(strict=True)
resolved_command = command.resolve(strict=True)
assert resolved_venv.is_relative_to(resolved_root)
assert resolved_command == (venv / "bin" / os.environ["REXEC_GIT_EXECUTABLE"]).resolve(strict=True)
assert resolved_command.is_relative_to(resolved_root)
assert command.is_file() and os.access(command, os.X_OK)
launcher = resolved_command.read_text()
python_names = ("python", "python3", f"python{sys.version_info.major}.{sys.version_info.minor}")
allowed_interpreters = {str(resolved_venv / "bin" / name) for name in python_names}
lines = launcher.splitlines()
assert lines
if lines[0] == "#!/bin/sh":
    # uv's long-path launcher is a three-line shell trampoline. A path in a
    # comment or an unrelated shell command cannot satisfy this position.
    assert len(lines) >= 4 and lines[2] == "' '''"
    prefix, suffix = "'''exec' ", ' "$0" "$@"'
    assert lines[1].startswith(prefix) and lines[1].endswith(suffix)
    interpreter = shlex.split(lines[1][len(prefix):-len(suffix)])
    assert len(interpreter) == 1 and interpreter[0] in allowed_interpreters
    body = "\n".join(lines[3:])
else:
    assert lines[0].startswith("#!") and lines[0][2:] in allowed_interpreters
    body = "\n".join(lines[1:])
expected = (
    "import sys\n"
    f"from {module} import {function}\n"
    'if __name__ == "__main__":\n'
    '    if sys.argv[0].endswith("-script.pyw"):\n'
    '        sys.argv[0] = sys.argv[0][:-11]\n'
    '    elif sys.argv[0].endswith(".exe"):\n'
    '        sys.argv[0] = sys.argv[0][:-4]\n'
    f"    sys.exit({function}())\n"
)
assert ast.dump(ast.parse(body)) == ast.dump(ast.parse(expected))
print(hashlib.sha256(resolved_command.read_bytes()).hexdigest())
`

func (c *Converger) validateGitWarm(ctx context.Context, id Identity, receipt Receipt) bool {
	code, err := c.Transport.Run(ctx, Op{
		Name: "git-warm-validate",
		Argv: []string{"sh", "-c", gitWarmScript, "rexec-git-warm",
			c.Layout.Tools, id.Digest(), id.PythonDigest, id.Package,
			id.PackageVersion, id.Executable, strings.TrimPrefix(id.Name, "git+"),
			id.Version, gitWarmPython, receipt.LauncherSHA256, id.UVDigest},
		Stdout: io.Discard,
		Stderr: io.Discard,
	})
	return err == nil && code == statusOK
}
