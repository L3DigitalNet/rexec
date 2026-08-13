package safety

import (
	"errors"
	"testing"
)

func TestValidateUnderRootAccepts(t *testing.T) {
	t.Parallel()

	const root = "/srv/rexec/state"

	tests := []struct {
		name   string
		root   string
		target string
		want   string
	}{
		{name: "relative child", root: root, target: "workspace", want: "/srv/rexec/state/workspace"},
		{name: "relative nested", root: root, target: "a/b/c", want: "/srv/rexec/state/a/b/c"},
		{name: "relative dot prefix", root: root, target: "./a/b", want: "/srv/rexec/state/a/b"},
		{name: "interior traversal stays inside", root: root, target: "a/../b", want: "/srv/rexec/state/b"},
		{name: "deep traversal returns to root child", root: root, target: "a/b/../../c", want: "/srv/rexec/state/c"},
		{name: "redundant separators", root: root, target: "a//b///c", want: "/srv/rexec/state/a/b/c"},
		{name: "trailing separator", root: root, target: "a/b/", want: "/srv/rexec/state/a/b"},
		{name: "absolute child", root: root, target: "/srv/rexec/state/a", want: "/srv/rexec/state/a"},
		{name: "absolute with interior traversal", root: root, target: "/srv/rexec/state/a/../b", want: "/srv/rexec/state/b"},
		{name: "unclean root", root: "/srv//rexec/./state/", target: "a", want: "/srv/rexec/state/a"},
		{name: "root with traversal cleans", root: "/srv/x/../rexec", target: "a", want: "/srv/rexec/a"},
		{name: "spaces in component", root: root, target: "my dir/file", want: "/srv/rexec/state/my dir/file"},
		{name: "shell metacharacters are not path escapes", root: root, target: "$(id);rm", want: "/srv/rexec/state/$(id);rm"},
		{name: "utf8 component", root: root, target: "日本語/café", want: "/srv/rexec/state/日本語/café"},
		{name: "dotfile", root: root, target: ".cache/x", want: "/srv/rexec/state/.cache/x"},
		{name: "component named dotdotdot", root: root, target: ".../x", want: "/srv/rexec/state/.../x"},
		{name: "component containing dotdot", root: root, target: "a..b", want: "/srv/rexec/state/a..b"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ValidateUnderRoot(tc.root, tc.target)
			if err != nil {
				t.Fatalf("ValidateUnderRoot(%q, %q) returned error: %v", tc.root, tc.target, err)
			}
			if got != tc.want {
				t.Errorf("ValidateUnderRoot(%q, %q) = %q, want %q", tc.root, tc.target, got, tc.want)
			}
		})
	}
}

func TestValidateUnderRootRejects(t *testing.T) {
	t.Parallel()

	const root = "/srv/rexec/state"

	tests := []struct {
		name    string
		root    string
		target  string
		wantErr error
	}{
		{name: "empty root", root: "", target: "a", wantErr: ErrEmptyPath},
		{name: "empty root and target", root: "", target: "", wantErr: ErrEmptyPath},
		{name: "blank root", root: "   ", target: "a", wantErr: ErrInvalidPath},
		{name: "relative root", root: "srv/rexec", target: "a", wantErr: ErrNotAbsolute},
		{name: "dot root", root: ".", target: "a", wantErr: ErrNotAbsolute},
		{name: "filesystem root", root: "/", target: "a", wantErr: ErrUnsafeRoot},
		{name: "root cleaning to filesystem root", root: "/srv/..", target: "a", wantErr: ErrUnsafeRoot},
		{name: "root with NUL", root: "/srv/re\x00xec", target: "a", wantErr: ErrInvalidPath},

		{name: "empty target", root: root, target: "", wantErr: ErrEmptyPath},
		{name: "blank target", root: root, target: "  ", wantErr: ErrInvalidPath},
		{name: "blank component", root: root, target: "a/ /b", wantErr: ErrInvalidPath},
		{name: "tab component", root: root, target: "a/\t/b", wantErr: ErrInvalidPath},
		{name: "target with NUL", root: root, target: "a\x00b", wantErr: ErrInvalidPath},

		{name: "target is root", root: root, target: ".", wantErr: ErrEscapesRoot},
		{name: "target is root absolute", root: root, target: root, wantErr: ErrEscapesRoot},
		{name: "target is root with trailing slash", root: root, target: root + "/", wantErr: ErrEscapesRoot},
		{name: "target resolves back to root", root: root, target: "a/..", wantErr: ErrEscapesRoot},
		{name: "single dotdot", root: root, target: "..", wantErr: ErrEscapesRoot},
		{name: "leading dotdot", root: root, target: "../x", wantErr: ErrEscapesRoot},
		{name: "sneaky interior escape", root: root, target: "a/../../b", wantErr: ErrEscapesRoot},
		{name: "deep sneaky escape", root: root, target: "a/b/../../../../../etc/passwd", wantErr: ErrEscapesRoot},
		{name: "dot prefixed escape", root: root, target: "./../x", wantErr: ErrEscapesRoot},
		{name: "absolute outside", root: root, target: "/etc/passwd", wantErr: ErrEscapesRoot},
		{name: "absolute traversal outside", root: root, target: "/srv/rexec/state/../../etc", wantErr: ErrEscapesRoot},
		{name: "absolute escape to filesystem root", root: root, target: "/a/../../b", wantErr: ErrEscapesRoot},
		{name: "sibling prefix", root: root, target: "/srv/rexec/state-evil/x", wantErr: ErrEscapesRoot},
		{name: "sibling prefix no separator", root: root, target: "/srv/rexec/statex", wantErr: ErrEscapesRoot},
		{name: "parent of root", root: root, target: "/srv/rexec", wantErr: ErrEscapesRoot},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ValidateUnderRoot(tc.root, tc.target)
			if err == nil {
				t.Fatalf("ValidateUnderRoot(%q, %q) = %q, want error %v", tc.root, tc.target, got, tc.wantErr)
			}
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("ValidateUnderRoot(%q, %q) error = %v, want %v", tc.root, tc.target, err, tc.wantErr)
			}
			if got != "" {
				t.Errorf("ValidateUnderRoot(%q, %q) returned %q with an error, want empty", tc.root, tc.target, got)
			}
		})
	}
}

