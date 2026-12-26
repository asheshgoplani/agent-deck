package update

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Rate-limit handling for GitHub API calls.
//
// Every agent-deck process on a host shares one anonymous budget of 60
// requests an hour per IP. On a busy shared address (several users' notify
// daemons, remote agents, sandboxes) it runs out, and a release nudge that
// lands while it is spent used to fail once and leave the host on the old
// version until the hourly cache expired (v1.16.43: deckbox flipped at
// +28 min, and only because a second nudge came). Three layers now handle a
// rate-limited answer:
//
//  1. githubAPIGetConditional retries a short wait in place (a secondary
//     limit's Retry-After of a few seconds), bounded by
//     inlineRateLimitMaxWait and inlineRateLimitRetries;
//  2. githubAPIGetConditional records the reset time in the update cache
//     (RecheckAt), so every later check that reads the cache (the notify
//     daemon's per-minute installer) polls again as soon as the limit
//     resets instead of an hour later, and none of them spends a call
//     before it;
//  3. CheckWithRetry, used by a controller's nudge, keeps the detached
//     nudge process alive and checks again after the reset, bounded by
//     NudgeRetryBudget.

// timeNow and rateLimitSleep are test seams: an integration test drives a
// virtual clock through both.
var (
	timeNow        = time.Now
	rateLimitSleep = func(ctx context.Context, d time.Duration) error {
		if d <= 0 {
			return ctx.Err()
		}
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			return nil
		}
	}
)

const (
	// inlineRateLimitMaxWait is the longest a single rate-limited request
	// waits in place before it retries. Interactive callers (`agent-deck
	// --version`, the CLI notice) run the check in the foreground, so a
	// longer wait (a primary limit resets up to an hour later) is left to
	// RecheckAt and CheckWithRetry instead.
	inlineRateLimitMaxWait = 3 * time.Second
	// inlineRateLimitRetries bounds the in-place retries of one request.
	inlineRateLimitRetries = 2
	// rateLimitResetSlack is added to a reset time before trying again:
	// X-RateLimit-Reset has one-second resolution and clocks drift.
	rateLimitResetSlack = 2 * time.Second
	// nudgeRetryJitterMax spreads retries across hosts sharing an IP so a
	// release nudge does not wake every host in the same second after a reset.
	nudgeRetryJitterMax = 15 * time.Second
	// maxRateLimitWaitSecs caps a Retry-After so a huge value cannot
	// overflow time.Duration (and turn into an immediate retry).
	maxRateLimitWaitSecs = 24 * 60 * 60
)

// nudgeRetryJitter returns a random offset in [0, nudgeRetryJitterMax).
var nudgeRetryJitter = func() time.Duration {
	return rand.N(nudgeRetryJitterMax) //nolint:gosec // G404: retry jitter, not crypto
}

// RateLimitError is a GitHub answer that refused the request for its rate
// limit (403 or 429 with rate-limit headers, or an anonymous 403). ResetAt
// is when GitHub says the budget comes back, zero when it did not say.
type RateLimitError struct {
	held    bool // ResetAt already includes the shared cache slack.
	Status  int
	Authed  bool
	ResetAt time.Time
	// What names the request in the message ("" for the latest release).
	What string
}

func (e *RateLimitError) Error() string {
	var b strings.Builder
	b.WriteString("GitHub API rate limit exceeded")
	if e.What != "" {
		b.WriteString(" fetching ")
		b.WriteString(e.What)
	}
	if !e.Authed {
		b.WriteString(" (anonymous limit is 60/hour)")
	}
	if !e.ResetAt.IsZero() {
		fmt.Fprintf(&b, "; resets at %s", e.ResetAt.Local().Format("15:04:05"))
	}
	if !e.Authed {
		b.WriteString(". Set GITHUB_TOKEN or install/login with the gh CLI to authenticate")
	}
	return b.String()
}

// AsRateLimit returns err's *RateLimitError, if it wraps one.
func AsRateLimit(err error) (*RateLimitError, bool) {
	var rl *RateLimitError
	if errors.As(err, &rl) {
		return rl, true
	}
	return nil, false
}

// rateLimitFromResponse reports whether resp is a rate-limit refusal and,
// if so, the error describing it. It peeks at (at most 4 KiB of) the body
// of a 403 to tell a rate limit from a plain permission error, and puts
// what it read back so the caller still sees the whole body.
func rateLimitFromResponse(resp *http.Response, authed bool, now time.Time) (*RateLimitError, bool) {
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusForbidden:
	default:
		return nil, false
	}
	h := resp.Header
	signalled := resp.StatusCode == http.StatusTooManyRequests ||
		strings.TrimSpace(h.Get("X-RateLimit-Remaining")) == "0" ||
		strings.TrimSpace(h.Get("Retry-After")) != ""
	if !signalled && resp.StatusCode == http.StatusForbidden {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(body), resp.Body), resp.Body}
		signalled = strings.Contains(strings.ToLower(string(body)), "rate limit")
	}
	if !signalled {
		return nil, false
	}
	return &RateLimitError{Status: resp.StatusCode, Authed: authed, ResetAt: rateLimitResetAt(h, now)}, true
}

