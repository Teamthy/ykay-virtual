package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"ykay-virtual/internal/telemetry"
)

// Durable job queue (G3.1, remediation plan).
//
// Production: Redis-backed — jobs are LPUSHed to ykvirtual:jobs:ready and moved
// atomically (BRPOPLPUSH) to ykvirtual:jobs:processing while a handler runs.
// Failures are retried with exponential backoff up to MaxAttempts, then moved
// to ykvirtual:jobs:dead (the dead-letter list) for operator inspection/replay.
// Dev/tests: an in-memory queue with identical semantics.
//
// Handlers MUST be idempotent: delivery is at-least-once (a crash between
// handler success and LREM, or a handler that outlives the visibility
// timeout, redelivers the job).

// Redis keys (under the queue prefix, default "ykvirtual:jobs"):
//
//	:ready                 LIST  jobs waiting for a worker
//	:processing            LIST  jobs a worker has claimed
//	:processing:claimed_at HASH  raw job → claim time (visibility timeout)
//	:delayed               ZSET  retries / scheduled jobs, score = run-at unix
//	:dead                  LIST  dead-letter
const (
	DefaultMaxAttempts = 5

	// Metrics backend labels (internal/telemetry).
	backendRedis  = "redis"
	backendMemory = "memory"
)

// Handler processes one job. Return nil on success; any error triggers retry
// (with backoff) until the job's attempts are exhausted.
type Handler func(ctx context.Context, job Job) error

// Queue is the enqueue-side contract used by services.
type Queue interface {
	Enqueue(ctx context.Context, jobType JobType, payload any) (string, error)
	EnqueueIn(ctx context.Context, delay time.Duration, jobType JobType, payload any) (string, error)
}

// backoff returns the delay before attempt n (1-based) is retried.
func backoff(attempt int) time.Duration {
	d := time.Duration(1<<uint(attempt)) * time.Second // 2s, 4s, 8s, 16s…
	if d > 5*time.Minute {
		d = 5 * time.Minute
	}
	return d
}

func marshalJob(job Job) []byte {
	b, _ := json.Marshal(job)
	return b
}

func newJob(jobType JobType, payload any) (Job, error) {
	var raw []byte
	var err error
	if payload != nil {
		raw, err = json.Marshal(payload)
		if err != nil {
			return Job{}, fmt.Errorf("marshal payload: %w", err)
		}
	}
	return Job{ID: uuid.NewString(), Type: jobType, Payload: raw, MaxAttempts: DefaultMaxAttempts}, nil
}

// ---------------------------------------------------------------- Redis ----

// DefaultVisibilityTimeout — how long a job may sit in the processing list
// before it is presumed orphaned (its worker crashed / was killed) and is
// put back on the ready list. Must comfortably exceed the slowest handler.
const DefaultVisibilityTimeout = 10 * time.Minute

type RedisQueue struct {
	client   *redis.Client
	handlers map[JobType]Handler
	mu       sync.RWMutex

	// Key names (overridable so tests can run isolated on a shared Redis).
	keyReady, keyProcessing, keyProcessingAt, keyDelayed, keyDead string

	// VisibilityTimeout — see DefaultVisibilityTimeout.
	VisibilityTimeout time.Duration
	// reapEvery — how often the processing list is scanned for orphans.
	reapEvery time.Duration

	inflight sync.WaitGroup // handlers currently running
	loops    sync.WaitGroup // Run / promote / reap goroutines
}

func NewRedisQueue(client *redis.Client) *RedisQueue {
	return NewRedisQueueWithPrefix(client, "ykvirtual:jobs")
}

// NewRedisQueueWithPrefix builds a queue whose keys live under prefix
// (production uses "ykvirtual:jobs"; tests use a unique prefix).
func NewRedisQueueWithPrefix(client *redis.Client, prefix string) *RedisQueue {
	return &RedisQueue{
		client:            client,
		handlers:          map[JobType]Handler{},
		keyReady:          prefix + ":ready",
		keyProcessing:     prefix + ":processing",
		keyProcessingAt:   prefix + ":processing:claimed_at", // HASH raw job → unix seconds
		keyDelayed:        prefix + ":delayed",
		keyDead:           prefix + ":dead",
		VisibilityTimeout: DefaultVisibilityTimeout,
		reapEvery:         30 * time.Second,
	}
}

