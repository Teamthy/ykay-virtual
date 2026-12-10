#!/usr/bin/env bash
# YK-Virtual — database backup (custom-format pg_dump) with retention.
# Usage:  bash scripts/backup.sh [target-dir]   (default ./backups)
# Restore: bash scripts/restore.sh <dumpfile> <target-url>
#
# Observability (G3.3): when BACKUP_METRICS_DIR is set, this script writes
# Prometheus textfile metrics there (scraped by node-exporter):
#   ykv_backup.prom       ← success heartbeat + size in bytes
#   ykv_backup_failure.prom ← failure heartbeat (deleted on success)
# YK-VirtualBackupStale / YK-VirtualBackupFailed in deploy/prometheus/alerts.yml
# fire on a stale/absent heartbeat and on a failed run respectively.
# Retention: BACKUP_RETENTION_DAYS (default 14), but the newest BACKUP_KEEP_MIN
# (default 7) dumps are never pruned.
set -euo pipefail

cd "$(cd "$(dirname "$0")/.." && pwd)"
if [ -f .env.production ]; then
  set -a; source .env.production; set +a
fi

DIR="${1:-backups}"
mkdir -p "$DIR"
TS=$(date -u +%Y%m%dT%H%M%SZ)
OUT="$DIR/yk-virtual-$TS.dump"

: "${DATABASE_URL:?set DATABASE_URL (postgres://user:pass@host:5432/db)}"

# The dump is written under a temporary name and only renamed to
# yk-virtual-<ts>.dump once verified, so a file with the final name is always
# a good dump (dr-drill.sh picks the newest yk-virtual-*.dump).
TMP="$OUT.partial"

fail_metric() {
  rm -f "$TMP" # never leave a truncated dump behind
  if [ -n "${BACKUP_METRICS_DIR:-}" ]; then
    mkdir -p "$BACKUP_METRICS_DIR"
    # Must end in .prom: node-exporter's textfile collector ignores other
    # extensions (the old ykv_backup.prom.fail was never scraped).
    printf "ykv_backup_last_failure_timestamp %s\n" "$(date +%s)" > "$BACKUP_METRICS_DIR/ykv_backup_failure.prom"
  fi
}
trap fail_metric ERR

# Do not echo DATABASE_URL: it contains the password and this output lands in
# cron mail / CI logs.
echo "== Dumping database → $OUT =="
pg_dump "$DATABASE_URL" -Fc -f "$TMP"

# Data-loss guard: verify the archive is structurally readable BEFORE calling
# the backup a success. A truncated/corrupt dump fails the TOC parse here,
# trips `trap fail_metric ERR` and raises YK-VirtualBackupFailed — a backup
# nobody can restore is not a backup.
echo "== Verifying archive integrity (pg_restore TOC) =="
pg_restore --list "$TMP" >/dev/null
mv "$TMP" "$OUT"

# Prune ONLY after a verified success (set -e guarantees we never get here
# after a failure), and always keep the newest BACKUP_KEEP_MIN dumps no matter
# how old they are.
RETENTION_DAYS="${BACKUP_RETENTION_DAYS:-14}"
KEEP_MIN="${BACKUP_KEEP_MIN:-7}"
echo "== Pruning dumps older than $RETENTION_DAYS days (always keeping the newest $KEEP_MIN) =="
ls -1t "$DIR"/yk-virtual-*.dump | tail -n +"$((KEEP_MIN + 1))" | while read -r old; do
  if [ -n "$(find "$old" -mtime +"$RETENTION_DAYS")" ]; then
    rm -f "$old"
    echo "   pruned $old"
  fi
done

if [ -n "${BACKUP_METRICS_DIR:-}" ]; then
  mkdir -p "$BACKUP_METRICS_DIR"
  printf "ykv_backup_last_success_timestamp %s\nykv_backup_size_bytes %s\n" \
    "$(date +%s)" "$(stat -c%s "$OUT" 2>/dev/null || stat -f%z "$OUT")" > "$BACKUP_METRICS_DIR/ykv_backup.prom"
  rm -f "$BACKUP_METRICS_DIR/ykv_backup_failure.prom" "$BACKUP_METRICS_DIR/ykv_backup.prom.fail"
  echo "== Heartbeat written to $BACKUP_METRICS_DIR =="
fi

ls -lh "$OUT"
echo "✅ Backup complete: $OUT"
