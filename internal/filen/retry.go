package filen

import (
	"context"
	"fmt"
	"time"
)

const (
	// requestAttempts is how many times one request is made before giving up,
	// so a dropped connection costs neither a listing nor the chunks already
	// read.
	requestAttempts = 3

	// retryBackoff is the wait before a second attempt, doubled for each after.
	retryBackoff = 500 * time.Millisecond
)

// withRetries runs attempt up to requestAttempts times, waiting between tries,
// for as long as it reports a failure a further attempt could clear, and
// returns the last failure when the attempts run out. label names the request
// in the error reported when the context ends the wait.
func withRetries(ctx context.Context, label string, attempt func() (retryable bool, err error)) error {
	backoff := retryBackoff
	var err error
	for n := range requestAttempts {
		var retryable bool
		retryable, err = attempt()
		if err == nil || !retryable || n == requestAttempts-1 {
			return err
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("%s: %w", label, ctx.Err())
		case <-timer.C:
		}
		backoff *= 2
	}
	return err
}
