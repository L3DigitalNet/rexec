package parallel

import (
	"errors"
	"testing"
)

func TestParseCPUCount(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		out     string
		want    int
		wantErr bool
	}{
		{name: "plain", out: "24", want: 24},
		{name: "trailing newline", out: "24\n", want: 24},
		{name: "crlf", out: "8\r\n", want: 8},
		{name: "surrounding whitespace", out: "  12 \n\t", want: 12},
		{name: "one cpu", out: "1", want: 1},
		{name: "leading plus", out: "+4", want: 4},
		{name: "empty", out: "", wantErr: true},
		{name: "whitespace only", out: "   \n\t ", wantErr: true},
		{name: "zero", out: "0\n", wantErr: true},
		{name: "negative", out: "-4\n", wantErr: true},
		{name: "garbage", out: "nproc: command not found\n", wantErr: true},
		{name: "float", out: "8.0", wantErr: true},
		{name: "trailing garbage", out: "8 cpus", wantErr: true},
		{name: "multiple lines", out: "8\n16\n", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := ParseCPUCount(tc.out)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseCPUCount(%q) = %d, want error", tc.out, got)
				}
				if !errors.Is(err, ErrInvalidCPUCount) {
					t.Fatalf("ParseCPUCount(%q) error = %v, want ErrInvalidCPUCount", tc.out, err)
				}
				if got != 0 {
					t.Fatalf("ParseCPUCount(%q) = %d on error, want 0", tc.out, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseCPUCount(%q) unexpected error: %v", tc.out, err)
			}
			if got != tc.want {
				t.Fatalf("ParseCPUCount(%q) = %d, want %d", tc.out, got, tc.want)
			}
		})
	}
}

func TestEffectiveJobs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		detected int
		flag     int
		cfg      int
		want     int
	}{
		{name: "detected only", detected: 32, want: 32},
		{name: "flag overrides config and detected", detected: 32, flag: 4, cfg: 24, want: 4},
		{name: "config overrides detected", detected: 32, cfg: 24, want: 24},
		{name: "flag with no config", detected: 32, flag: 8, want: 8},
		{name: "nothing set", want: 0},
		{name: "detection failed with config", cfg: 6, want: 6},
		{name: "detection failed with flag", flag: 6, want: 6},
		{name: "negative flag ignored", detected: 16, flag: -1, want: 16},
		{name: "negative config ignored", detected: 16, cfg: -2, want: 16},
		{name: "negative detected ignored", detected: -8, want: 0},
		{name: "flag of one is honored", detected: 32, cfg: 24, flag: 1, want: 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := EffectiveJobs(tc.detected, tc.flag, tc.cfg); got != tc.want {
				t.Fatalf("EffectiveJobs(%d, %d, %d) = %d, want %d",
					tc.detected, tc.flag, tc.cfg, got, tc.want)
			}
		})
	}
}
