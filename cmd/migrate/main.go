package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/joho/godotenv"
	_ "github.com/lib/pq"

	"ykay-virtual/internal/config"
	"ykay-virtual/internal/logx"
	"ykay-virtual/migrations"
)

// cmd/migrate — dependency-free migration runner using lib/pq:
// applies numbered /migrations/*.up.sql in order (transactions), tracks
// applied versions in schema_migrations, rolls back via *.down.sql.
//
// Without --dir it uses the EMBEDDED migration chain (works anywhere,
// including the scratch release image). Pass --dir=migrations to run from
// a local checkout against files on disk (identical content).
//
//	Usage: go run ./cmd/migrate --cmd=up|down|status [--dir=../../migrations]
//	       go run ./cmd/migrate --cmd=down [--steps=N]            (default: 1 step)
//	       ... --cmd=down --allow-prod --confirm=<database name>  (production)

func main() {
	_ = godotenv.Load()
	cfg := config.Load()
	logx.Setup(cfg.Environment)

	cmd := flag.String("cmd", "up", "migrate command: up, down, status")
	dir := flag.String("dir", "", "migrations directory (default: embedded chain)")
	steps := flag.Int("steps", 1, "down: number of migrations to roll back (newest first)")
	allowProd := flag.Bool("allow-prod", false, "down: permit a rollback when ENVIRONMENT is production (also needs --confirm)")
	confirm := flag.String("confirm", "", "down: must equal the connected database name in production")
	flag.Parse()

	db, err := sql.Open("postgres", cfg.DatabaseURL)
	if err != nil {
		logx.Fatal("open db", "error", err)
	}
	defer db.Close()
	if err := db.Ping(); err != nil {
		logx.Fatal("ping db", "error", err, "hint", "is postgres running? (docker compose up -d postgres)")
	}

	source := "embedded"
	all := make([]migration, 0)
	if *dir == "" {
		if err := migrations.EnsureTable(db); err != nil {
			logx.Fatal("ensure schema_migrations", "error", err)
		}
		files, err := migrations.Files()
		if err != nil {
			logx.Fatal("embedded migrations", "error", err)
		}
		if err := migrations.Validate(files); err != nil {
			logx.Fatal("embedded migration chain unsafe", "error", err)
		}
		seen := map[int]*migration{}
		for _, f := range files {
			m := seen[f.Version]
			if m == nil {
				m = &migration{version: f.Version}
				seen[f.Version] = m
			}
			if f.Up {
				m.upName, m.upSQL = f.Name, f.SQL
			} else {
				m.downName, m.downSQL = f.Name, f.SQL
			}
		}
		for _, m := range seen {
			all = append(all, *m)
		}
	} else {
		source = *dir
		if err := migrations.EnsureTable(db); err != nil {
			logx.Fatal("ensure schema_migrations", "error", err)
		}
		var err error
		all, err = listMigrationsFromDisk(*dir)
		if err != nil {
			logx.Fatal("migration chain unsafe", "error", err)
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].version < all[j].version })

	switch *cmd {
	case "up":
		up(db, all, source, cfg.DatabaseURL)
	case "down":
		down(db, all, source, cfg.DatabaseURL, downOptions{
			steps: *steps, isProd: cfg.IsProduction(), allowProd: *allowProd, confirm: *confirm,
		})
	case "status":
		status(db, all, source)
	default:
		logx.Fatal("unknown cmd", "cmd", *cmd, "hint", "use up, down, status")
	}
}

type migration struct {
	version  int
	upName   string
	upSQL    string
	downName string
	downSQL  string
}

func listMigrationsFromDisk(dir string) ([]migration, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read migrations dir %s: %w", dir, err)
	}
	// Build the full file list first so duplicate versions and conflict
	// markers are detected BEFORE the per-version map silently collapses
	// them (a duplicate would otherwise be applied once and never re-checked).
	var files []migrations.File
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".sql") {
			continue
		}
		parts := strings.SplitN(name, "_", 2)
		if len(parts) != 2 {
			continue
		}
		var version int
		if _, err := fmt.Sscanf(parts[0], "%06d", &version); err != nil {
			continue
		}
		content, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", name, err)
		}
		files = append(files, migrations.File{
			Name:    name,
			Version: version,
			SQL:     string(content),
			Up:      strings.HasSuffix(name, ".up.sql"),
		})
	}
	if err := migrations.Validate(files); err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].Version != files[j].Version {
			return files[i].Version < files[j].Version
		}
		return files[i].Up && !files[j].Up
	})
	seen := map[int]migration{}
	for _, f := range files {
		m := seen[f.Version]
		m.version = f.Version
		if f.Up {
			m.upName, m.upSQL = f.Name, f.SQL
		} else {
			m.downName, m.downSQL = f.Name, f.SQL
		}
		seen[f.Version] = m
	}
	out := make([]migration, 0, len(seen))
	for _, m := range seen {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out, nil
}

