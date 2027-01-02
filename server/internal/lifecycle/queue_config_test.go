package lifecycle

import (
	"cmp"
	"io"
	"log/slog"
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
)

func TestLifecycleQueueConfigsDefaultIntervals(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, workers := range []int{4, 10, 32} {
		t.Run("workers_"+strconv.Itoa(workers), func(t *testing.T) {
			ctrl := NewController(Options{Logger: logger})
			cfg := newRiverConfig(nil, ctrl, workers, logger)
			if cfg.PollOnly {
				t.Fatal("PollOnly must remain false to preserve LISTEN/NOTIFY wakeups")
			}
			if cfg.FetchCooldown != 0 || cfg.FetchPollInterval != 0 {
				t.Fatalf("client fetch defaults mutated: cooldown=%v poll=%v", cfg.FetchCooldown, cfg.FetchPollInterval)
			}
			if len(cfg.PeriodicJobs) == 0 {
				t.Fatal("expected periodic jobs in normal worker mode")
			}

			defaultWorkers, fastWorkers, imageBuildWorkers, v2Workers, capWorkers := splitLifecycleWorkers(workers)
			want := map[string]river.QueueConfig{
				river.QueueDefault: {
					MaxWorkers: defaultWorkers,
				},
				QueueOperationV2: {
					MaxWorkers:        v2Workers,
					FetchCooldown:     operationQueueFetchCooldown,
					FetchPollInterval: operationQueueFetchPollInterval,
				},
				QueueCapabilityAutoRestart: {
					MaxWorkers:        capWorkers,
					FetchCooldown:     operationQueueFetchCooldown,
					FetchPollInterval: operationQueueFetchPollInterval,
				},
				QueuePeriodicFast: {
					MaxWorkers:        fastWorkers,
					FetchCooldown:     operationQueueFetchCooldown,
					FetchPollInterval: backgroundQueueFetchPollInterval,
				},
				QueueImageBuild: {
					MaxWorkers:        imageBuildWorkers,
					FetchCooldown:     operationQueueFetchCooldown,
					FetchPollInterval: backgroundQueueFetchPollInterval,
				},
				QueuePlatformEgress: {
					MaxWorkers:        platformEgressWorkers,
					FetchCooldown:     operationQueueFetchCooldown,
					FetchPollInterval: backgroundQueueFetchPollInterval,
				},
				QueueEvalTrial: {
					MaxWorkers:        evalTrialWorkers,
					FetchCooldown:     operationQueueFetchCooldown,
					FetchPollInterval: backgroundQueueFetchPollInterval,
				},
				QueueTargetMigrationV1: {
					MaxWorkers:        targetMigrationWorkers,
					FetchCooldown:     operationQueueFetchCooldown,
					FetchPollInterval: backgroundQueueFetchPollInterval,
				},
			}
			assertQueueConfigsEqual(t, cfg.Queues, want)

			if _, _, err := NewQueue(&pgxpool.Pool{}, ctrl, workers, logger); err != nil {
				t.Fatalf("NewQueue validation failed: %v", err)
			}
		})
	}
}