func TestValidateRelativeArtifactAccepts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "file", in: "dist/pkg.whl", want: "dist/pkg.whl"},
		{name: "dot prefix", in: "./dist/pkg.whl", want: "dist/pkg.whl"},
		{name: "interior traversal", in: "dist/../build/out.bin", want: "build/out.bin"},
		{name: "redundant separators", in: "a//b", want: "a/b"},
		{name: "trailing separator", in: "logs/", want: "logs"},
		{name: "single component", in: "report.xml", want: "report.xml"},
		{name: "dotfile", in: ".coverage", want: ".coverage"},
		{name: "spaces", in: "my dir/my file.txt", want: "my dir/my file.txt"},
		{name: "utf8", in: "résultats/日本語.txt", want: "résultats/日本語.txt"},
		{name: "component containing dotdot", in: "a..b/c", want: "a..b/c"},

		// The Git-metadata guard matches a whole leading component, so names
		// that merely start with or contain ".git" stay retrievable. Workflow
		// files under .github are the case a real repository would hit first.
		{name: "github directory", in: ".github/workflows/ci.yml", want: ".github/workflows/ci.yml"},
		{name: "gitignore file", in: ".gitignore", want: ".gitignore"},
		{name: "git without the dot", in: "git/out.bin", want: "git/out.bin"},
		{name: "git as a suffix", in: "vendor.git/report.xml", want: "vendor.git/report.xml"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ValidateRelativeArtifact(tc.in)
			if err != nil {
				t.Fatalf("ValidateRelativeArtifact(%q) returned error: %v", tc.in, err)
			}
			if got != tc.want {
				t.Errorf("ValidateRelativeArtifact(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestValidateRelativeArtifactRejects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		in      string
		wantErr error
	}{
		{name: "empty", in: "", wantErr: ErrEmptyPath},
		{name: "blank", in: " ", wantErr: ErrInvalidPath},
		{name: "blank component", in: "a/ /b", wantErr: ErrInvalidPath},
		{name: "NUL", in: "a\x00b", wantErr: ErrInvalidPath},
		{name: "absolute", in: "/etc/passwd", wantErr: ErrEscapesRoot},
		{name: "absolute root", in: "/", wantErr: ErrEscapesRoot},
		{name: "dot", in: ".", wantErr: ErrEscapesRoot},
		{name: "dot slash", in: "./", wantErr: ErrEscapesRoot},
		{name: "dotdot", in: "..", wantErr: ErrEscapesRoot},
		{name: "leading dotdot", in: "../secrets", wantErr: ErrEscapesRoot},
		{name: "sneaky escape", in: "a/../../secrets", wantErr: ErrEscapesRoot},
		{name: "deep sneaky escape", in: "a/b/c/../../../../etc/passwd", wantErr: ErrEscapesRoot},
		{name: "dot prefixed escape", in: "./../x", wantErr: ErrEscapesRoot},
		{name: "resolves to base", in: "a/..", wantErr: ErrEscapesRoot},

		// Retrieving the mirror's Git metadata would rsync the worker's HEAD,
		// index, refs and objects over the local repository's own, which is
		// what the read-only claim about the materialized context forbids. The
		// spellings below are the ways the same local directory can be named:
		// a bare directory, a file inside it, an indirect path that cleans down
		// to it, and — on the case-insensitive filesystems macOS ships — a
		// different case.
		{name: "git directory", in: ".git", wantErr: ErrGitMetadata},
		{name: "file inside git", in: ".git/HEAD", wantErr: ErrGitMetadata},
		{name: "nested inside git", in: ".git/refs/heads/main", wantErr: ErrGitMetadata},
		{name: "dot prefixed git", in: "./.git", wantErr: ErrGitMetadata},
		{name: "git with trailing slash", in: ".git/", wantErr: ErrGitMetadata},
		{name: "git reached by traversal", in: "dist/../.git/index", wantErr: ErrGitMetadata},
		{name: "uppercase git", in: ".GIT", wantErr: ErrGitMetadata},
		{name: "mixed case git", in: ".Git/objects", wantErr: ErrGitMetadata},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ValidateRelativeArtifact(tc.in)
			if err == nil {
				t.Fatalf("ValidateRelativeArtifact(%q) = %q, want error %v", tc.in, got, tc.wantErr)
			}
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("ValidateRelativeArtifact(%q) error = %v, want %v", tc.in, err, tc.wantErr)
			}
			if got != "" {
				t.Errorf("ValidateRelativeArtifact(%q) returned %q with an error, want empty", tc.in, got)
			}
		})
	}
}
