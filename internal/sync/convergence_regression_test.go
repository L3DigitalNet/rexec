//go:build linux

package sync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/exec"
)

func TestReviewUndeletableMustNotConvergeAfterRecovery(t *testing.T) {
	for _, progress := range []bool{false, true} {
		for _, budget := range []int{1, 3} {
			t.Run(fmt.Sprintf("progress=%v/budget=%d", progress, budget), func(t *testing.T) {
				refusal := pass{stdout: "cannot delete non-empty directory: pkg\n"}
				f := &fakeRunner{passes: []pass{{}, refusal, refusal, refusal, refusal}}
				rm := &recorder{}
				s := stuckSyncer(t, f, rm)
				s.MaxPasses = budget
				if progress {
					s.Progress = func(ProgressEvent) {}
					s.Run = func(ctx context.Context, c exec.Cmd) (string, int, error) {
						if slices.Contains(c.Argv, "--version") {
							return "", 0, nil
						}
						return f.run(ctx, c)
					}
				}
				passes, err := s.Converge(t.Context())
				if !errors.Is(err, ErrMirrorDiverged) {
					t.Errorf("Converge with repeated undeletable report = (%d, %v), want ErrMirrorDiverged", passes, err)
				}
				if passes != budget+2 {
					t.Errorf("passes = %d, want %d", passes, budget+2)
				}
				if rm.calls != 1 {
					t.Errorf("removals = %d, want 1", rm.calls)
				}
			})
		}
	}
}

func TestReviewUndeletableMustNotConvergeWithoutRemover(t *testing.T) {
	f := &fakeRunner{passes: []pass{{}, {stdout: "cannot delete non-empty directory: pkg\n"}}}
	s := stuckSyncer(t, f, nil)
	passes, err := s.Converge(t.Context())
	if !errors.Is(err, ErrMirrorDiverged) {
		t.Fatalf("Converge without remover = (%d, %v), want ErrMirrorDiverged", passes, err)
	}
}

func TestReviewProgressFragmentationAndFraming(t *testing.T) {
	progress := "  1,234  12%  1.20MB/s  0:00:01 (xfr#2, to-chk=3/5)"
	for _, tc := range []struct {
		name, input, want string
		observed          []uint64
	}{
		{"progress-before-itemize", "\r" + progress + "\r\r>f+++++++++ file\n", ">f+++++++++ file\n", []uint64{1234}},
		{"unknown-before-itemize", "\runknown progress\r\r>f+++++++++ file\n", "unknown progress\n>f+++++++++ file\n", nil},
		{"long-before-itemize", strings.Repeat("x", 10000) + "\r>f+++++++++ file\n", strings.Repeat("x", 10000) + "\n>f+++++++++ file\n", nil},
		{"no-final-delimiter", progress, "", []uint64{1234}},
		{"diagnostic-lookalike", "rsync: " + progress + "\n", "rsync: " + progress + "\n", nil},
		{"filename-lookalike", ">f+++++++++ " + progress + "\n", ">f+++++++++ " + progress + "\n", nil},
		{"locale-comma", "\r  1.234  12%  1,20MB/s  0:00:01\r>f+++++++++ file\n", "  1.234  12%  1,20MB/s  0:00:01\n>f+++++++++ file\n", nil},
		{"overflow-counter", "\r18446744073709551616  12%  1.20MB/s  0:00:01\r>f+++++++++ file\n", "18446744073709551616  12%  1.20MB/s  0:00:01\n>f+++++++++ file\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, width := range []int{1, 2, 3, 7, 127, 511, 512, 513, 1024, len(tc.input)} {
				var observed []uint64
				p := &progressParser{observe: func(n uint64) { observed = append(observed, n) }}
				for at := 0; at < len(tc.input); at += width {
					if _, err := p.Write([]byte(tc.input[at:min(at+width, len(tc.input))])); err != nil {
						t.Fatal(err)
					}
					if len(p.pending) > progressRecordLimit {
						t.Fatalf("pending exceeds limit: %d", len(p.pending))
					}
				}
				p.finish()
				if got := p.evidence.String(); got != tc.want {
					t.Fatalf("width %d evidence = %q, want %q", width, got, tc.want)
				}
				if !slices.Equal(observed, tc.observed) {
					t.Fatalf("width %d observations = %v, want %v", width, observed, tc.observed)
				}
			}
		})
	}
}

func TestReviewRealRsyncEscapedItemizedPaths(t *testing.T) {
	requireRsync(t)
	local, remote := t.TempDir(), t.TempDir()
	names := []string{"newline\nfile", "tab\tfile", "cr\rfile", "literal\\#012file", "trailing ", " leading"}
	for _, name := range names {
		writeFile(t, filepath.Join(local, name), "content")
	}
	argv := BuildArgs(DefaultRsyncPath, withTrailingSlash(local), withTrailingSlash(remote), nil, nil, true)
	out, code, err := exec.Output(t.Context(), exec.Cmd{Argv: argv, Stderr: io.Discard})
	if err != nil || code != 0 {
		t.Fatalf("rsync = %d, %v, %q", code, err, out)
	}
	got := ItemizedPaths(out)
	for _, name := range names {
		if !slices.Contains(got, name) {
			t.Errorf("ItemizedPaths omitted exact filesystem name %q; got %q, raw %q", name, got, out)
		}
	}
}