func TestLifecycleQueueConfigsFetchPollIntervalOverride(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	defaultWorkers, fastWorkers, imageBuildWorkers, v2Workers, capWorkers := splitLifecycleWorkers(10)

	cases := []struct {
		name            string
		override        time.Duration
		wantDefaultPoll time.Duration
		wantDefaultCD   time.Duration
		wantOpPoll      time.Duration
		wantBgPoll      time.Duration
		wantCD          time.Duration
	}{
		{
			name:            "zero_uses_split_defaults",
			override:        0,
			wantDefaultPoll: 0,
			wantDefaultCD:   0,
			wantOpPoll:      200 * time.Millisecond,
			wantBgPoll:      2 * time.Second,
			wantCD:          25 * time.Millisecond,
		},
		{
			name:            "negative_ignored_uses_split_defaults",
			override:        -10 * time.Millisecond,
			wantDefaultPoll: 0,
			wantDefaultCD:   0,
			wantOpPoll:      200 * time.Millisecond,
			wantBgPoll:      2 * time.Second,
			wantCD:          25 * time.Millisecond,
		},
		{
			name:            "sub_cooldown_override_clamps_cooldown",
			override:        5 * time.Millisecond,
			wantDefaultPoll: 5 * time.Millisecond,
			wantDefaultCD:   5 * time.Millisecond,
			wantOpPoll:      5 * time.Millisecond,
			wantBgPoll:      5 * time.Millisecond,
			wantCD:          5 * time.Millisecond,
		},
		{
			name:            "integration_test_25ms_override",
			override:        25 * time.Millisecond,
			wantDefaultPoll: 25 * time.Millisecond,
			wantDefaultCD:   25 * time.Millisecond,
			wantOpPoll:      25 * time.Millisecond,
			wantBgPoll:      25 * time.Millisecond,
			wantCD:          25 * time.Millisecond,
		},
		{
			name:            "mid_range_500ms_override",
			override:        500 * time.Millisecond,
			wantDefaultPoll: 500 * time.Millisecond,
			wantDefaultCD:   25 * time.Millisecond,
			wantOpPoll:      500 * time.Millisecond,
			wantBgPoll:      500 * time.Millisecond,
			wantCD:          25 * time.Millisecond,
		},
		{
			name:            "slow_5s_override",
			override:        5 * time.Second,
			wantDefaultPoll: 5 * time.Second,
			wantDefaultCD:   25 * time.Millisecond,
			wantOpPoll:      5 * time.Second,
			wantBgPoll:      5 * time.Second,
			wantCD:          25 * time.Millisecond,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := NewController(Options{Logger: logger, FetchPollInterval: tc.override})
			cfg := newRiverConfig(nil, ctrl, 10, logger)
			if cfg.PollOnly {
				t.Fatal("PollOnly must remain false")
			}
			want := map[string]river.QueueConfig{
				river.QueueDefault: {
					MaxWorkers:        defaultWorkers,
					FetchCooldown:     tc.wantDefaultCD,
					FetchPollInterval: tc.wantDefaultPoll,
				},
				QueueOperationV2: {
					MaxWorkers:        v2Workers,
					FetchCooldown:     tc.wantCD,
					FetchPollInterval: tc.wantOpPoll,
				},
				QueueCapabilityAutoRestart: {
					MaxWorkers:        capWorkers,
					FetchCooldown:     tc.wantCD,
					FetchPollInterval: tc.wantOpPoll,
				},
				QueuePeriodicFast: {
					MaxWorkers:        fastWorkers,
					FetchCooldown:     tc.wantCD,
					FetchPollInterval: tc.wantBgPoll,
				},
				QueueImageBuild: {
					MaxWorkers:        imageBuildWorkers,
					FetchCooldown:     tc.wantCD,
					FetchPollInterval: tc.wantBgPoll,
				},
				QueuePlatformEgress: {
					MaxWorkers:        platformEgressWorkers,
					FetchCooldown:     tc.wantCD,
					FetchPollInterval: tc.wantBgPoll,
				},
				QueueEvalTrial: {
					MaxWorkers:        evalTrialWorkers,
					FetchCooldown:     tc.wantCD,
					FetchPollInterval: tc.wantBgPoll,
				},
				QueueTargetMigrationV1: {
					MaxWorkers:        targetMigrationWorkers,
					FetchCooldown:     tc.wantCD,
					FetchPollInterval: tc.wantBgPoll,
				},
			}
			assertQueueConfigsEqual(t, cfg.Queues, want)

			if _, _, err := NewQueue(&pgxpool.Pool{}, ctrl, 10, logger); err != nil {
				t.Fatalf("NewQueue validation failed for override=%v: %v", tc.override, err)
			}
		})
	}
}

