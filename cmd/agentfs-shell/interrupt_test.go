package main

import (
	"context"
	"os"
	"testing"
	"time"
)

// An interrupt that arrives while a command runs must cancel that command,
// even right after an earlier command finished. The watcher started for the
// earlier command must not still be listening, or it could take the signal.
func TestInterruptReachesTheRunningCommand(t *testing.T) {
	interrupts := make(chan os.Signal, 1)
	s := &session{interrupts: interrupts}
	for i := range 2000 {
		if err := s.cancellable(context.Background(), func(context.Context) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if s.interrupted {
			t.Fatalf("run %d: a command nobody interrupted was reported as interrupted", i)
		}
		err := s.cancellable(context.Background(), func(ctx context.Context) error {
			interrupts <- os.Interrupt
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(5 * time.Second):
				return nil
			}
		})
		if err == nil || !s.interrupted {
			t.Fatalf("run %d: the interrupt did not cancel the running command (err %v)", i, err)
		}
	}
}
