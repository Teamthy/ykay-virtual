package worker

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Durable periodic-job scheduler (H5).
//
// The worker used to drive its daily/weekly jobs with in-process tickers:
//
//	payoutTicker := time.NewTicker(7 * 24 * time.Hour)
//
// A ticker counts from PROCESS START, so every deploy, crash or autoscale
// restart reset the clock: a worker that is redeployed more often than once a
// week never ran the weekly jobs at all (tutor payouts, Plus weekly reports,
// parent digests), and the daily ones (ranking recompute, audit archive) ran
// only on days without a deploy.
//
// The schedule now lives in Postgres (worker_job_runs, migration 000085): one
// row per job with last_run_at. A worker polls (once a minute, and at boot)
// and runs every job whose last successful run is older than its interval —
// so a job that came due while the worker was down runs as soon as a worker
// is back. Claiming a run is a single atomic UPDATE guarded by a lease
// (locked_until), so any number of worker replicas run each job once.

// JobRunStore persists "when did job X last run" and arbitrates who runs it.
type JobRunStore interface {
	// Claim atomically claims the job for `owner` if (a) it is due — it never
	// ran, or its last successful run started at least `interval` ago — and
	// (b) nobody holds an unexpired lease on it. The lease expires after
	// `lease`, so a crashed owner cannot block the job forever.
	Claim(ctx context.Context, name string, interval, lease time.Duration, owner string) (bool, error)
	// Finish releases the claim. runErr == nil records a successful run
	// (the job becomes due again one interval after it STARTED). On failure
	// last_run_at is left untouched and the job may be retried after
	// retryAfter.
	Finish(ctx context.Context, name, owner string, runErr error, retryAfter time.Duration) error
}

// ScheduledJob — one periodic job.
type ScheduledJob struct {
	Name     string
	Interval time.Duration
	// Lease — upper bound on one run; also the run's context timeout. Pick
	// it well above the job's normal duration. Defaults to 30 minutes.
	Lease time.Duration
	Run   func(ctx context.Context) error
}

// Scheduler runs ScheduledJobs when they are due.
type Scheduler struct {
	store JobRunStore
	jobs  []ScheduledJob
	owner string
	// Poll — how often due jobs are looked for (default 1 minute).
	Poll time.Duration
	// OnRun — optional hook after each executed job (metrics).
	OnRun func(name string, ok bool)

	wg sync.WaitGroup
}

func NewScheduler(store JobRunStore) *Scheduler {
	host, _ := os.Hostname()
	return &Scheduler{
		store: store,
		owner: fmt.Sprintf("%s/%d/%s", host, os.Getpid(), uuid.NewString()[:8]),
		Poll:  time.Minute,
	}
}

// Add registers a job. Not safe to call after Start.
func (s *Scheduler) Add(job ScheduledJob) *Scheduler {
	if job.Lease <= 0 {
		job.Lease = 30 * time.Minute
	}
	s.jobs = append(s.jobs, job)
	return s
}

// Start runs every due job now (boot) and then on every poll, until ctx is
// cancelled. Non-blocking; use Wait to block until the loop has exited.
func (s *Scheduler) Start(ctx context.Context) {
	poll := s.Poll
	if poll <= 0 {
		poll = time.Minute
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.RunDue(ctx)
		t := time.NewTicker(poll)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.RunDue(ctx)
			}
		}
	}()
}

// Wait blocks until the loop started by Start has exited or timeout elapses.
func (s *Scheduler) Wait(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

// RunDue claims and runs every job that is due right now, sequentially.
// Returns the names of the jobs this call executed.
func (s *Scheduler) RunDue(ctx context.Context) []string {
	var ran []string
	for _, job := range s.jobs {
		if ctx.Err() != nil {
			return ran
		}
		claimed, err := s.store.Claim(ctx, job.Name, job.Interval, job.Lease, s.owner)
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("scheduler: claim failed", "job", job.Name, "error", err)
			}
			continue
		}
		if !claimed {
			continue // not due yet, or another worker is running it
		}
		ran = append(ran, job.Name)
		runErr := s.runOne(ctx, job)
		if s.OnRun != nil {
			s.OnRun(job.Name, runErr == nil)
		}
		// Release with a context that survives shutdown: a cancelled run
		// must still give the lease back so the next worker can retry.
		finCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		if err := s.store.Finish(finCtx, job.Name, s.owner, runErr, retryDelay(job.Interval)); err != nil {
			slog.Error("scheduler: could not record job outcome", "job", job.Name, "error", err)
		}
		cancel()
	}
	return ran
}

func (s *Scheduler) runOne(ctx context.Context, job ScheduledJob) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
		if err != nil {
			slog.Error("cron: "+job.Name, "error", err)
		}
	}()
	// Stop a little before the lease expires so two workers never overlap.
	runCtx, cancel := context.WithTimeout(ctx, job.Lease-job.Lease/10)
	defer cancel()
	return job.Run(runCtx)
}

