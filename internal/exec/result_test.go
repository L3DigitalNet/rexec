package exec

import (
	"context"
	"testing"
)

func TestInterpretResultChildCompletionBeatsLateCancellation(t *testing.T) {
	t.Parallel()

	code, err := interpretResult(
		Cmd{Argv: []string{"program", "credential"}},
		nil,
		false,
		context.Canceled,
	)
	if code != 0 || err != nil {
		t.Fatalf("interpretResult() = (%d, %v), want completed child result (0, nil)", code, err)
	}
}
