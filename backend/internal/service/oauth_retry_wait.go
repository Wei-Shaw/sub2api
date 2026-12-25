package service

import (
	"context"
	"time"
)

// waitOAuthRetry waits for an OAuth retry interval unless the caller cancels.
// It returns the context error only for a canceled wait; successful callers are
// never re-checked against the context by this helper.
func waitOAuthRetry(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
