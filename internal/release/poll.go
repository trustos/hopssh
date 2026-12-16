package release

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// transient reports whether a failed look is one a poll waits out: GitHub or
// the control plane gave no answer (a network error or a timeout), answered
// 5xx or 429, answered 204, which carries nothing, or named another release
// than the one waited for (staleOffer). Any other failure stops the step at once.
func transient(err error) bool {
	var ne *netError
	if errors.As(err, &ne) {
		return true
	}
	var so *staleOffer
	if errors.As(err, &so) {
		return true
	}
	var se *statusError
	if errors.As(err, &se) {
		return se.code >= 500 || se.code == http.StatusTooManyRequests || se.code == http.StatusNoContent
	}
	return false
}

// failedLook decides what a poll does with a look that failed. It returns nil
// when the look is to be tried again after a poll interval: the first such
// failure of a step is logged. It returns an error that stops the step when
// the failure is not transient, when the release is stopped, or when the
// step's deadline has passed; the error names the step and its wait. A stop
// because the release itself ended, by its deadline or an interrupt, carries the
// context's error beside the look's: desktopStopped tells such a stop from a
// failure by it.
func (r *releaser) failedLook(ctx context.Context, step string, err error, deadline time.Time, wait time.Duration) error {
	if !transient(err) {
		return err
	}
	if ctx.Err() != nil {
		return fmt.Errorf("%s: %w: %w", step, ctx.Err(), err)
	}
	if time.Now().After(deadline) {
		if !deadline.Before(r.until) {
			// ctx ends at about r.until too: the step got here first.
			return fmt.Errorf("%s did not answer within %s: %w: %w; %s", step, wait, context.DeadlineExceeded, err, again)
		}
		return fmt.Errorf("%s did not answer within %s: %w; %s", step, wait, err, again)
	}
	if !r.warned[step] {
		r.warned[step] = true
		r.logf("%s: %v: trying again until %s", step, err, deadline.Format("15:04:05"))
	}
	return nil
}

// pollRead runs look until it answers, looking again every Poll. look gets a
// context that ends at deadline, so a look that hangs ends with its step, not
// after the client's own timeout. A failed look is handled by failedLook.
func pollRead[T any](ctx context.Context, r *releaser, step string, deadline time.Time, wait time.Duration, look func(context.Context) (T, error)) (T, error) {
	return pollReadEvery(ctx, r, r.cfg.Poll, step, deadline, wait, look)
}

// pollReadEvery is pollRead with its own interval between two looks: the
// looks of hopssh.com's /version are every VersionPoll.
func pollReadEvery[T any](ctx context.Context, r *releaser, every time.Duration, step string, deadline time.Time, wait time.Duration, look func(context.Context) (T, error)) (T, error) {
	for {
		lctx, cancel := context.WithDeadline(ctx, deadline)
		v, err := look(lctx)
		cancel()
		if err == nil {
			return v, nil
		}
		var zero T
		if err := r.failedLook(ctx, step, err, deadline, wait); err != nil {
			return zero, err
		}
		if err := r.sleepEvery(ctx, every); err != nil {
			return zero, err
		}
	}
}