func (q *RedisQueue) Register(jobType JobType, h Handler) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.handlers[jobType] = h
}

func (q *RedisQueue) Enqueue(ctx context.Context, jobType JobType, payload any) (string, error) {
	job, err := newJob(jobType, payload)
	if err != nil {
		return "", err
	}
	if err := q.client.LPush(ctx, q.keyReady, marshalJob(job)).Err(); err != nil {
		return "", fmt.Errorf("enqueue %s: %w", jobType, err)
	}
	telemetry.JobEnqueued(string(jobType), backendRedis)
	q.refreshDepth(ctx)
	return job.ID, nil
}

func (q *RedisQueue) EnqueueIn(ctx context.Context, delay time.Duration, jobType JobType, payload any) (string, error) {
	job, err := newJob(jobType, payload)
	if err != nil {
		return "", err
	}
	score := float64(time.Now().Add(delay).Unix())
	if err := q.client.ZAdd(ctx, q.keyDelayed, redis.Z{Score: score, Member: marshalJob(job)}).Err(); err != nil {
		return "", fmt.Errorf("enqueue delayed %s: %w", jobType, err)
	}
	telemetry.JobEnqueued(string(jobType), backendRedis)
	q.refreshDepth(ctx)
	return job.ID, nil
}

// refreshDepth mirrors the four queue states into Prometheus gauges so
// backlog/dead-letter alerts can fire (G3.3). All calls are O(1) Redis ops.
func (q *RedisQueue) refreshDepth(ctx context.Context) {
	if ready, err := q.client.LLen(ctx, q.keyReady).Result(); err == nil {
		telemetry.SetQueueDepth(backendRedis, "ready", float64(ready))
	}
	if processing, err := q.client.LLen(ctx, q.keyProcessing).Result(); err == nil {
		telemetry.SetQueueDepth(backendRedis, "processing", float64(processing))
	}
	if delayed, err := q.client.ZCard(ctx, q.keyDelayed).Result(); err == nil {
		telemetry.SetQueueDepth(backendRedis, "delayed", float64(delayed))
	}
	if dead, err := q.client.LLen(ctx, q.keyDead).Result(); err == nil {
		telemetry.SetQueueDepth(backendRedis, "dead", float64(dead))
	}
}

// promoteScript — move ONE due member from the delayed ZSET to the ready
// list, but only if THIS caller is the one that removed it. Two workers both
// see the member in ZRANGEBYSCORE; without the ZREM==1 check both LPUSHed it
// and the job ran twice.
var promoteScript = redis.NewScript(`
if redis.call('ZREM', KEYS[1], ARGV[1]) == 1 then
	redis.call('LPUSH', KEYS[2], ARGV[1])
	return 1
end
return 0`)

// requeueScript — move an orphaned job from processing back to ready, only
// if this caller removed it from processing (so two reapers never duplicate).
var requeueScript = redis.NewScript(`
if redis.call('LREM', KEYS[1], 1, ARGV[1]) == 1 then
	redis.call('LPUSH', KEYS[2], ARGV[1])
	redis.call('HDEL', KEYS[3], ARGV[1])
	return 1
end
redis.call('HDEL', KEYS[3], ARGV[1])
return 0`)

// Run consumes jobs until ctx is cancelled. Call in a goroutine per worker.
//
// Shutdown contract (M2): cancelling ctx only stops the loop from TAKING new
// jobs. A handler that is already running keeps a context that is NOT
// cancelled by the shutdown signal, so it can finish and acknowledge; call
// Wait(timeout) after cancelling to give it time. Anything still unfinished
// when the process exits stays in the processing list and is re-queued by
// the next worker's reaper after VisibilityTimeout.
func (q *RedisQueue) Run(ctx context.Context) {
	q.loops.Add(3)
	// promote due delayed jobs every second
	go func() { defer q.loops.Done(); q.promoteLoop(ctx) }()
	// re-queue jobs orphaned in the processing list (at boot + periodically)
	go func() { defer q.loops.Done(); q.reapLoop(ctx) }()
	defer q.loops.Done()

	// Handlers and acknowledgements outlive the stop signal.
	workCtx := context.WithoutCancel(ctx)
	for {
		if ctx.Err() != nil {
			return
		}
		raw, err := q.client.BRPopLPush(ctx, q.keyReady, q.keyProcessing, 2*time.Second).Result()
		if err != nil {
			if errors.Is(err, redis.Nil) || ctx.Err() != nil {
				continue
			}
			slog.Error("worker: BRPOPLPUSH error", "error", err)
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
			continue
		}
		// Stamp the claim time so the reaper can tell a slow job from an
		// orphan. (If we crash right here the reaper stamps it itself on
		// first sight and re-queues it one VisibilityTimeout later.)
		q.client.HSet(workCtx, q.keyProcessingAt, raw, time.Now().Unix())
		q.inflight.Add(1)
		q.process(workCtx, raw)
		q.inflight.Done()
	}
}

