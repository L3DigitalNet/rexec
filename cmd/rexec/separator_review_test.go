package main

import "testing"

func TestReviewShellSeparatorValueIsNotAnArgvSeparator(t *testing.T) {
	inv, err := parseTarget([]string{"--shell", "--"})
	if err != nil {
		t.Fatalf("parseTarget(--shell --) = %v; want opaque shell expression", err)
	}
	if inv.opts.shell != "--" || !inv.opts.shellSet {
		t.Fatalf("invocation = %+v", inv)
	}
}
