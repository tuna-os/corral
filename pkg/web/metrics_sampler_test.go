package web

import (
	"context"
	"testing"
	"time"
)

// The sampler of a server that ended must not go on calling kubectl.
func TestMetricSampler_EndsWithItsServer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := startMetricSampler(ctx)
	select {
	case <-done:
		t.Fatal("the sampler ended before its server")
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the sampler goes on after its server ended")
	}
}