// Wait blocks until the consumer loop has stopped and every in-flight handler
// has finished, or until timeout. Call after cancelling Run's context.
// Returns false on timeout (the unfinished job is recovered by the reaper).
func (q *RedisQueue) Wait(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		q.loops.Wait()
		q.inflight.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

func (q *RedisQueue) promoteLoop(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			q.promoteDue(ctx)
		}
	}
}

// promoteDue moves every due delayed job to the ready list (each exactly
// once across all workers). Returns how many THIS worker promoted.
func (q *RedisQueue) promoteDue(ctx context.Context) int {
	now := fmt.Sprintf("%d", time.Now().Unix())
	members, err := q.client.ZRangeByScore(ctx, q.keyDelayed, &redis.ZRangeBy{Min: "-inf", Max: now}).Result()
	if err != nil || len(members) == 0 {
		return 0
	}
	promoted := 0
	for _, m := range members {
		n, err := promoteScript.Run(ctx, q.client, []string{q.keyDelayed, q.keyReady}, m).Int()
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("worker: promote delayed job failed (will retry next tick)", "error", err)
			}
			continue
		}
		promoted += n // 0 ⇒ another worker promoted it first
	}
	q.refreshDepth(ctx)
	return promoted
}

func (q *RedisQueue) reapLoop(ctx context.Context) {
	q.RequeueStale(ctx) // boot: recover what a previous process left behind
	every := q.reapEvery
	if every <= 0 {
		every = 30 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			q.RequeueStale(ctx)
		}
	}
}

// RequeueStale — M2: nothing ever re-queued the processing list, so a job
// whose worker crashed, was OOM-killed or was redeployed mid-handler was
// lost forever (stuck in processing). Every entry claimed more than
// VisibilityTimeout ago is moved back to ready. Entries with no claim stamp
// (claimed by an older binary, or a crash between pop and stamp) are stamped
// now and recovered one timeout later. Returns the number re-queued.
func (q *RedisQueue) RequeueStale(ctx context.Context) int {
	raws, err := q.client.LRange(ctx, q.keyProcessing, 0, -1).Result()
	if err != nil || len(raws) == 0 {
		return 0
	}
	timeout := q.VisibilityTimeout
	if timeout <= 0 {
		timeout = DefaultVisibilityTimeout
	}
	now := time.Now().Unix()
	requeued := 0
	for _, raw := range raws {
		claimedAt, err := q.client.HGet(ctx, q.keyProcessingAt, raw).Int64()
		if errors.Is(err, redis.Nil) {
			q.client.HSetNX(ctx, q.keyProcessingAt, raw, now)
			continue
		}
		if err != nil || now-claimedAt < int64(timeout/time.Second) {
			continue
		}
		n, err := requeueScript.Run(ctx, q.client,
			[]string{q.keyProcessing, q.keyReady, q.keyProcessingAt}, raw).Int()
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("worker: requeue stale job failed", "error", err)
			}
			continue
		}
		if n == 1 {
			requeued++
			slog.Warn("worker: re-queued job orphaned in processing", "claimed_at", claimedAt)
		}
	}
	if requeued > 0 {
		telemetry.JobRetried("orphaned", backendRedis)
		q.refreshDepth(ctx)
	}
	return requeued
}

// ack removes a finished job from the processing list.
func (q *RedisQueue) ack(ctx context.Context, raw string) {
	pipe := q.client.TxPipeline()
	pipe.LRem(ctx, q.keyProcessing, 1, raw)
	pipe.HDel(ctx, q.keyProcessingAt, raw)
	if _, err := pipe.Exec(ctx); err != nil {
		// Still in processing ⇒ redelivered after the visibility timeout
		// (handlers are idempotent; delivery is at-least-once).
		slog.Error("worker: ack failed — job will be redelivered", "error", err)
	}
}

