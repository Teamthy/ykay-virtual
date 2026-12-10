package main

import (
	"strings"
	"testing"
)

func chain(versions ...int) []migration {
	out := make([]migration, 0, len(versions))
	for _, v := range versions {
		out = append(out, migration{version: v, upName: "up", upSQL: "SELECT 1", downName: "down", downSQL: "SELECT 1"})
	}
	return out
}

func appliedSet(versions ...int) map[int]bool {
	out := map[int]bool{}
	for _, v := range versions {
		out[v] = true
	}
	return out
}

func versionsOf(ms []migration) []int {
	out := make([]int, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.version)
	}
	return out
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Regression: `--cmd=down` used to roll back EVERY applied migration.
func TestSelectDown_DefaultIsExactlyOneStep(t *testing.T) {
	got, err := selectDown(chain(1, 2, 3, 4), appliedSet(1, 2, 3, 4), 1)
	if err != nil {
		t.Fatal(err)
	}
	if !equalInts(versionsOf(got), []int{4}) {
		t.Fatalf("want only the newest migration [4], got %v", versionsOf(got))
	}
}

func TestSelectDown_NStepsNewestFirst(t *testing.T) {
	// 5 is pending (not applied) and must never be selected.
	got, err := selectDown(chain(1, 2, 3, 4, 5), appliedSet(1, 2, 3, 4), 3)
	if err != nil {
		t.Fatal(err)
	}
	if !equalInts(versionsOf(got), []int{4, 3, 2}) {
		t.Fatalf("want [4 3 2], got %v", versionsOf(got))
	}
}

func TestSelectDown_NothingApplied(t *testing.T) {
	got, err := selectDown(chain(1, 2), appliedSet(), 1)
	if err != nil || len(got) != 0 {
		t.Fatalf("want empty selection and no error, got %v, %v", versionsOf(got), err)
	}
}

func TestSelectDown_Refusals(t *testing.T) {
	noDown := chain(1, 2, 3)
	noDown[2].downSQL = "" // newest has no down file

	cases := []struct {
		name    string
		all     []migration
		applied map[int]bool
		steps   int
		wantErr string
	}{
		{"zero steps", chain(1, 2), appliedSet(1, 2), 0, "--steps must be >= 1"},
		{"negative steps", chain(1, 2), appliedSet(1, 2), -1, "--steps must be >= 1"},
		{"more steps than applied", chain(1, 2, 3), appliedSet(1, 2), 3, "exceeds"},
		{"applied version unknown to chain", chain(1, 2), appliedSet(1, 2, 9), 1, "does not contain"},
		// Must NOT skip 3 and roll back 2 instead.
		{"newest has no down file", noDown, appliedSet(1, 2, 3), 1, "no .down.sql"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := selectDown(tc.all, tc.applied, tc.steps)
			if err == nil {
				t.Fatalf("want error containing %q, got selection %v", tc.wantErr, versionsOf(got))
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("want error containing %q, got %q", tc.wantErr, err)
			}
			if len(got) != 0 {
				t.Fatalf("a refusal must select nothing, got %v", versionsOf(got))
			}
		})
	}
}

func TestGuardDestructive(t *testing.T) {
	cases := []struct {
		name      string
		isProd    bool
		allowProd bool
		confirm   string
		dbName    string
		wantOK    bool
	}{
		{"non-production needs no flags", false, false, "", "ykvirtual", true},
		{"production without flags refused", true, false, "", "ykvirtual", false},
		{"production with only --allow-prod refused", true, true, "", "ykvirtual", false},
		{"production with only --confirm refused", true, false, "ykvirtual", "ykvirtual", false},
		{"production with wrong --confirm refused", true, true, "staging", "ykvirtual", false},
		{"production with unknown db name refused", true, true, "", "", false},
		{"production with both flags allowed", true, true, "ykvirtual", "ykvirtual", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := guardDestructive("down", tc.isProd, tc.allowProd, tc.confirm, tc.dbName)
			if tc.wantOK && err != nil {
				t.Fatalf("want allowed, got %v", err)
			}
			if !tc.wantOK && err == nil {
				t.Fatal("want refusal, got nil")
			}
		})
	}
}
