package kws

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

// Opt-in: reserves the provider's single slot for three seconds, sends silence.
func TestLiveSilence(t *testing.T) {
	endpoint := os.Getenv("KWS_LIVE_URL")
	if endpoint == "" {
		t.Skip("live adapter not requested")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	frames := make(chan Frame, 1)
	ready := false
	err := Run(ctx, endpoint, []string{"孙悟空", "悟空", "大圣"}, frames, func() {
		ready = true
		go func() {
			ticker := time.NewTicker(80 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					select {
					case frames <- Frame{PCM: make([]byte, FrameBytes)}:
					case <-ctx.Done():
						return
					}
				}
			}
		}()
	}, func(e Event) { t.Errorf("silence falsely awakened: %+v", e) })
	if !ready || (!errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil) {
		t.Fatalf("ready=%v err=%v", ready, err)
	}
}
