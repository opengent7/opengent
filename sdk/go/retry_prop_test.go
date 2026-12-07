package opengent

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"net/http"
	"strconv"
	"testing"
	"time"
)

func TestPropRetryBackoffRecurrenceNeverOverflows(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x5eed1234, 0x9e3779b9)) //nolint:gosec // deterministic PRNG for property testing

	edgeDurations := []time.Duration{
		0,
		-1,
		-time.Hour,
		time.Duration(math.MinInt64),
		1,
		time.Nanosecond,
		time.Millisecond,
		200 * time.Millisecond,
		5 * time.Second,
		time.Duration(math.MaxInt64 / 4),
		time.Duration(math.MaxInt64 / 2),
		time.Duration(math.MaxInt64/2 + 1),
		time.Duration(math.MaxInt64 - 1),
		time.Duration(math.MaxInt64),
	}

	pickDuration := func() time.Duration {
		if rng.IntN(2) == 0 {
			return edgeDurations[rng.IntN(len(edgeDurations))]
		}
		return time.Duration(int64(rng.Uint64())) //nolint:gosec // full int64 space
	}

	adversarialRetryAfter := []string{
		"",
		"0",
		"-1",
		"-60",
		"-9223372036854775808",
		"1",
		"59",
		"60",
		"61",
		"3600",
		"9223372037",
		"9223372036854775807",
		"99999999999999999999999999999",
		time.Now().Add(-2 * time.Hour).UTC().Format(http.TimeFormat),
		time.Now().Add(48 * time.Hour).UTC().Format(http.TimeFormat),
		"Wed, 21 Oct 2099 07:28:00 GMT",
		"Thu, 01 Jan 1970 00:00:00 GMT",
		"not-a-number",
		"10s",
		"1.5",
		"NaN",
		"Inf",
		"+60",
		" 30 ",
		"\x00",
	}

	for iter := range 300 {
		attempts := rng.IntN(1001) // 0..1000
		base := pickDuration()
		maxDelay := pickDuration()

		// Mirror transport.withRetry normalization & recurrence.
		effAttempts := attempts
		if effAttempts <= 0 {
			effAttempts = 3
		}
		if base <= 0 {
			base = 200 * time.Millisecond
		}
		if maxDelay <= 0 {
			maxDelay = 5 * time.Second
		}
		delay := min(maxDelay, base)
		upperBound := max(maxDelay, 60*time.Second)

		for attempt := 1; attempt <= effAttempts; attempt++ {
			if delay <= 0 || delay > maxDelay {
				t.Fatalf("iter %d attempt %d: invalid delay %v (base=%v max=%v)", iter, attempt, delay, base, maxDelay)
			}

			// Evaluate Retry-After override against adversarial headers.
			hdr := adversarialRetryAfter[rng.IntN(len(adversarialRetryAfter))]
			waitDelay := delay
			if s, err := strconv.Atoi(hdr); err == nil && s > 0 {
				waitDelay = time.Duration(min(s, 60)) * time.Second
			}
			if waitDelay <= 0 || waitDelay > upperBound {
				t.Fatalf("iter %d attempt %d hdr=%q: waitDelay %v out of (0, %v]", iter, attempt, hdr, waitDelay, upperBound)
			}

			next := delay + min(delay, maxDelay-delay)
			if next < delay || next <= 0 || next > maxDelay {
				t.Fatalf("iter %d attempt %d: backoff overflow/non-monotonic: prev=%v next=%v max=%v", iter, attempt, delay, next, maxDelay)
			}
			delay = next
		}
	}
}

