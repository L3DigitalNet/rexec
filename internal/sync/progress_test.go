package sync

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/L3DigitalNet/rexec/internal/exec"
)

func TestProgressParserPreservesEvidence(t *testing.T) {
	evidence := ">f+++++++++ odd name 123  10% file\nrsync: diagnostic\n" + strings.Repeat("9", 10000) + "\n"
	progress := "\r  1,234  12%  1.20MB/s  0:00:01 (xfr#2, to-chk=3/5)\r"
	var observations []uint64
	p := &progressParser{observe: func(n uint64) { observations = append(observations, n) }}
	for _, b := range []byte(evidence + progress + "\r>f+++++++++ tail") {
		if _, err := p.Write([]byte{b}); err != nil {
			t.Fatal(err)
		}
		if len(p.pending) > progressRecordLimit {
			t.Fatalf("pending buffer = %d", len(p.pending))
		}
	}
	p.finish()
	if got := p.evidence.String(); got != evidence+">f+++++++++ tail" {
		t.Fatalf("evidence mismatch: got length %d, want %d", len(got), len(evidence+">f+++++++++ tail"))
	}
	if len(observations) != 1 || observations[0] != 1234 {
		t.Fatalf("observations = %v, want [1234]", observations)
	}
}

func TestProgressCapabilityAndFailure(t *testing.T) {
	for _, capable := range []bool{false, true} {
		t.Run(map[bool]string{true: "capable", false: "fallback"}[capable], func(t *testing.T) {
			probes, transfers := 0, 0
			var events []ProgressEvent
			failure := errors.New("cancelled")
			s := &Syncer{Progress: func(e ProgressEvent) { events = append(events, e) }, Run: func(_ context.Context, c exec.Cmd) (string, int, error) {
				if c.Argv[len(c.Argv)-1] == "--version" {
					probes++
					if capable {
						return "", 0, nil
					}
					return "", 1, nil
				}
				transfers++
				hasFlag := false
				for _, arg := range c.Argv {
					if arg == "--outbuf=N" {
						hasFlag = true
					}
				}
				if hasFlag != capable {
					t.Fatalf("progress flags = %v, want %v", hasFlag, capable)
				}
				return "rsync: preserved\n", 24, failure
			}}
			for range 2 {
				out, code, err := s.runProgress(context.Background(), exec.Cmd{Argv: []string{"rsync", "--", "source", "dest"}}, "mirror-transfer")
				if out != "rsync: preserved\n" || code != 24 || !errors.Is(err, failure) {
					t.Fatalf("result = %q, %d, %v", out, code, err)
				}
			}
			if probes != 1 || transfers != 2 || len(events) != 2 {
				t.Fatalf("probes=%d transfers=%d events=%v", probes, transfers, events)
			}
			for _, e := range events {
				if e.HasBytes || e.PhaseOnly == capable {
					t.Fatalf("begin event = %+v", e)
				}
			}
		})
	}
}

