package config_test

import (
	"fmt"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/config"
)

func TestReviewPreserveRejectsLeadingTraversal(t *testing.T) {
	for _, rel := range []string{"..", "../outside", "../../outside/stamp"} {
		t.Run(rel, func(t *testing.T) {
			root := writeRoot(t, map[string]string{config.RootFileName: fmt.Sprintf("schema = 1\n[sync]\npreserve = [%q]\n", rel)})
			_, err := config.LoadRoot(root)
			if got := config.ReasonOf(err); got != config.ReasonSyncPathUnsafe {
				t.Fatalf("LoadRoot(preserve=%q) reason = %q, error = %v; want %q", rel, got, err, config.ReasonSyncPathUnsafe)
			}
		})
	}
}