func TestPropWithRetryLiveAttemptsAndAdversarialRetryAfter(t *testing.T) {
	rng := rand.New(rand.NewPCG(0xdeadbeef, 0xcafebabe)) //nolint:gosec // deterministic PRNG for property testing

	// Part A: Execute live transport.withRetry across random attempt counts (including up to 1000)
	// and huge BaseDelay values with tiny MaxDelay, plus non-positive/date/garbage Retry-After headers.
	nonPositiveOrGarbage := []string{
		"",
		"0",
		"-1",
		"-9223372036854775808",
		"99999999999999999999999999999",
		time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat),
		time.Now().Add(24 * time.Hour).UTC().Format(http.TimeFormat),
		"Wed, 21 Oct 2099 07:28:00 GMT",
		"garbage",
		"15s",
		"NaN",
		" 42 ",
	}
	hugeBases := []time.Duration{
		0,
		-time.Second,
		time.Nanosecond,
		1 << 60,
		1 << 62,
		time.Duration(math.MaxInt64 - 1),
		time.Duration(math.MaxInt64),
	}

	attemptSamples := []int{0, 1, 2, 5, 16, 64, 128, 1000}
	for i := range 24 {
		attempts := attemptSamples[i%len(attemptSamples)]
		if i >= len(attemptSamples) {
			attempts = rng.IntN(65) // 0..64 random attempts
		}
		wantCalls := attempts
		if wantCalls <= 0 {
			wantCalls = 3
		}
		base := hugeBases[rng.IntN(len(hugeBases))]
		hdr := nonPositiveOrGarbage[rng.IntN(len(nonPositiveOrGarbage))]

		var calls int
		c, err := New(Options{
			BaseURL: "https://platform.example",
			Retry: RetryOptions{
				Attempts:  attempts,
				BaseDelay: base,
				MaxDelay:  time.Nanosecond,
			},
			HTTPClient: &http.Client{Transport: refreshRoundTripper(func(*http.Request) (*http.Response, error) {
				calls++
				h := make(http.Header)
				if hdr != "" {
					h.Set("Retry-After", hdr)
				}
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Header:     h,
					Body:       http.NoBody,
				}, nil
			})},
		})
		if err != nil {
			t.Fatalf("case %d: New: %v", i, err)
		}
		err = c.Do(context.Background(), http.MethodGet, "/me", nil, nil, nil)
		if err == nil || calls != wantCalls {
			t.Fatalf("case %d (attempts=%d base=%v hdr=%q): calls=%d want=%d err=%v", i, attempts, base, hdr, calls, wantCalls, err)
		}
	}

	// Part B: Huge positive integer Retry-After headers and huge MaxDelay MUST NOT overflow
	// to a negative duration (which would trigger an instant timer firing and a 2nd attempt).
	hugeRetryAfters := []string{
		"1",
		"60",
		"61",
		"9223372037",
		strconv.Itoa(math.MaxInt),
		strconv.Itoa(rng.IntN(1<<30) + 61),
		strconv.Itoa(rng.IntN(1<<30) + 100000),
	}
	for _, hdr := range hugeRetryAfters {
		var calls int
		c, err := New(Options{
			BaseURL: "https://platform.example",
			Retry: RetryOptions{
				Attempts:  5,
				BaseDelay: time.Nanosecond,
				MaxDelay:  time.Nanosecond,
			},
			HTTPClient: &http.Client{Transport: refreshRoundTripper(func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     http.Header{"Retry-After": {hdr}},
					Body:       http.NoBody,
				}, nil
			})},
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
		err = c.Do(ctx, http.MethodGet, "/me", nil, nil, nil)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || calls != 1 {
			t.Fatalf("Retry-After=%q: calls=%d err=%v, want 1 call + DeadlineExceeded (overflow would fire timer immediately)", hdr, calls, err)
		}
	}

	// Part C: Huge BaseDelay + huge MaxDelay must also wait without overflowing to negative duration.
	for _, maxD := range []time.Duration{1 << 62, time.Duration(math.MaxInt64 - 1), time.Duration(math.MaxInt64)} {
		var calls int
		c, err := New(Options{
			BaseURL: "https://platform.example",
			Retry: RetryOptions{
				Attempts:  5,
				BaseDelay: time.Duration(math.MaxInt64),
				MaxDelay:  maxD,
			},
			HTTPClient: &http.Client{Transport: refreshRoundTripper(func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{
					StatusCode: http.StatusBadGateway,
					Header:     make(http.Header),
					Body:       http.NoBody,
				}, nil
			})},
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
		err = c.Do(ctx, http.MethodGet, "/me", nil, nil, nil)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || calls != 1 {
			t.Fatalf("huge MaxDelay=%v: calls=%d err=%v, want 1 call + DeadlineExceeded", maxD, calls, err)
		}
	}
}