func TestLifecycleQueueConfigsDrainV2OnlyAndInsertOnly(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("drain_default", func(t *testing.T) {
		ctrl := NewController(Options{Logger: logger, DrainV2Only: true})
		cfg := newRiverConfig(nil, ctrl, 10, logger)
		if cfg.PollOnly {
			t.Fatal("PollOnly must remain false in drain mode")
		}
		if len(cfg.PeriodicJobs) != 0 {
			t.Fatalf("drain mode must not register periodic jobs, got %d", len(cfg.PeriodicJobs))
		}
		v2Workers, capWorkers := splitDrainV2Workers(10)
		want := map[string]river.QueueConfig{
			QueueOperationV2: {
				MaxWorkers:        v2Workers,
				FetchCooldown:     operationQueueFetchCooldown,
				FetchPollInterval: operationQueueFetchPollInterval,
			},
			QueueCapabilityAutoRestart: {
				MaxWorkers:        capWorkers,
				FetchCooldown:     operationQueueFetchCooldown,
				FetchPollInterval: operationQueueFetchPollInterval,
			},
		}
		assertQueueConfigsEqual(t, cfg.Queues, want)
		if _, _, err := NewQueue(&pgxpool.Pool{}, ctrl, 10, logger); err != nil {
			t.Fatalf("NewQueue drain mode validation failed: %v", err)
		}
	})

	t.Run("drain_with_override", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			override time.Duration
			wantCD   time.Duration
		}{
			{name: "25ms", override: 25 * time.Millisecond, wantCD: 25 * time.Millisecond},
			{name: "5ms", override: 5 * time.Millisecond, wantCD: 5 * time.Millisecond},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctrl := NewController(Options{Logger: logger, DrainV2Only: true, FetchPollInterval: tc.override})
				cfg := newRiverConfig(nil, ctrl, 4, logger)
				if len(cfg.PeriodicJobs) != 0 {
					t.Fatalf("drain mode must not register periodic jobs, got %d", len(cfg.PeriodicJobs))
				}
				v2Workers, capWorkers := splitDrainV2Workers(4)
				want := map[string]river.QueueConfig{
					QueueOperationV2: {
						MaxWorkers:        v2Workers,
						FetchCooldown:     tc.wantCD,
						FetchPollInterval: tc.override,
					},
					QueueCapabilityAutoRestart: {
						MaxWorkers:        capWorkers,
						FetchCooldown:     tc.wantCD,
						FetchPollInterval: tc.override,
					},
				}
				assertQueueConfigsEqual(t, cfg.Queues, want)
				if _, _, err := NewQueue(&pgxpool.Pool{}, ctrl, 4, logger); err != nil {
					t.Fatalf("NewQueue drain mode override validation failed: %v", err)
				}
			})
		}
	})

	t.Run("insert_only_zero_workers", func(t *testing.T) {
		for _, drain := range []bool{false, true} {
			ctrl := NewController(Options{Logger: logger, DrainV2Only: drain, FetchPollInterval: 25 * time.Millisecond})
			cfg := newRiverConfig(nil, ctrl, 0, logger)
			if cfg.Queues != nil {
				t.Fatalf("drain=%v workers=0 queues = %#v, want nil", drain, cfg.Queues)
			}
			if len(cfg.PeriodicJobs) != 0 {
				t.Fatalf("drain=%v workers=0 periodic jobs = %d, want 0", drain, len(cfg.PeriodicJobs))
			}
			if _, _, err := NewQueue(nil, ctrl, 0, logger); err != nil {
				t.Fatalf("NewQueue insert-only failed: %v", err)
			}
		}
	})
}

