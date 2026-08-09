package sync

import (
	"slices"
	"testing"
)

func TestBuildArgsInitialPass(t *testing.T) {
	t.Parallel()

	got := BuildArgs("rsync", "/repo/", "worker:/remote/wt/", []string{".git/", "secrets/"}, false)
	want := []string{
		"rsync", "-rlptD", "--delete", "--delete-delay", "-s",
		"--exclude=.git/", "--exclude=secrets/",
		"--", "/repo/", "worker:/remote/wt/",
	}
	if !slices.Equal(got, want) {
		t.Errorf("BuildArgs\n got %q\nwant %q", got, want)
	}
}

func TestBuildArgsItemizePass(t *testing.T) {
	t.Parallel()

	got := BuildArgs("rsync", "/repo/", "worker:/remote/wt/", nil, true)
	want := []string{
		"rsync", "-rlptD", "--delete", "--delete-delay", "-s",
		"--itemize-changes", "--", "/repo/", "worker:/remote/wt/",
	}
	if !slices.Equal(got, want) {
		t.Errorf("BuildArgs\n got %q\nwant %q", got, want)
	}
}

// Excludes are order-sensitive because rsync applies the first matching rule.
func TestBuildArgsPreservesExcludeOrder(t *testing.T) {
	t.Parallel()

	excludes := []string{"a/", "b/", "c/", "a/"}
	got := BuildArgs("rsync", "/s/", "/d/", excludes, false)

	var seen []string
	for _, arg := range got {
		if len(arg) > len("--exclude=") && arg[:len("--exclude=")] == "--exclude=" {
			seen = append(seen, arg[len("--exclude="):])
		}
	}
	if !slices.Equal(seen, excludes) {
		t.Errorf("exclude order\n got %q\nwant %q", seen, excludes)
	}
}

func TestBuildArgsOmitsCompressionAndArchive(t *testing.T) {
	t.Parallel()

	got := BuildArgs("rsync", "/s/", "/d/", nil, false)
	for _, forbidden := range []string{"-z", "--compress", "-a", "--archive"} {
		if slices.Contains(got, forbidden) {
			t.Errorf("BuildArgs must not pass %q: %q", forbidden, got)
		}
	}
}

func TestBuildArgsCustomRsyncPath(t *testing.T) {
	t.Parallel()

	got := BuildArgs("/opt/bin/rsync", "/s/", "/d/", nil, false)
	if got[0] != "/opt/bin/rsync" {
		t.Errorf("argv[0] = %q, want %q", got[0], "/opt/bin/rsync")
	}
}

func TestBuildPullArgs(t *testing.T) {
	t.Parallel()

	got := BuildPullArgs("rsync", "worker:/remote/wt/dist", "/repo/")
	want := []string{"rsync", "-rlptD", "-s", "--", "worker:/remote/wt/dist", "/repo/"}
	if !slices.Equal(got, want) {
		t.Errorf("BuildPullArgs\n got %q\nwant %q", got, want)
	}
}

// The local tree is authoritative, so a pull must never delete local files.
func TestBuildPullArgsNeverDeletes(t *testing.T) {
	t.Parallel()

	got := BuildPullArgs("rsync", "host:/wt/dist", "/repo/")
	for _, forbidden := range []string{"--delete", "--delete-delay", "--delete-after"} {
		if slices.Contains(got, forbidden) {
			t.Errorf("BuildPullArgs must not pass %q: %q", forbidden, got)
		}
	}
}

func TestRemoteSpec(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		host string
		path string
		want string
	}{
		{name: "with host", host: "worker", path: "/wt/", want: "worker:/wt/"},
		{name: "local mode", host: "", path: "/wt/", want: "/wt/"},
		{name: "path with spaces", host: "worker", path: "/my wt/", want: "worker:/my wt/"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := remoteSpec(tc.host, tc.path); got != tc.want {
				t.Errorf("remoteSpec(%q, %q) = %q, want %q", tc.host, tc.path, got, tc.want)
			}
		})
	}
}

// Paths containing spaces reach rsync as single argv elements and are never
// quoted for a remote shell, because -s keeps them off the shell command line.
func TestSyncerPathsWithSpacesAreNotQuoted(t *testing.T) {
	t.Parallel()

	s := &Syncer{
		Host:           "worker",
		LocalRoot:      "/home/dev/my repo",
		RemoteWorktree: "/srv/rexec/work trees/abc",
	}
	argv := BuildArgs(s.rsyncPath(), s.source(), s.destination(), nil, false)

	source, dest := argv[len(argv)-2], argv[len(argv)-1]
	if source != "/home/dev/my repo/" {
		t.Errorf("source = %q, want %q", source, "/home/dev/my repo/")
	}
	if dest != "worker:/srv/rexec/work trees/abc/" {
		t.Errorf("dest = %q, want %q", dest, "worker:/srv/rexec/work trees/abc/")
	}
	if !slices.Contains(argv, "-s") {
		t.Errorf("argv must carry -s so remote paths bypass the remote shell: %q", argv)
	}
}

func TestSyncerAddsTrailingSlashOnlyOnce(t *testing.T) {
	t.Parallel()

	s := &Syncer{Host: "h", LocalRoot: "/repo/", RemoteWorktree: "/wt/"}
	if got := s.source(); got != "/repo/" {
		t.Errorf("source = %q, want %q", got, "/repo/")
	}
	if got := s.destination(); got != "h:/wt/" {
		t.Errorf("destination = %q, want %q", got, "h:/wt/")
	}
}
