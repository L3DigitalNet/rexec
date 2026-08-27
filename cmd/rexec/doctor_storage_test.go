package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/worker"
)

// Capacity advisory proof (GitHub #15).
//
// The subject is storageReport.capacityWarnings plus the checklist rendering it
// drives, because the thresholds are the whole behavior: doctor already
// measured these numbers and reported an 87%-full worker as [ok] ready.
//
// Sizes are written as multiples of gib so a case reads as the volume shape it
// pins ("100 GiB volume, 13 GiB free") rather than as a KiB literal.
const gib = int64(1024 * 1024)

func TestCapacityWarnings(t *testing.T) {
	cases := []struct {
		name     string
		report   storageReport
		want     int
		contains []string
	}{
		{
			// The healthy control: comfortably above both thresholds, so the
			// advisory must stay silent rather than warn on every run.
			name:   "healthy volume warns about nothing",
			report: storageReport{totalKiB: 100 * gib, freeKiB: 60 * gib, sizes: map[string]int64{"workspaces": 20 * gib}},
			want:   0,
		},
		{
			// The reported worker from #15: free space above the 5 GiB floor
			// but below the 20 GiB headroom, and workspaces past half the
			// volume, so both thresholds fire on one report.
			name:     "87 percent full worker warns on headroom and share",
			report:   storageReport{totalKiB: 100 * gib, freeKiB: 13 * gib, sizes: map[string]int64{"workspaces": 66 * gib}},
			want:     2,
			contains: []string{"13.0 GiB free", "20.0 GiB", "66.0 GiB", "rexec clean --all", "rexec reclaim"},
		},
		{
			// Headroom alone: a small volume can be short of free space while
			// workspaces are a minority of it.
			name:     "low free space alone warns",
			report:   storageReport{totalKiB: 40 * gib, freeKiB: 8 * gib, sizes: map[string]int64{"workspaces": 10 * gib}},
			want:     1,
			contains: []string{"8.0 GiB free"},
		},
		{
			// Share alone: plenty free, but capacity has become workspaces —
			// the growth shape reclamation exists for.
			name:     "workspace share alone warns",
			report:   storageReport{totalKiB: 400 * gib, freeKiB: 200 * gib, sizes: map[string]int64{"workspaces": 210 * gib}},
			want:     1,
			contains: []string{"210.0 GiB", "50%"},
		},
		{
			// The boundaries are exclusive on both sides: exactly the headroom
			// and exactly half the volume are still acceptable.
			name: "exactly at both thresholds does not warn",
			report: storageReport{
				totalKiB: 100 * gib,
				freeKiB:  worker.MinFreeKiB * capacityHeadroomMultiple,
				sizes:    map[string]int64{"workspaces": 50 * gib},
			},
			want: 0,
		},
		{
			// A zero total means the df probe produced no volume line; a share
			// warning derived from an absent measurement would be noise, while
			// the headroom check still reads the free figure it was given.
			name:   "unmeasured volume yields no share warning",
			report: storageReport{totalKiB: 0, freeKiB: 100 * gib, sizes: map[string]int64{"workspaces": 1 * gib}},
			want:   0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.report.capacityWarnings()
			if len(got) != tc.want {
				t.Fatalf("capacityWarnings() = %q, want %d warning(s)", got, tc.want)
			}
			joined := strings.Join(got, "\n")
			for _, want := range tc.contains {
				if !strings.Contains(joined, want) {
					t.Errorf("warnings = %q, want them to mention %q", joined, want)
				}
			}
		})
	}
}

// A warning is guidance, not unreadiness: it renders as [warn] and leaves the
// verdict "ready" with exit 0, which is the distinction from fail that #15
// asks for.
func TestChecklistWarnKeepsVerdictReady(t *testing.T) {
	var out bytes.Buffer
	c := &checklist{out: &out}
	c.ok("storage on the worker tool volume: 100.0 GiB total, 13.0 GiB free")
	c.warn("worker capacity is low: %s free", formatKiB(13*gib))

	if c.failed {
		t.Error("checklist.failed = true after warn, want false")
	}
	// doctorVerdict touches the recorder only on the failure branch, so a nil
	// recorder here proves the warn path never reaches it.
	code, err := doctorVerdict(c, nil)
	if code != 0 || err != nil {
		t.Errorf("doctorVerdict() = (%d, %v), want (0, nil)", code, err)
	}
	report := out.String()
	if !strings.Contains(report, "[warn] worker capacity is low: 13.0 GiB free") {
		t.Errorf("report = %q, want a [warn] line", report)
	}
	if strings.Contains(report, "[fail]") || !strings.Contains(report, "\nready\n") {
		t.Errorf("report = %q, want no [fail] line and the ready verdict", report)
	}
}
