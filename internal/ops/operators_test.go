package ops

import (
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"golang.org/x/crypto/bcrypt"
)

// These are integration tests: BootstrapOperators is almost entirely SQL, so
// they run against a real, MIGRATED PostgreSQL database and are skipped when
// OPS_TEST_DATABASE_URL is not set:
//
//	OPS_TEST_DATABASE_URL=postgres://…/scratch?sslmode=disable go test ./internal/ops/
//
// Every test uses unique e-mail addresses and removes its rows afterwards.
func testDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("OPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("OPS_TEST_DATABASE_URL not set — skipping operator bootstrap integration tests")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Ping(); err != nil {
		t.Fatalf("ping OPS_TEST_DATABASE_URL: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func uniqueEmail(t *testing.T, tag string) string {
	t.Helper()
	return fmt.Sprintf("ops-test-%s-%d@example.test", tag, time.Now().UnixNano())
}

func cleanupUser(t *testing.T, db *sql.DB, email string) {
	t.Helper()
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM user_roles WHERE user_id IN (SELECT id FROM users WHERE email = $1)`, email)
		_, _ = db.Exec(`DELETE FROM users WHERE email = $1`, email)
	})
}

type userRow struct {
	hash    string
	status  string
	deleted bool
	roles   int
}

func readUser(t *testing.T, db *sql.DB, email string) userRow {
	t.Helper()
	var u userRow
	err := db.QueryRow(`
		SELECT password_hash, status::text, deleted_at IS NOT NULL,
		       (SELECT count(*) FROM user_roles ur WHERE ur.user_id = users.id)
		FROM users WHERE email = $1`, email).Scan(&u.hash, &u.status, &u.deleted, &u.roles)
	if err != nil {
		t.Fatalf("read user %s: %v", email, err)
	}
	return u
}

func setOperatorEnv(t *testing.T, super, academic, password string) {
	t.Helper()
	for _, k := range []string{"SEED_OPERATOR_PASSWORD", "SEED_ACADEMIC_EMAIL", "SEED_SUPER_EMAIL"} {
		t.Setenv(k, "")
	}
	t.Setenv("OPERATOR_SUPER_EMAIL", super)
	t.Setenv("OPERATOR_ACADEMIC_EMAIL", academic)
	t.Setenv("OPERATOR_PASSWORD", password)
}

func TestBootstrapOperators_CreatesWhenAbsent(t *testing.T) {
	db := testDB(t)
	super, academic := uniqueEmail(t, "super"), uniqueEmail(t, "academic")
	cleanupUser(t, db, super)
	cleanupUser(t, db, academic)
	setOperatorEnv(t, super, academic, "Initial-Passw0rd")

	if err := BootstrapOperators(db); err != nil {
		t.Fatal(err)
	}
	for _, email := range []string{super, academic} {
		u := readUser(t, db, email)
		if u.status != "ACTIVE" || u.roles != 1 {
			t.Fatalf("%s: want ACTIVE with 1 role, got status=%s roles=%d", email, u.status, u.roles)
		}
		if bcrypt.CompareHashAndPassword([]byte(u.hash), []byte("Initial-Passw0rd")) != nil {
			t.Fatalf("%s: initial password not set", email)
		}
	}
}

// Regression: every boot used to reset the operator's password to the env
// value and force status ACTIVE, undoing rotations and suspensions.
func TestBootstrapOperators_NeverModifiesExistingAccount(t *testing.T) {
	db := testDB(t)
	super := uniqueEmail(t, "super")
	cleanupUser(t, db, super)
	setOperatorEnv(t, super, "", "Initial-Passw0rd")
	if err := BootstrapOperators(db); err != nil {
		t.Fatal(err)
	}

	// The operator rotates their password and is then suspended.
	rotated, err := bcrypt.GenerateFromPassword([]byte("Rotated-Passw0rd"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE users SET password_hash = $2, status = 'SUSPENDED' WHERE email = $1`, super, string(rotated)); err != nil {
		t.Fatalf("suspend fixture: %v", err)
	}
	if _, err := db.Exec(`DELETE FROM user_roles WHERE user_id = (SELECT id FROM users WHERE email = $1)`, super); err != nil {
		t.Fatal(err)
	}

	// "Next deploy": same env, and even a different env password.
	for _, pw := range []string{"Initial-Passw0rd", "Another-Passw0rd9"} {
		setOperatorEnv(t, super, "", pw)
		if err := BootstrapOperators(db); err != nil {
			t.Fatal(err)
		}
	}

	u := readUser(t, db, super)
	if u.hash != string(rotated) {
		t.Fatal("boot overwrote a rotated operator password")
	}
	if u.status != "SUSPENDED" {
		t.Fatalf("boot changed a suspended operator's status to %s", u.status)
	}
	if u.roles != 0 {
		t.Fatalf("boot re-granted a revoked role (roles=%d)", u.roles)
	}
}

func TestBootstrapOperators_DoesNotResurrectSoftDeletedAccount(t *testing.T) {
	db := testDB(t)
	super := uniqueEmail(t, "super")
	cleanupUser(t, db, super)
	setOperatorEnv(t, super, "", "Initial-Passw0rd")
	if err := BootstrapOperators(db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE users SET deleted_at = NOW() WHERE email = $1`, super); err != nil {
		t.Fatal(err)
	}

	if err := BootstrapOperators(db); err != nil {
		t.Fatal(err)
	}
	var total, live int
	if err := db.QueryRow(`SELECT count(*), count(*) FILTER (WHERE deleted_at IS NULL) FROM users WHERE email = $1`, super).
		Scan(&total, &live); err != nil {
		t.Fatal(err)
	}
	if total != 1 || live != 0 {
		t.Fatalf("soft-deleted operator was resurrected/duplicated: rows=%d live=%d", total, live)
	}
}

func TestCreateUserIfAbsent_UnknownRoleLeavesNoAccount(t *testing.T) {
	db := testDB(t)
	email := uniqueEmail(t, "norole")
	cleanupUser(t, db, email)

	created, err := CreateUserIfAbsent(db, email, "NO_SUCH_ROLE", "Initial-Passw0rd")
	if err == nil || created {
		t.Fatalf("want an error and created=false, got created=%v err=%v", created, err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM users WHERE email = $1`, email).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("a role-less account was left behind after the role grant failed")
	}
}

func TestBootstrapOperators_NoopWithoutEnv(t *testing.T) {
	// No DB access happens on these paths, so a nil-safe call is enough.
	setOperatorEnv(t, "", "", "")
	if err := BootstrapOperators(nil); err != nil {
		t.Fatal(err)
	}
	if err := BootstrapOperators(&sql.DB{}); err != nil {
		t.Fatalf("empty env must be a no-op before any query: %v", err)
	}
}

func TestBootstrapOperators_RejectsWeakPassword(t *testing.T) {
	setOperatorEnv(t, "weak@example.test", "", "short")
	if err := BootstrapOperators(&sql.DB{}); err == nil {
		t.Fatal("want a password-policy error before any query")
	}
}