// retryDelay — how long a FAILED job waits before it may be claimed again:
// a quarter of its interval, clamped to [1 minute, 1 hour]. Keeps a broken
// daily/weekly job retrying the same day without hammering every poll.
func retryDelay(interval time.Duration) time.Duration {
	d := interval / 4
	if d < time.Minute {
		d = time.Minute
	}
	if d > time.Hour {
		d = time.Hour
	}
	return d
}

// ------------------------------------------------------------- Postgres ----

// PgJobRunStore — worker_job_runs (migration 000085). All time comparisons
// use the DATABASE clock (NOW()), so worker hosts with skewed clocks agree.
type PgJobRunStore struct{ db *sql.DB }

func NewPgJobRunStore(db *sql.DB) *PgJobRunStore { return &PgJobRunStore{db: db} }

func (s *PgJobRunStore) Claim(ctx context.Context, name string, interval, lease time.Duration, owner string) (bool, error) {
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO worker_job_runs (job_name) VALUES ($1) ON CONFLICT (job_name) DO NOTHING`, name); err != nil {
		return false, fmt.Errorf("register job %s: %w", name, err)
	}
	// One atomic statement: the UPDATE row-locks the job row and re-checks
	// the predicate after any concurrent claimer commits, so exactly one of
	// N simultaneous workers gets RowsAffected = 1.
	res, err := s.db.ExecContext(ctx, `
		UPDATE worker_job_runs
		SET locked_until = NOW() + ($3 * INTERVAL '1 second'),
		    locked_by = $4, last_started_at = NOW(), updated_at = NOW()
		WHERE job_name = $1
		  AND (locked_until IS NULL OR locked_until <= NOW())
		  AND (last_run_at IS NULL OR last_run_at <= NOW() - ($2 * INTERVAL '1 second'))`,
		name, interval.Seconds(), lease.Seconds(), owner)
	if err != nil {
		return false, fmt.Errorf("claim job %s: %w", name, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

func (s *PgJobRunStore) Finish(ctx context.Context, name, owner string, runErr error, retryAfter time.Duration) error {
	if runErr == nil {
		_, err := s.db.ExecContext(ctx, `
			UPDATE worker_job_runs
			SET last_run_at = COALESCE(last_started_at, NOW()), locked_until = NULL, locked_by = NULL,
			    last_error = NULL, run_count = run_count + 1, updated_at = NOW()
			WHERE job_name = $1 AND locked_by = $2`, name, owner)
		return err
	}
	msg := runErr.Error()
	if len(msg) > 2000 {
		msg = msg[:2000]
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE worker_job_runs
		SET locked_until = NOW() + ($3 * INTERVAL '1 second'), locked_by = NULL,
		    last_error = $4, updated_at = NOW()
		WHERE job_name = $1 AND locked_by = $2`, name, owner, retryAfter.Seconds(), msg)
	return err
}

// --------------------------------------------------------------- Memory ----

// MemoryJobRunStore — same semantics for tests and the no-Postgres dev mode
// (state is per process, so it does not survive a restart — acceptable for
// dev; production always uses PgJobRunStore).
type MemoryJobRunStore struct {
	mu   sync.Mutex
	rows map[string]*memJobRun
	Now  func() time.Time
}

type memJobRun struct {
	lastRunAt, lastStartedAt, lockedUntil time.Time
	lockedBy                              string
	lastError                             string
	runCount                              int
}

func NewMemoryJobRunStore() *MemoryJobRunStore {
	return &MemoryJobRunStore{rows: map[string]*memJobRun{}, Now: time.Now}
}

func (s *MemoryJobRunStore) Claim(_ context.Context, name string, interval, lease time.Duration, owner string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.Now()
	r, ok := s.rows[name]
	if !ok {
		r = &memJobRun{}
		s.rows[name] = r
	}
	if !r.lockedUntil.IsZero() && r.lockedUntil.After(now) {
		return false, nil
	}
	if !r.lastRunAt.IsZero() && r.lastRunAt.After(now.Add(-interval)) {
		return false, nil
	}
	r.lockedUntil, r.lockedBy, r.lastStartedAt = now.Add(lease), owner, now
	return true, nil
}

func (s *MemoryJobRunStore) Finish(_ context.Context, name, owner string, runErr error, retryAfter time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[name]
	if !ok || r.lockedBy != owner {
		return nil
	}
	r.lockedBy = ""
	if runErr == nil {
		r.lastRunAt, r.lockedUntil, r.lastError = r.lastStartedAt, time.Time{}, ""
		r.runCount++
		return nil
	}
	r.lockedUntil, r.lastError = s.Now().Add(retryAfter), runErr.Error()
	return nil
}

// RunCount reports how many successful runs a job has had (tests).
func (s *MemoryJobRunStore) RunCount(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.rows[name]; ok {
		return r.runCount
	}
	return 0
}