func appliedVersions(db *sql.DB) map[int]bool {
	rows, err := db.Query("SELECT version FROM schema_migrations")
	if err != nil {
		logx.Fatal("query schema_migrations", "error", err)
	}
	defer rows.Close()
	out := map[int]bool{}
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			logx.Fatal("scan version", "error", err)
		}
		out[v] = true
	}
	return out
}

// openMigrationLock takes the advisory lock on its OWN database handle rather
// than on the pool the migrations run against.
//
// The lock is session-scoped, so it pins one backend connection for the whole
// run. If that connection came from the same pool as the migration
// transactions, the two would compete for slots and could deadlock when the
// pool is small. A separate handle costs one extra connection during a manual
// `cmd/migrate` run, which is a short-lived CLI and can afford it.
func openMigrationLock(ctx context.Context, dsn string) (*migrations.AdvisoryLock, func()) {
	lockDB, err := sql.Open("postgres", dsn)
	if err != nil {
		logx.Fatal("open lock db", "error", err)
	}
	lockDB.SetMaxOpenConns(1)
	lock, err := migrations.AcquireAdvisoryLock(ctx, lockDB)
	if err != nil {
		_ = lockDB.Close()
		logx.Fatal("acquire migration lock", "error", err,
			"hint", "another migrate run may be in progress, or the DB user lacks permission for pg_advisory_lock")
	}
	return lock, func() {
		if unlockErr := lock.Unlock(ctx); unlockErr != nil {
			slog.Warn("migrate: failed to release advisory lock", "error", unlockErr)
		}
		_ = lockDB.Close()
	}
}

func up(db *sql.DB, all []migration, source, dsn string) {
	// Same advisory key as migrations.ApplyUp, so a manual `cmd/migrate --cmd=up`
	// and a boot-time MIGRATE_ON_BOOT run queue behind each other rather than
	// interleaving DDL. The applied-versions read must happen inside the lock.
	ctx := context.Background()
	_, release := openMigrationLock(ctx, dsn)
	defer release()

	applied := appliedVersions(db)
	for _, m := range all {
		if applied[m.version] {
			continue
		}
		if m.upSQL == "" {
			slog.Warn("skipping migration: no up file", "version", m.version)
			continue
		}
		tx, err := db.Begin()
		if err != nil {
			logx.Fatal("begin tx", "error", err)
		}
		if _, err := tx.Exec(m.upSQL); err != nil {
			_ = tx.Rollback()
			logx.Fatal("apply migration", "name", m.upName, "error", err)
		}
		if _, err := tx.Exec("INSERT INTO schema_migrations (version, name) VALUES ($1, $2)",
			m.version, m.upName); err != nil {
			_ = tx.Rollback()
			logx.Fatal("record migration", "version", m.version, "error", err)
		}
		if err := tx.Commit(); err != nil {
			logx.Fatal("commit migration", "version", m.version, "error", err)
		}
		slog.Info("migration applied", "version", m.version, "name", m.upName, "source", source)
	}
	slog.Info("migrate up complete")
}

// selectDown picks the migrations `--cmd=down --steps=N` will roll back: the
// N most recently applied versions, newest first. It is pure (no DB access)
// so the selection is unit-tested.
//
// It refuses, rather than guesses, in every ambiguous case:
//   - steps < 1;
//   - an applied version that this binary's chain does not know (a newer
//     release migrated the DB — rolling back "our" newest would skip it);
//   - a selected version with no .down.sql (silently skipping it would roll
//     back the NEXT older migration instead, out of order).
//
// Asking for more steps than are applied is an error too: a typo such as
// --steps=100 must not quietly become "drop everything".
func selectDown(all []migration, applied map[int]bool, steps int) ([]migration, error) {
	if steps < 1 {
		return nil, fmt.Errorf("--steps must be >= 1 (got %d)", steps)
	}
	known := make(map[int]bool, len(all))
	var appliedInChain []migration
	for _, m := range all {
		known[m.version] = true
		if applied[m.version] {
			appliedInChain = append(appliedInChain, m)
		}
	}
	for v := range applied {
		if !known[v] {
			return nil, fmt.Errorf("database has applied version %06d that this migration chain does not contain; "+
				"refusing to roll back with an older/different chain", v)
		}
	}
	if len(appliedInChain) == 0 {
		return nil, nil
	}
	if steps > len(appliedInChain) {
		return nil, fmt.Errorf("--steps=%d exceeds the %d applied migration(s); refusing", steps, len(appliedInChain))
	}
	sort.Slice(appliedInChain, func(i, j int) bool { return appliedInChain[i].version > appliedInChain[j].version })
	picked := appliedInChain[:steps]
	for _, m := range picked {
		if m.downSQL == "" {
			return nil, fmt.Errorf("migration %06d has no .down.sql; cannot roll back %d step(s) in order", m.version, steps)
		}
	}
	return picked, nil
}

