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
root="$tools/$dg/.rexec-contribution"
python="$tools/$pydg/.rexec-contribution/bin/python3"
[ -x "$python" ] && [ -d "$root" ] || exit 1
observed=$(REXEC_GIT_WHERE="$root" REXEC_GIT_PACKAGE="$package" REXEC_GIT_PACKAGE_VERSION="$package_version" \
  REXEC_GIT_EXECUTABLE="$executable" REXEC_GIT_SOURCE="$source_url" REXEC_GIT_COMMIT="$commit" \
  REXEC_GIT_PYTHON="$python" "$python" -c "$script" 2>/dev/null) || exit 1
[ "$observed" = "$expected_hash" ]`

const gitWarmPython = `import configparser
import hashlib
import json
import os
import re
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
assert launcher.startswith("#!")
python_names = ("python", "python3", f"python{sys.version_info.major}.{sys.version_info.minor}")
assert any(str(resolved_venv / "bin" / name) in launcher[:4096] for name in python_names)
print(hashlib.sha256(resolved_command.read_bytes()).hexdigest())
`

func (c *Converger) validateGitWarm(ctx context.Context, id Identity, receipt Receipt) bool {
	code, err := c.Transport.Run(ctx, Op{
		Name: "git-warm-validate",
		Argv: []string{"sh", "-c", gitWarmScript, "rexec-git-warm",
			c.Layout.Tools, id.Digest(), id.PythonDigest, id.Package,
			id.PackageVersion, id.Executable, strings.TrimPrefix(id.Name, "git+"),
			id.Version, gitWarmPython, receipt.LauncherSHA256},
		Stdout: io.Discard,
		Stderr: io.Discard,
	})
	return err == nil && code == statusOK
}
