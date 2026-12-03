package capabilities

import (
	"context"
	"testing"
)

// Probe starts one goroutine per tool; a wrong WaitGroup count panics at runtime.
func TestProbeDoesNotPanic(t *testing.T) {
	for i := 0; i < 5; i++ {
		_ = Probe(context.Background(), t.TempDir())
	}
}