// moveOutScript — write the job's next home, THEN remove it from processing.
// KEYS: processing, claimed_at hash, destination. ARGV: raw (as claimed),
// next (payload to store), kind ("dead" | "delayed"), score (delayed only).
// A Lua script (not MULTI/EXEC): redis.call raises on a failed write and
// aborts the script BEFORE the LREM, whereas a MULTI keeps executing the
// remaining commands after a command error.
var moveOutScript = redis.NewScript(`
if ARGV[3] == 'dead' then
	redis.call('LPUSH', KEYS[3], ARGV[2])
else
	redis.call('ZADD', KEYS[3], ARGV[4], ARGV[2])
end
redis.call('LREM', KEYS[1], 1, ARGV[1])
redis.call('HDEL', KEYS[2], ARGV[1])
return 1`)

// moveToDead / moveToDelayed hand a job to its next home (the dead-letter
// list or the delayed retry set) and remove it from processing atomically.
// M2: these writes used to be fire-and-forget followed by an unconditional
// LREM, so a Redis hiccup on the ZADD/LPUSH silently deleted the job. Now the
// job only leaves processing if its next home was written; on failure it
// stays in processing and the reaper redelivers it.
func (q *RedisQueue) moveToDead(ctx context.Context, raw, next string) bool {
	return q.moveOut(ctx, raw, next, "dead", q.keyDead, 0)
}

func (q *RedisQueue) moveToDelayed(ctx context.Context, raw, next string, runAt time.Time) bool {
	return q.moveOut(ctx, raw, next, "delayed", q.keyDelayed, runAt.Unix())
}

func (q *RedisQueue) moveOut(ctx context.Context, raw, next, kind, destKey string, score int64) bool {
	err := moveOutScript.Run(ctx, q.client,
		[]string{q.keyProcessing, q.keyProcessingAt, destKey}, raw, next, kind, score).Err()
	if err != nil {
		slog.Error("worker: could not persist job outcome — left in processing for redelivery", "error", err)
		return false
	}
	return true
}

func (q *RedisQueue) process(ctx context.Context, raw string) {
	defer q.refreshDepth(ctx)

	var job Job
	if err := json.Unmarshal([]byte(raw), &job); err != nil {
		slog.Warn("worker: malformed job dropped", "error", err)
		telemetry.JobDropped("malformed", backendRedis)
		q.moveToDead(ctx, raw, raw)
		return
	}

	q.mu.RLock()
	handler, ok := q.handlers[job.Type]
	q.mu.RUnlock()
	if !ok {
		slog.Warn("worker: no handler for job — dead-lettered", "type", string(job.Type))
		telemetry.JobDropped(string(job.Type), backendRedis)
		q.moveToDead(ctx, raw, raw)
		return
	}

	job.Attempts++
	if err := handler(ctx, job); err != nil {
		if job.MaxAttempts == 0 {
			job.MaxAttempts = DefaultMaxAttempts
		}
		job.LastError = err.Error()
		if job.Attempts >= job.MaxAttempts {
			dead := marshalJob(job)
			if q.moveToDead(ctx, raw, string(dead)) {
				telemetry.JobDeadLettered(string(job.Type), backendRedis)
				slog.Error("worker: job dead-lettered", "job_id", job.ID, "type", string(job.Type), "attempts", job.Attempts, "error", err)
			}
			return
		}
		delay := backoff(job.Attempts)
		retry := marshalJob(job)
		if q.moveToDelayed(ctx, raw, string(retry), time.Now().Add(delay)) {
			telemetry.JobRetried(string(job.Type), backendRedis)
			slog.Warn("worker: job retry", "job_id", job.ID, "type", string(job.Type), "attempt", job.Attempts, "retry_in", delay.String(), "error", err)
		}
		return
	}
	q.ack(ctx, raw)
	telemetry.JobCompleted(string(job.Type), backendRedis)
}

