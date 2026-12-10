#!/usr/bin/env bash
# YK-Virtual — restore a custom-format backup into a database.
#
# Usage:  bash scripts/restore.sh [--yes] [--no-safety-dump] <dumpfile> <target-url>
#         RESTORE_DATABASE_URL=<target-url> bash scripts/restore.sh [--yes] <dumpfile>
#
#   <target-url>        postgres:// or postgresql:// URL of the database to
#                       REPLACE. Required — as the 2nd argument or
#                       RESTORE_DATABASE_URL. This script deliberately does
#                       NOT read .env.production and NEVER falls back to
#                       DATABASE_URL: a restore must name its target.
#   --yes | -y          skip the typed confirmation (automation / drills).
#   CONFIRM=<dbname>    non-interactive confirmation; must equal the target's
#                       real database name (safer than --yes in scripts).
#   --no-safety-dump    skip the pre-restore pg_dump of the target (only for a
#                       target that is already unreadable/empty).
#   RESTORE_SAFETY_DIR  where the pre-restore safety dump is written
#                       (default ./backups).
#
# ⚠️ This REPLACES the target's `public` schema. Order of operations — every
# step before 5 leaves the target untouched:
#   1. validate the dump (TOC parse);
#   2. resolve the target's real database name (SELECT current_database());
#   3. typed confirmation of that name;
#   4. safety pg_dump of the target (path printed), then render the dump to
#      SQL — which reads EVERY data block, so a truncated/corrupt archive is
#      rejected here;
#   5. apply it in ONE transaction (drop schema + restore). Any error rolls
#      the whole thing back: the target keeps its previous contents instead
#      of being left with an empty schema.
set -euo pipefail

YES=0
SAFETY=1
ARGS=()
while [ $# -gt 0 ]; do
  case "$1" in
    --yes|-y) YES=1 ;;
    --no-safety-dump) SAFETY=0 ;;
    -h|--help) sed -n '2,31p' "$0"; exit 0 ;;
    -*) echo "unknown flag: $1" >&2; exit 2 ;;
    *) ARGS+=("$1") ;;
  esac
  shift
done

USAGE="usage: restore.sh [--yes] [--no-safety-dump] <dumpfile> <target-url>   (or set RESTORE_DATABASE_URL)"
DUMP="${ARGS[0]:-}"
[ -n "$DUMP" ] || { echo "$USAGE" >&2; exit 2; }
DBURL="${ARGS[1]:-${RESTORE_DATABASE_URL:-}}"
if [ -z "$DBURL" ]; then
  echo "✗ no restore target given." >&2
  echo "  Pass it explicitly as the 2nd argument or RESTORE_DATABASE_URL — this script never defaults to DATABASE_URL." >&2
  echo "  $USAGE" >&2
  exit 2
fi
[ -f "$DUMP" ] || { echo "✗ dump not found: $DUMP" >&2; exit 1; }

# ── 1. Validate the dump BEFORE touching anything ──────────────────────────
echo "== Validating dump (pg_restore --list) =="
if ! pg_restore --list "$DUMP" >/dev/null; then
  echo "✗ $DUMP is not a readable custom-format archive — nothing was changed." >&2
  exit 1
fi

# ── 2. Resolve what we are really connected to ─────────────────────────────
# Ask the server rather than parsing the URL: this is the name the operator
# must type, and it is immune to URL-format surprises.
DBNAME=$(psql "$DBURL" -X -v ON_ERROR_STOP=1 -tAc "SELECT current_database()") || {
  echo "✗ cannot connect to the restore target — nothing was changed." >&2; exit 1; }
WHERE=$(psql "$DBURL" -X -tAc "SELECT current_user || '@' || COALESCE(host(inet_server_addr()), 'local-socket') || ':' || COALESCE(inet_server_port()::text, '')" 2>/dev/null || echo "?")
[ -n "$DBNAME" ] || { echo "✗ could not determine the target database name" >&2; exit 1; }

