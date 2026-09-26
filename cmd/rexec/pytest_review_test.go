package main

import (
	"github.com/L3DigitalNet/rexec/internal/parallel"
	"testing"
)

func TestReviewPytestRecognitionParity(t *testing.T) {
	forms := [][]string{
		{"pytest"}, {"py.test"}, {"python", "-m", "pytest"}, {"python3", "-m", "pytest"},
		{"coverage", "run", "-m", "pytest"}, {"python", "-m", "coverage", "run", "-m", "pytest"},
		{"python3", "-m", "coverage", "run", "-m", "pytest"},
		{"uv", "run", "pytest"}, {"uv", "run", "py.test"},
		{"uv", "run", "python", "-m", "pytest"}, {"uv", "run", "python3", "-m", "pytest"},
		{"uv", "run", "coverage", "run", "-m", "pytest"},
		{"uv", "run", "python", "-m", "coverage", "run", "-m", "pytest"},
		{"uv", "run", "python3", "-m", "coverage", "run", "-m", "pytest"},
	}
	var cases [][]string
	for _, form := range forms {
		cases = append(cases, form)
		for _, prefix := range []string{"/fixture/bin/", "./.venv/bin/"} {
			byPath := append([]string(nil), form...)
			byPath[0] = prefix + byPath[0]
			cases = append(cases, byPath)
			if form[0] == "uv" {
				childPath := append([]string(nil), form...)
				childPath[2] = prefix + childPath[2]
				cases = append(cases, childPath)
			}
		}
		for n := 0; n < len(form); n++ {
			cases = append(cases, form[:n])
		}
		for n := 1; n < len(form); n++ {
			intervening := append([]string(nil), form[:n]...)
			intervening = append(intervening, "--review-option")
			intervening = append(intervening, form[n:]...)
			cases = append(cases, intervening)
		}
	}
	for _, argv := range cases {
		_, probe := xdistProbeArgv(argv)
		decision := parallel.Transform(argv, 8, parallel.Options{AutoParallel: true, PytestXdistAvailable: true})
		if probe != decision.Injected {
			t.Errorf("argv %q: probe recognized=%t, transform injected=%t", argv, probe, decision.Injected)
		}
	}
}