// rateLimitResetAt is when a rate-limited request may be retried: the
// Retry-After header (seconds or an HTTP date) when present, else
// X-RateLimit-Reset (Unix seconds), else zero (unknown).
func rateLimitResetAt(h http.Header, now time.Time) time.Time {
	if ra := strings.TrimSpace(h.Get("Retry-After")); ra != "" {
		if secs, err := strconv.ParseInt(ra, 10, 64); err == nil && secs >= 0 {
			if secs > maxRateLimitWaitSecs {
				secs = maxRateLimitWaitSecs
			}
			return now.Add(time.Duration(secs) * time.Second)
		}
		if t, err := http.ParseTime(ra); err == nil {
			return t
		}
	}
	if reset := strings.TrimSpace(h.Get("X-RateLimit-Reset")); reset != "" {
		if secs, err := strconv.ParseInt(reset, 10, 64); err == nil && secs > 0 {
			return time.Unix(secs, 0)
		}
	}
	return time.Time{}
}

// inlineRateLimitWait is how long to wait in place before retry number
// attempt (0-based) of a rate-limited request, and whether to retry at
// all: only when GitHub's own wait is short (or unknown, with a short
// backoff of 1s, 2s).
func inlineRateLimitWait(rl *RateLimitError, attempt int, now time.Time) (time.Duration, bool) {
	if attempt >= inlineRateLimitRetries {
		return 0, false
	}
	if rl.ResetAt.IsZero() {
		return time.Second << attempt, true
	}
	if !rl.ResetAt.After(now) {
		return 0, false
	}
	wait := rl.ResetAt.Sub(now)
	if wait > inlineRateLimitMaxWait {
		return 0, false
	}
	return wait + time.Second/2, true
}

// NudgeRetryBudget bounds how long a nudge keeps retrying a failed check:
// past the longest primary reset (one hour) plus slack.
const NudgeRetryBudget = 70 * time.Minute

// nudgeRetryMaxAttempts bounds the number of checks one nudge makes.
const nudgeRetryMaxAttempts = 8

// nudgeRetryBackoffMin and nudgeRetryBackoffMax bound the wait after a
// failure that gives no reset time (a network error, a 5xx).
const (
	nudgeRetryBackoffMin = 30 * time.Second
	nudgeRetryBackoffMax = 10 * time.Minute
)

// RetryOptions configures CheckWithRetry. Zero fields take the defaults.
type RetryOptions struct {
	Budget      time.Duration
	MaxAttempts int
	// Sleep waits d or until ctx is done; nil uses the real clock.
	Sleep func(ctx context.Context, d time.Duration) error
	// Now is the clock; nil uses time.Now.
	Now func() time.Time
	Log *slog.Logger
}

// CheckWithRetry runs check and, when it fails, schedules the next try
// instead of giving up: after a rate limit it waits until GitHub's reset
// time (plus slack), after any other error it backs off (30s doubling to
// 10m). It stops at the first success, when ctx is done, after
// MaxAttempts checks, or when the next wait would pass Budget. It returns
// the last result and the number of checks made.
func CheckWithRetry(ctx context.Context, check func() (*UpdateInfo, error), opts RetryOptions) (*UpdateInfo, int, error) {
	if opts.Budget <= 0 {
		opts.Budget = NudgeRetryBudget
	}
	if opts.MaxAttempts <= 0 {
		opts.MaxAttempts = nudgeRetryMaxAttempts
	}
	if opts.Sleep == nil {
		opts.Sleep = rateLimitSleep
	}
	if opts.Now == nil {
		opts.Now = timeNow
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	start := opts.Now()
	backoff := nudgeRetryBackoffMin
	for attempt := 1; ; attempt++ {
		info, err := check()
		if err == nil && info != nil && info.PublishingVersion != "" {
			// A redirect alone cannot install. Retry free discovery during a
			// hold, reserving the final attempt for when REST is available.
			err = errors.New("release is still publishing")
			if attempt == opts.MaxAttempts-1 {
				if cache, loadErr := loadCache(); loadErr == nil && rateLimitPending(cache, opts.Now()) {
					err = &RateLimitError{Status: http.StatusForbidden, ResetAt: cache.RecheckAt, held: true}
				}
			}
		}
		if err == nil {
			if attempt > 1 {
				opts.Log.Info("unattended_check_retry_succeeded", slog.Int("attempt", attempt))
			}
			return info, attempt, nil
		}
		if attempt >= opts.MaxAttempts {
			return info, attempt, err
		}
		now := opts.Now()
		elapsed := now.Sub(start)
		if elapsed < 0 {
			elapsed = 0
		}
		remaining := opts.Budget - elapsed
		var wait time.Duration
		reason := "error"
		if rl, ok := AsRateLimit(err); ok && rl.ResetAt.After(now) {
			reason = "rate_limit"
			wait = rl.ResetAt.Sub(now)
			if wait <= remaining && wait <= math.MaxInt64-rateLimitResetSlack-nudgeRetryJitterMax {
				wait += rateLimitResetSlack + nudgeRetryJitter()
			}
		} else {
			// No reset time, or one already past by this host's clock (a
			// clock ahead of GitHub's): back off rather than retry every
			// few seconds and spend the attempts before the real reset.
			if _, ok := AsRateLimit(err); ok {
				reason = "rate_limit"
			}
			wait = backoff
			backoff *= 2
			if backoff > nudgeRetryBackoffMax {
				backoff = nudgeRetryBackoffMax
			}
		}
		if wait > remaining {
			opts.Log.Warn("unattended_check_retry_gave_up", slog.Int("attempt", attempt), slog.String("reason", reason), slog.Duration("next_wait", wait))
			return info, attempt, err
		}
		opts.Log.Info("unattended_check_retry_scheduled",
			slog.Int("attempt", attempt),
			slog.String("reason", reason),
			slog.Duration("wait", wait),
			slog.String("err", err.Error()))
		if sleepErr := opts.Sleep(ctx, wait); sleepErr != nil {
			return info, attempt, err
		}
	}
}
