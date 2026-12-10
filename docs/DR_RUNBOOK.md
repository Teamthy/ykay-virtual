# YK-Virtual — Backup & Disaster Recovery Runbook (G3.4)

**Owner:** engineering on-call (primary), founder (escalation).
**Targets (from docs/PRODUCTION_DEPLOY.md):** RPO ≤ 24h (backup every 24h; tighten to ≤6h for pilot), RTO ≈ 10–30 min (restore + migrate + deploy).
**Alerting:** `YK-VirtualBackupStale` (page) and `YK-VirtualDrillOverdue` (ticket) fire automatically — see deploy/prometheus/alerts.yml.

## 1. Routine backups

The compose `backup` service dumps the database every `BACKUP_INTERVAL_HOURS` (default 24h) into `./backups` with `BACKUP_RETENTION_DAYS` (default 14) retention, and writes a success/failure heartbeat to `./metrics-textfile`. Manual backup anywhere:

```bash
DATABASE_URL=postgres://... BACKUP_METRICS_DIR=./metrics-textfile bash scripts/backup.sh
```

Safety properties of both the compose service and `scripts/backup.sh`:

- a dump is written as `*.partial`, verified with `pg_restore --list`, and only then renamed to `yk-virtual-<ts>.dump` — a file with the final name is always a verified archive; a failed run deletes its partial file;
- pruning runs **only after a verified successful backup**, and the newest `BACKUP_KEEP_MIN` (default 7) dumps are never pruned regardless of age — a run of failures can no longer age out every good dump;
- a failed run writes `ykv_backup_failure.prom` (alert `YK-VirtualBackupFailed`, page); `YK-VirtualBackupStale` also fires when the success heartbeat is missing altogether (`absent()`), e.g. the backup never ran.

Alerts reach a human only if Alertmanager has a receiver: set at least one of `ALERT_WEBHOOK_URL` / `ALERT_SLACK_WEBHOOK_URL` / `ALERT_EMAIL_TO` in `.env.production` (docs/ENV_VARS.md §1.9). With none set, alerts are only visible at `127.0.0.1:9093`.

Off-site: copy `./backups` to a second region/store (S3 lifecycle, rclone, …) — local disk is not a backup.

## 2. The weekly restore drill (required)

An untested backup is not a backup. Every week (or after any schema/backup-tooling change):

```bash
make drill            # picks the newest backup, restores + verifies, drops scratch
# or manually:
bash scripts/dr-drill.sh --deep
```

What the drill proves:

- the newest dump is fresher than `BACKUP_MAX_AGE_HOURS` (26h),
- `pg_restore` succeeds into a scratch database on the same server (the
  drill accepts `postgres://` and `postgresql://` URLs, and before restoring
  it asserts via `current_database()` that the scratch connection is the
  scratch database and not the source — it aborts otherwise),
- **every** public table's row count matches the source,
- `--deep` adds md5 checksums of `users, tutor_profiles, student_profiles, orders, payments, escrow_holds`,
- migration head (`schema_migrations`) matches the source.

Pass → the drill writes `ykv_dr_drill.prom` (keeps `YK-VirtualDrillOverdue` quiet). Fail → it exits 1 and the scratch DB is dropped automatically; use `--keep` to inspect.

**Drill log:** record date, dump used, result and any follow-ups in the ops journal. A failed drill is a page-worthy event: treat as “we have no backups”.

## 3. Restore procedure (real incident)

1. Stop write traffic (scale API to 0 or maintenance mode on the proxy).
2. Restore the newest good dump into a scratch DB first (`dr-drill.sh --dump … --keep`) to confirm it is intact.
3. Restore into production — the target must be named explicitly (2nd
   argument or `RESTORE_DATABASE_URL`); the script never reads
   `.env.production` and never defaults to `DATABASE_URL`:
   ```bash
   bash scripts/restore.sh backups/yk-virtual-<ts>.dump "postgres://…/ykvirtual"
   # or: make restore DUMP=backups/yk-virtual-<ts>.dump TARGET="postgres://…/ykvirtual"
   ```
   What it does, in order (nothing is modified before the last step):
   1. validates the dump (`pg_restore --list`);
   2. asks you to **type the target database name** (as reported by the
      server). For automation use `CONFIRM=<dbname>` (must match) or `--yes`;
   3. takes a **safety dump of the target** to
      `backups/pre-restore-<db>-<ts>.dump` and prints the path
      (`RESTORE_SAFETY_DIR` overrides the directory; `--no-safety-dump` skips
      it when the target is already unreadable);
   4. renders the whole archive to SQL (this reads every data block, so a
      truncated/corrupt dump is rejected here);
   5. applies `DROP SCHEMA public` + the restore in **one transaction** — any
      error rolls back and the database keeps its previous contents.

   To undo a restore, restore the printed `pre-restore-…dump` the same way.
   The SQL rendering needs free disk roughly equal to the uncompressed
   database size in the safety directory.
4. Run migrations (`make migrate`) if the dump predates newer ones — the drill checks migration-head parity.
5. Health-check (`/health/ready`), spot-check key screens, re-enable traffic.
6. Post-incident: verify the backup service resumes, write up the incident, and re-run the drill.

**RTO clock starts at detection; target ≤30 min including verification.**

## 4. Backup failure response (`YK-VirtualBackupStale`)

1. Check the backup service logs: `docker compose -f docker-compose.prod.yml logs backup`.
2. Common causes: disk full (`df -h` on the backups volume), DB down, credentials changed.
3. Fix, then run a manual backup and a drill in the same sitting.
4. If a restore is ever needed while backups are stale, **stop deployments and DB writes** and page the engineering owner — data loss risk.

## 5. Provider outage / rollback runbooks (companion)

- **Deploy rollback:** `scripts/deploy.sh` is idempotent; to roll back, redeploy the previous image tag (`docker compose -f docker-compose.prod.yml up -d --no-build` with the prior image, or re-run the CI deploy for the last good commit). Migrations are forward-only by policy — see PRODUCTION_DEPLOY.md.
- **Redis outage:** API degrades to in-memory cache; the worker drops to cron-only mode (logged at boot). Payout/reminder jobs queue in Postgres outbox where implemented — verify each handler's idempotency contract before re-running.
- **Payment provider outage:** webhooks are verified and queued (`process_payment_webhook_async`); Paystack/Flutterwave retry their webhooks — never clear a dead-lettered webhook job without reconciling the order/ledger first.