func TestLifecycleIdleQueuePollRateBeforeAfter(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	afterCfg := newRiverConfig(nil, NewController(Options{Logger: logger}), 10, logger)

	beforeQueues := map[string]river.QueueConfig{
		river.QueueDefault:         {},
		QueuePeriodicFast:          {FetchCooldown: operationQueueFetchCooldown, FetchPollInterval: operationQueueFetchPollInterval},
		QueueImageBuild:            {FetchCooldown: operationQueueFetchCooldown, FetchPollInterval: operationQueueFetchPollInterval},
		QueuePlatformEgress:        {FetchCooldown: operationQueueFetchCooldown, FetchPollInterval: operationQueueFetchPollInterval},
		QueueEvalTrial:             {FetchCooldown: operationQueueFetchCooldown, FetchPollInterval: operationQueueFetchPollInterval},
		QueueTargetMigrationV1:     {FetchCooldown: operationQueueFetchCooldown, FetchPollInterval: operationQueueFetchPollInterval},
		QueueOperationV2:           {FetchCooldown: operationQueueFetchCooldown, FetchPollInterval: operationQueueFetchPollInterval},
		QueueCapabilityAutoRestart: {FetchCooldown: operationQueueFetchCooldown, FetchPollInterval: operationQueueFetchPollInterval},
	}

	const secondsPerDay = 86400.0
	computeRates := func(queues map[string]river.QueueConfig) (nominalPerSec, nominalPerDay, jitteredPerSec, jitteredPerDay float64) {
		for _, qc := range queues {
			effective := cmp.Or(qc.FetchPollInterval, river.FetchPollIntervalDefault)
			nominalSec := effective.Seconds()
			nominalPerSec += 1.0 / nominalSec

			jitterRange := max(effective/10, 10*time.Millisecond)
			expectedJitteredSec := effective.Seconds() + jitterRange.Seconds()/2.0
			jitteredPerSec += 1.0 / expectedJitteredSec
		}
		return nominalPerSec, nominalPerSec * secondsPerDay, jitteredPerSec, jitteredPerSec * secondsPerDay
	}

	beforeNomSec, beforeNomDay, beforeJitSec, beforeJitDay := computeRates(beforeQueues)
	afterNomSec, afterNomDay, afterJitSec, afterJitDay := computeRates(afterCfg.Queues)

	nominalReduction := (beforeNomSec - afterNomSec) / beforeNomSec
	jitteredReduction := (beforeJitSec - afterJitSec) / beforeJitSec
	nominalSavedPerDay := beforeNomDay - afterNomDay
	jitteredSavedPerDay := beforeJitDay - afterJitDay

	t.Logf("idle timer-triggered polls/replica: before=%.2f/s (%.0f nominal/day, %.0f jittered/day) after=%.2f/s (%.0f nominal/day, %.0f jittered/day) saved=%.0f nominal/day (%.0f jittered/day, %.2f%%)",
		beforeNomSec, beforeNomDay, beforeJitDay,
		afterNomSec, afterNomDay, afterJitDay,
		nominalSavedPerDay, jitteredSavedPerDay, nominalReduction*100,
	)

	assertNear := func(label string, got, want, tol float64) {
		t.Helper()
		if math.Abs(got-want) > tol {
			t.Fatalf("%s = %.6f, want %.6f (tol %.6f)", label, got, want, tol)
		}
	}

	assertNear("before nominal polls/s", beforeNomSec, 36.0, 1e-9)
	assertNear("before nominal polls/day", beforeNomDay, 3_110_400.0, 1e-6)
	assertNear("before jittered polls/s", beforeJitSec, 36.0/1.05, 1e-9)
	assertNear("before jittered polls/day", beforeJitDay, 3_110_400.0/1.05, 1e-3)

	assertNear("after nominal polls/s", afterNomSec, 13.5, 1e-9)
	assertNear("after nominal polls/day", afterNomDay, 1_166_400.0, 1e-6)
	assertNear("after jittered polls/s", afterJitSec, 13.5/1.05, 1e-9)
	assertNear("after jittered polls/day", afterJitDay, 1_166_400.0/1.05, 1e-3)

	assertNear("nominal reduction fraction", nominalReduction, 0.625, 1e-9)
	assertNear("jittered reduction fraction", jitteredReduction, 0.625, 1e-9)
	assertNear("nominal saved polls/day", nominalSavedPerDay, 1_944_000.0, 1e-6)
	assertNear("jittered saved polls/day", jitteredSavedPerDay, 1_944_000.0/1.05, 1e-3)
}

func assertQueueConfigsEqual(t *testing.T, got, want map[string]river.QueueConfig) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("queue count = %d (%v), want %d (%v)", len(got), got, len(want), want)
	}
	for name, wantCfg := range want {
		gotCfg, ok := got[name]
		if !ok {
			t.Fatalf("missing queue %q in %v", name, got)
		}
		if gotCfg != wantCfg {
			t.Fatalf("queue %q config = %+v, want %+v", name, gotCfg, wantCfg)
		}
	}
}
