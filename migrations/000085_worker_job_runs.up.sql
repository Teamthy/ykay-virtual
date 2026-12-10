-- 000085_worker_job_runs — durable schedule state for the worker's periodic
-- jobs. The worker used in-process tickers (time.NewTicker(24h / 7d)) that
-- start counting at process start, so every deploy/restart reset the clock and
-- the weekly/daily jobs (tutor payouts, Plus weekly reports, parent digests,
-- ranking recompute, audit archive) effectively never ran.
--
-- One row per job name. A worker claims a due job with a single atomic
-- statement (UPDATE … WHERE the job is due AND not locked), which row-locks
-- the job so two workers can never both claim the same run; locked_until is a
-- lease so a crashed worker cannot block the job forever.
CREATE TABLE IF NOT EXISTS worker_job_runs (
    job_name        VARCHAR(100) PRIMARY KEY,
    last_run_at     TIMESTAMPTZ,            -- last SUCCESSFUL run (drives "is it due?")
    last_started_at TIMESTAMPTZ,
    last_error      TEXT,
    locked_until    TIMESTAMPTZ,            -- lease held by the running worker
    locked_by       VARCHAR(100),
    run_count       BIGINT NOT NULL DEFAULT 0,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