func TestReviewUndeletableRecoveryUsesFilesystemName(t *testing.T) {
	requireRsync(t)
	local, probe := t.TempDir(), t.TempDir()
	actual := "newline\ndir"
	encoded := "newline\\#012dir"
	writeFile(t, filepath.Join(probe, actual, "keep"), "protected fixture")
	argv := BuildArgs(DefaultRsyncPath, withTrailingSlash(local), withTrailingSlash(probe), nil, []FilterRule{{Kind: KindProtect, Pattern: "keep"}}, true)
	out, code, err := exec.Output(t.Context(), exec.Cmd{Argv: argv, Stderr: io.Discard})
	if err != nil || code != 0 {
		t.Fatalf("rsync refusal fixture = %d, %v, %q", code, err, out)
	}
	if !strings.Contains(out, "delete non-empty directory: "+encoded) {
		t.Fatalf("real rsync did not emit escaped refusal: %q", out)
	}
	remote := t.TempDir()
	writeFile(t, filepath.Join(remote, actual, "keep"), "intended recovery target")
	writeFile(t, filepath.Join(remote, encoded, "witness"), "unrelated path")
	f := &fakeRunner{passes: []pass{{}, {stdout: out}, {}}}
	s := &Syncer{LocalRoot: local, RemoteWorktree: remote, Run: f.run}
	if _, err := s.Converge(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(remote, encoded, "witness")); err != nil {
		t.Errorf("recovery removed literal escaped-name neighbor: %v", err)
	}
	if _, err := os.Stat(filepath.Join(remote, actual)); !os.IsNotExist(err) {
		t.Errorf("actual refusal target survived recovery: %v", err)
	}
}

func TestRsyncDisplayPathsDecodeOnce(t *testing.T) {
	for _, tc := range []struct{ display, name string }{
		{`new\#012line`, "new\nline"},
		{`literal\#134#012`, `literal\#012`},
		{`byte\#377`, "byte\xff"},
		{`short\#01`, `short\#01`},
		{`invalid\#400`, `invalid\#400`},
		{" leading trailing ", " leading trailing "},
	} {
		out := "*deleting   " + tc.display + "\n"
		if got := ItemizedPaths(out); !slices.Equal(got, []string{tc.name}) {
			t.Errorf("ItemizedPaths(%q) = %q, want %q", out, got, []string{tc.name})
		}
		if _, ok := deletionPaths(out)[tc.name]; !ok {
			t.Errorf("deletionPaths(%q) omitted %q", out, tc.name)
		}
		if got := UndeletablePaths("cannot delete non-empty directory: " + tc.display + "\n"); !slices.Equal(got, []string{tc.name}) {
			t.Errorf("UndeletablePaths(%q) = %q, want %q", tc.display, got, []string{tc.name})
		}
	}
}

// FuzzProgressFragmentation checks that pipe write boundaries never change the
// evidence or observations, including the switch to oversized passthrough.
func FuzzProgressFragmentation(f *testing.F) {
	for _, input := range []string{
		"\r123 12% 1.20MB/s 0:00:01\r\r>f+++++++++ file\n",
		"cannot delete non-empty directory: new\\#012line\r\n",
		strings.Repeat("x", progressRecordLimit+1) + "\r>f+++++++++ file\n",
		"18446744073709551616 12% 1.20MB/s 0:00:01",
	} {
		f.Add(input, uint16(1))
	}
	f.Fuzz(func(t *testing.T, input string, chunk uint16) {
		if len(input) > 16384 {
			t.Skip("bounded parser input")
		}
		parse := func(width int) (string, []uint64) {
			var observed []uint64
			p := &progressParser{observe: func(n uint64) { observed = append(observed, n) }}
			for at := 0; at < len(input); at += width {
				if _, err := p.Write([]byte(input[at:min(at+width, len(input))])); err != nil {
					t.Fatal(err)
				}
				if len(p.pending) > progressRecordLimit {
					t.Fatalf("pending length = %d, want <= %d", len(p.pending), progressRecordLimit)
				}
			}
			p.finish()
			return p.evidence.String(), observed
		}
		want, wantObserved := parse(max(1, len(input)))
		got, gotObserved := parse(int(chunk) + 1)
		if got != want || !slices.Equal(gotObserved, wantObserved) {
			t.Fatalf("input %q chunk %d = (%q, %v), want (%q, %v)", input, chunk, got, gotObserved, want, wantObserved)
		}
	})
}