// guardDestructive is the production interlock for every destructive command
// (today that is only `down`; `up` and `status` are not destructive). Outside
// production it is a no-op. In production BOTH --allow-prod and
// --confirm=<current database name> are required, so a rollback cannot be
// triggered by a stray flag or against a database other than the one the
// operator believes they are connected to.
func guardDestructive(cmd string, isProd, allowProd bool, confirm, dbName string) error {
	if !isProd {
		return nil
	}
	if !allowProd {
		return fmt.Errorf("refusing --cmd=%s in production: pass --allow-prod and --confirm=%s to proceed", cmd, dbName)
	}
	if dbName == "" {
		return fmt.Errorf("refusing --cmd=%s in production: could not determine the current database name", cmd)
	}
	if confirm != dbName {
		return fmt.Errorf("refusing --cmd=%s in production: --confirm=%q does not match the connected database %q", cmd, confirm, dbName)
	}
	return nil
}

func currentDatabase(db *sql.DB) string {
	var name string
	if err := db.QueryRow("SELECT current_database()").Scan(&name); err != nil {
		logx.Fatal("query current_database", "error", err)
	}
	return name
}

// down rolls back exactly `steps` migrations (newest first). It used to loop
// over EVERY applied migration, i.e. `--cmd=down` dropped the whole schema.
func down(db *sql.DB, all []migration, source, dsn string, opts downOptions) {
	dbName := currentDatabase(db)
	if err := guardDestructive("down", opts.isProd, opts.allowProd, opts.confirm, dbName); err != nil {
		logx.Fatal("migrate down blocked", "error", err)
	}

	// Held on the same key as up(): a rollback racing an upgrade is the worst
	// possible interleaving, since down removes objects up is mid-way through
	// creating.
	ctx := context.Background()
	_, release := openMigrationLock(ctx, dsn)
	defer release()

	picked, err := selectDown(all, appliedVersions(db), opts.steps)
	if err != nil {
		release()
		logx.Fatal("migrate down refused", "error", err)
	}
	if len(picked) == 0 {
		slog.Info("migrate down: nothing applied, nothing to roll back", "database", dbName)
		return
	}
	// Announce the full plan BEFORE touching anything.
	slog.Warn(fmt.Sprintf("migrate down: rolling back %d migration(s) on database %q", len(picked), dbName))
	for _, m := range picked {
		slog.Warn(fmt.Sprintf("  will roll back %06d %s", m.version, m.downName))
	}

	for _, m := range picked {
		tx, err := db.Begin()
		if err != nil {
			release()
			logx.Fatal("begin tx", "error", err)
		}
		if _, err := tx.Exec(m.downSQL); err != nil {
			_ = tx.Rollback()
			release()
			logx.Fatal("rollback migration", "name", m.downName, "error", err)
		}
		if _, err := tx.Exec("DELETE FROM schema_migrations WHERE version = $1", m.version); err != nil {
			_ = tx.Rollback()
			release()
			logx.Fatal("unrecord migration", "version", m.version, "error", err)
		}
		if err := tx.Commit(); err != nil {
			release()
			logx.Fatal("commit migration", "version", m.version, "error", err)
		}
		slog.Info("migration rolled back", "version", m.version, "name", m.downName, "source", source)
	}
	slog.Info("migrate down complete", "rolled_back", len(picked))
}

// downOptions carries the --steps / production-interlock flags into down().
type downOptions struct {
	steps     int
	isProd    bool
	allowProd bool
	confirm   string
}

func status(db *sql.DB, all []migration, source string) {
	applied := appliedVersions(db)
	pending := 0
	for _, m := range all {
		state := "pending"
		if applied[m.version] {
			state = "applied"
		} else {
			pending++
		}
		slog.Info(fmt.Sprintf("%06d %-7s %s", m.version, state, m.upName))
	}
	slog.Info(fmt.Sprintf("migrate status: %d applied, %d pending (%s)", len(applied), pending, source))
}