# ── 3. Confirmation ────────────────────────────────────────────────────────
echo "⚠️  About to REPLACE database '$DBNAME' ($WHERE) with $DUMP."
if [ "$YES" = "1" ]; then
  echo "   (--yes given: skipping typed confirmation)"
elif [ -n "${CONFIRM:-}" ]; then
  [ "$CONFIRM" = "$DBNAME" ] || {
    echo "✗ CONFIRM='$CONFIRM' does not match the target database name '$DBNAME' — aborted, nothing was changed." >&2
    exit 1
  }
else
  read -rp "Type the database name ($DBNAME) to continue: " typed
  [ "$typed" = "$DBNAME" ] || { echo "Aborted — nothing was changed."; exit 1; }
fi

# ── 4. Safety dump of the target + full read of the archive ────────────────
SAFETY_DIR="${RESTORE_SAFETY_DIR:-backups}"
mkdir -p "$SAFETY_DIR"
if [ "$SAFETY" = "1" ]; then
  SAFE="$SAFETY_DIR/pre-restore-$DBNAME-$(date -u +%Y%m%dT%H%M%SZ).dump"
  echo "== Safety dump of '$DBNAME' → $SAFE =="
  if ! pg_dump "$DBURL" -Fc -f "$SAFE" || ! pg_restore --list "$SAFE" >/dev/null; then
    rm -f "$SAFE"
    echo "✗ safety dump of the target failed — nothing was changed." >&2
    echo "  (Fix the cause, or pass --no-safety-dump if the target is already beyond saving.)" >&2
    exit 1
  fi
  echo "   Safety dump written: $SAFE ($(du -h "$SAFE" | cut -f1))"
  echo "   Undo this restore with: bash scripts/restore.sh \"$SAFE\" <target-url>"
else
  echo "== --no-safety-dump: NOT taking a pre-restore dump of '$DBNAME' =="
fi

# Render the archive to a plain SQL script first. Unlike --list (TOC only)
# this decompresses every table's data, so a truncated or corrupt dump fails
# HERE, while the target is still untouched. Only a fully rendered script is
# ever handed to psql (a half-written stream must never reach a transaction
# that psql would commit at EOF).
SQL=$(mktemp "$SAFETY_DIR/.restore-XXXXXX.sql")
trap 'rm -f "$SQL"' EXIT
{
  # Clean slate inside the SAME transaction as the restore: also removes
  # objects that exist in the target but not in the dump (e.g. tables from
  # migrations newer than the backup), which --clean alone would leave behind.
  echo "DROP SCHEMA IF EXISTS public CASCADE;"
  echo "CREATE SCHEMA public;"
  echo "GRANT USAGE ON SCHEMA public TO PUBLIC;"
} > "$SQL"
echo "== Reading the full archive (renders $DUMP to SQL) =="
if ! pg_restore --clean --if-exists --no-owner --no-privileges -f - "$DUMP" >> "$SQL"; then
  echo "✗ $DUMP is corrupt or truncated (pg_restore could not read it) — nothing was changed." >&2
  exit 1
fi

# ── 5. Apply atomically ────────────────────────────────────────────────────
# --single-transaction + ON_ERROR_STOP: the DROP SCHEMA above and the whole
# restore commit together or not at all.
echo "== Restoring into '$DBNAME' (single transaction) =="
if ! psql "$DBURL" -X -q -v ON_ERROR_STOP=1 --single-transaction -f "$SQL" >/dev/null; then
  echo "✗ restore FAILED and was rolled back — '$DBNAME' still has its previous contents." >&2
  [ "$SAFETY" = "1" ] && echo "  (Pre-restore safety dump kept at: $SAFE)" >&2
  exit 1
fi

echo "✅ Restore complete — '$DBNAME' now matches $DUMP."
[ "$SAFETY" = "1" ] && echo "   Previous contents saved at: $SAFE"
echo "   Run migrations (make migrate) if the backup predates newer ones."