// DeadLetters returns up to n dead jobs (operator inspection).
func (q *RedisQueue) DeadLetters(ctx context.Context, n int64) ([]Job, error) {
	raws, err := q.client.LRange(ctx, q.keyDead, 0, n-1).Result()
	if err != nil {
		return nil, err
	}
	out := make([]Job, 0, len(raws))
	for _, r := range raws {
		var j Job
		if json.Unmarshal([]byte(r), &j) == nil {
			out = append(out, j)
		}
	}
	return out, nil
}

// ------------------------------------------------------------- In-memory ----

// MemoryQueue — dev/test implementation with the same retry/DLQ semantics.
type MemoryQueue struct {
	mu        sync.Mutex
	handlers  map[JobType]Handler
	dead      []Job
	wg        sync.WaitGroup
	backoffFn func(int) time.Duration

	// Depth tracking (mirrors Redis list sizes) for queue gauges.
	ready, processing, delayed, deadN int
}

func NewMemoryQueue() *MemoryQueue {
	return &MemoryQueue{handlers: map[JobType]Handler{}, backoffFn: backoff}
}

func (q *MemoryQueue) refreshDepth() {
	telemetry.SetQueueDepth(backendMemory, "ready", float64(q.ready))
	telemetry.SetQueueDepth(backendMemory, "processing", float64(q.processing))
	telemetry.SetQueueDepth(backendMemory, "delayed", float64(q.delayed))
	telemetry.SetQueueDepth(backendMemory, "dead", float64(q.deadN))
}

func (q *MemoryQueue) Register(jobType JobType, h Handler) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.handlers[jobType] = h
}

func (q *MemoryQueue) Enqueue(ctx context.Context, jobType JobType, payload any) (string, error) {
	return q.EnqueueIn(ctx, 0, jobType, payload)
}

func (q *MemoryQueue) EnqueueIn(ctx context.Context, delay time.Duration, jobType JobType, payload any) (string, error) {
	job, err := newJob(jobType, payload)
	if err != nil {
		return "", err
	}
	telemetry.JobEnqueued(string(jobType), backendMemory)
	q.mu.Lock()
	if delay > 0 {
		q.delayed++
	} else {
		q.ready++
	}
	q.mu.Unlock()
	q.refreshDepth()
	q.wg.Add(1)
	go func() {
		defer q.wg.Done()
		if delay > 0 {
			select {
			case <-ctx.Done():
				q.mu.Lock()
				q.delayed--
				q.mu.Unlock()
				q.refreshDepth()
				return
			case <-time.After(delay):
			}
		}
		q.run(ctx, job, delay > 0)
	}()
	return job.ID, nil
}

func (q *MemoryQueue) run(ctx context.Context, job Job, wasDelayed bool) {
	q.mu.Lock()
	if wasDelayed {
		q.delayed--
	} else {
		q.ready--
	}
	q.processing++
	q.mu.Unlock()
	q.refreshDepth()

	defer func() {
		q.mu.Lock()
		q.processing--
		q.mu.Unlock()
		q.refreshDepth()
	}()

	q.mu.Lock()
	handler, ok := q.handlers[job.Type]
	q.mu.Unlock()
	if !ok {
		q.mu.Lock()
		q.dead = append(q.dead, job)
		q.deadN++
		q.mu.Unlock()
		q.refreshDepth()
		telemetry.JobDropped(string(job.Type), backendMemory)
		return
	}
	for {
		job.Attempts++
		err := handler(ctx, job)
		if err == nil {
			telemetry.JobCompleted(string(job.Type), backendMemory)
			return
		}
		job.LastError = err.Error()
		if job.Attempts >= job.MaxAttempts {
			q.mu.Lock()
			q.dead = append(q.dead, job)
			q.deadN++
			q.mu.Unlock()
			q.refreshDepth()
			telemetry.JobDeadLettered(string(job.Type), backendMemory)
			return
		}
		// The job stays in-flight (processing) across the backoff sleep,
		// mirroring the Redis model where it is re-promoted from delayed.
		telemetry.JobRetried(string(job.Type), backendMemory)
		select {
		case <-ctx.Done():
			return
		case <-time.After(q.backoffFn(job.Attempts)):
		}
	}
}

// Wait blocks until all in-flight jobs settle (tests).
func (q *MemoryQueue) Wait() { q.wg.Wait() }

// DeadLetters returns dead jobs (tests/inspection).
func (q *MemoryQueue) DeadLetters() []Job {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]Job, len(q.dead))
	copy(out, q.dead)
	return out
}