func TestProgressStreamsLocalRsync(t *testing.T) {
	source, dest := t.TempDir(), t.TempDir()
	for i, name := range []string{"one", "two", "three"} {
		data := make([]byte, 256*1024)
		for j := range data {
			data[j] = byte(i + j)
		}
		if err := os.WriteFile(filepath.Join(source, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	// dest is created before the files are written into source, so the two roots'
	// mtimes differ whenever those writes cross a second boundary, and rsync then
	// itemizes "./" as a fourth change. Matching them keeps the count about files.
	info, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(dest, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var events []ProgressEvent
	var first time.Time
	s := &Syncer{Progress: func(e ProgressEvent) {
		events = append(events, e)
		if e.HasBytes && e.Bytes > 0 && first.IsZero() {
			first = time.Now()
		}
	}}
	argv := BuildArgs("rsync", withTrailingSlash(source), withTrailingSlash(dest), nil, nil, true)
	argv = append(argv[:1], append([]string{"--bwlimit=256"}, argv[1:]...)...)
	out, code, err := s.runProgress(ctx, exec.Cmd{Argv: argv}, "mirror-transfer")
	ended := time.Now()
	if err != nil || code != 0 {
		t.Fatalf("rsync code=%d err=%v output=%q", code, err, out)
	}
	if first.IsZero() || ended.Sub(first) < 500*time.Millisecond {
		t.Fatalf("first progress %v, end %v, events=%v", first, ended, events)
	}
	if CountItemizedChanges(out) != 3 {
		t.Fatalf("itemized changes = %d, want 3; output=%q", CountItemizedChanges(out), out)
	}
}

func TestProgressCancellation(t *testing.T) {
	source, dest := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "large"), make([]byte, 1024*1024), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s := &Syncer{Progress: func(e ProgressEvent) {
		if e.HasBytes && e.Bytes > 0 {
			cancel()
		}
	}}
	argv := BuildArgs("rsync", withTrailingSlash(source), withTrailingSlash(dest), nil, nil, false)
	argv = append(argv[:1], append([]string{"--bwlimit=128"}, argv[1:]...)...)
	_, _, err := s.runProgress(ctx, exec.Cmd{Argv: argv}, "mirror-transfer")
	if _, ok := errors.AsType[*exec.CancelError](err); !ok {
		t.Fatalf("cancellation error = %v, want CancelError", err)
	}
}

func TestProgressGitObjectRetryPreservesRepairEvidence(t *testing.T) {
	calls := 0
	var phases []string
	s := &Syncer{Progress: func(e ProgressEvent) {
		if !e.HasBytes {
			phases = append(phases, e.Phase)
		}
	}, Run: func(_ context.Context, c exec.Cmd) (string, int, error) {
		if c.Argv[len(c.Argv)-1] == "--version" {
			return "", 0, nil
		}
		calls++
		out := "\r  1,234  12%  1.20MB/s  0:00:01 (xfr#2, to-chk=3/5)\r\r>fc........ ab/object\n"
		if calls == 1 {
			return out, 24, nil
		}
		return out, 0, nil
	}}
	argv := BuildGitContextObjectArgs("rsync", "source/", "dest/", nil, "", true)
	out, err := s.runGitContextPass(context.Background(), argv, nil, gitContextObjectPass)
	if err != nil {
		t.Fatal(err)
	}
	paths := gitContextRepairPaths(out)
	if len(paths) != 1 || paths[0] != "ab/object" {
		t.Fatalf("repair paths = %v, want [ab/object]; output=%q", paths, out)
	}
	if calls != 2 || len(phases) != 2 || phases[0] != "git-context-proof" || phases[1] != "git-context-proof" {
		t.Fatalf("calls=%d phases=%v", calls, phases)
	}
}

func TestProgressDistinguishesMirrorRecovery(t *testing.T) {
	stuck := pass{stdout: ">f.st...... stuck.txt\n"}
	f := &fakeRunner{passes: []pass{{}, stuck, stuck, stuck, {}}}
	rm := &recorder{}
	s := stuckSyncer(t, f, rm)
	var observations []string
	s.Progress = func(e ProgressEvent) {
		if !e.HasBytes {
			observations = append(observations, e.Phase)
		}
	}
	s.Run = func(ctx context.Context, c exec.Cmd) (string, int, error) {
		if c.Argv[len(c.Argv)-1] == "--version" {
			return "", 0, nil
		}
		return f.run(ctx, c)
	}
	s.RemoveRemote = func(ctx context.Context, root string, paths []string) error {
		observations = append(observations, "remove")
		return rm.remove(ctx, root, paths)
	}
	passes, err := s.Converge(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"mirror-transfer", "mirror-verification", "mirror-verification", "mirror-recovery", "remove", "mirror-recovery", "mirror-verification"}
	if !slices.Equal(observations, want) {
		t.Fatalf("observations = %v, want %v", observations, want)
	}
	if passes != 5 || rm.calls != 1 {
		t.Fatalf("passes=%d removals=%d, want 5 and 1", passes, rm.calls)
	}
}

func TestProgressParserUnknownTime(t *testing.T) {
	var bytes []uint64
	p := &progressParser{observe: func(n uint64) { bytes = append(bytes, n) }}
	input := "\r  1,234  12%  1.20MB/s  ??:??:?? (xfr#2, to-chk=3/5)\r>f+++++++++ file\n"
	for _, b := range []byte(input) {
		if _, err := p.Write([]byte{b}); err != nil {
			t.Fatal(err)
		}
	}
	p.finish()
	if len(bytes) != 1 || bytes[0] != 1234 {
		t.Fatalf("bytes = %v, want [1234]", bytes)
	}
	if got := p.evidence.String(); got != ">f+++++++++ file\n" {
		t.Fatalf("evidence = %q", got)
	}
}

func TestProgressParserUnexpectedCRRecords(t *testing.T) {
	for _, diagnostic := range []string{"rsync: unexpected numeric format", strings.Repeat("x", 10000)} {
		t.Run(fmt.Sprintf("length-%d", len(diagnostic)), func(t *testing.T) {
			p := &progressParser{observe: func(n uint64) { t.Fatalf("unexpected observation %d", n) }}
			input := diagnostic + "\r>f+++++++++ canary\\#015name\n"
			for _, b := range []byte(input) {
				if _, err := p.Write([]byte{b}); err != nil {
					t.Fatal(err)
				}
				if len(p.pending) > progressRecordLimit {
					t.Fatalf("pending length = %d", len(p.pending))
				}
			}
			p.finish()
			out := p.evidence.String()
			want := diagnostic + "\n>f+++++++++ canary\\#015name\n"
			if out != want {
				t.Fatalf("evidence differs for diagnostic length %d: got length %d, want %d", len(diagnostic), len(out), len(want))
			}
			if CountItemizedChanges(out) != 1 || !slices.Equal(ItemizedPaths(out), []string{"canary\rname"}) {
				t.Fatalf("itemized evidence lost: %q", out)
			}
		})
	}
}

func TestProgressParserRsync35(t *testing.T) {
	var observed []uint64
	p := &progressParser{observe: func(n uint64) { observed = append(observed, n) }}
	input := "\r         32,768B  12%      0B/s    0:00:00  \r        262,144B 100%    262KB/s    0:00:01 (xfr#1, to-chk=0/2)\r>f+++++++++ file\n"
	for _, b := range []byte(input) {
		if _, err := p.Write([]byte{b}); err != nil {
			t.Fatal(err)
		}
	}
	p.finish()
	if !slices.Equal(observed, []uint64{32768, 262144}) || p.evidence.String() != ">f+++++++++ file\n" {
		t.Fatalf("observations = %v, evidence = %q", observed, p.evidence.String())
	}
}
