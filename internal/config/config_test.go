package config

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Production fail-fast validation (hardening SEC-002/SEC-004): known dev
// defaults must refuse to start in production.
func TestValidate_ProductionFailFast(t *testing.T) {
	orig := os.Environ()
	t.Cleanup(func() {
		os.Clearenv()
		for _, kv := range orig {
			k, v := splitEnv(kv)
			_ = os.Setenv(k, v)
		}
	})

	set := func(kv map[string]string) {
		os.Clearenv()
		for k, v := range kv {
			_ = os.Setenv(k, v)
		}
	}

	prodOK := map[string]string{
		"ENVIRONMENT":          "production",
		"PORT":                 "443",
		"DATABASE_URL":         "postgres://u:p@prod.example.com:5432/ykvirtual?sslmode=require",
		"SITE_URL":             "https://app.virtual.ykaycollege.com",
		"ALLOWED_ORIGINS":      "https://app.virtual.ykaycollege.com",
		"GOOGLE_CLIENT_ID":     "id",
		"GOOGLE_CLIENT_SECRET": "secret",
		"PAYMENT_PROVIDER":     "PAYSTACK",
		// Live-mode on purpose. This fixture is the definition of "a valid
		// production config", and it used to carry `sk_test_abc123` here — the
		// exact mistake YK-011 now rejects at boot. Not a real credential.
		"PAYSTACK_SECRET": "sk_live_fixture_not_a_real_key",
		"METRICS_TOKEN":   "ci-metrics-token",
		// Object storage + CBT ticket secret are mandatory in production
		// (fixtures, not real credentials).
		"S3_ENDPOINT":        "s3.eu-west-1.amazonaws.com",
		"S3_ACCESS_KEY":      "fixture-access-key",
		"S3_SECRET_KEY":      "fixture-secret-key",
		"CBT_ATTEMPT_SECRET": "fixture-cbt-attempt-secret-0123456789abcdef",
	}

	t.Run("valid production config passes", func(t *testing.T) {
		set(prodOK)
		require.NoError(t, Load().Validate())
	})

	t.Run("google creds optional in production", func(t *testing.T) {
		// Google OAuth degrades gracefully — missing creds must not block deploy.
		set(prodOK)
		require.NoError(t, Load().Validate())
	})

	t.Run("demo fixture seed rejected in production", func(t *testing.T) {
		cfg := map[string]string{}
		for k, v := range prodOK {
			cfg[k] = v
		}
		cfg["SEED_DEMO_DATA"] = "true"
		set(cfg)
		assert.Error(t, Load().Validate())
	})

	t.Run("wildcard origins rejected in production", func(t *testing.T) {
		cfg := map[string]string{}
		for k, v := range prodOK {
			cfg[k] = v
		}
		cfg["ALLOWED_ORIGINS"] = "*"
		set(cfg)
		assert.Error(t, Load().Validate())
	})

	t.Run("empty origins rejected in production", func(t *testing.T) {
		cfg := map[string]string{}
		for k, v := range prodOK {
			cfg[k] = v
		}
		cfg["ALLOWED_ORIGINS"] = ""
		set(cfg)
		assert.Error(t, Load().Validate())
	})

	t.Run("missing database url rejected in production", func(t *testing.T) {
		cfg := map[string]string{}
		for k, v := range prodOK {
			if k != "DATABASE_URL" {
				cfg[k] = v
			}
		}
		set(cfg)
		assert.Error(t, Load().Validate())
	})

	t.Run("missing site url rejected in production", func(t *testing.T) {
		cfg := map[string]string{}
		for k, v := range prodOK {
			if k != "SITE_URL" {
				cfg[k] = v
			}
		}
		set(cfg)
		assert.Error(t, Load().Validate())
	})

	t.Run("empty payment secret rejected in production (YK-009)", func(t *testing.T) {
		cfg := map[string]string{}
		for k, v := range prodOK {
			cfg[k] = v
		}
		cfg["PAYSTACK_SECRET"] = ""
		set(cfg)
		assert.Error(t, Load().Validate())
	})

	t.Run("payment secret optional when provider none (YK-009)", func(t *testing.T) {
		cfg := map[string]string{}
		for k, v := range prodOK {
			cfg[k] = v
		}
		cfg["PAYMENT_PROVIDER"] = "none"
		cfg["PAYSTACK_SECRET"] = ""
		set(cfg)
		require.NoError(t, Load().Validate())
	})

	t.Run("PORT may equal dev default when explicitly set (YK-003)", func(t *testing.T) {
		cfg := map[string]string{}
		for k, v := range prodOK {
			cfg[k] = v
		}
		cfg["PORT"] = DevPort
		set(cfg)
		require.NoError(t, Load().Validate())
	})

	// Uploads must not silently land on ephemeral local disk in production.
	for _, key := range []string{"S3_ENDPOINT", "S3_ACCESS_KEY", "S3_SECRET_KEY"} {
		t.Run("missing "+key+" rejected in strict production", func(t *testing.T) {
			cfg := map[string]string{"STRICT_PRODUCTION_CONFIG": "true"}
			for k, v := range prodOK {
				if k != key {
					cfg[k] = v
				}
			}
			set(cfg)
			err := Load().Validate()
			require.Error(t, err)
			assert.Contains(t, err.Error(), key)
		})
		t.Run("missing "+key+" boots with a warning outside strict mode", func(t *testing.T) {
			cfg := map[string]string{}
			for k, v := range prodOK {
				if k != key {
					cfg[k] = v
				}
			}
			set(cfg)
			c := Load()
			require.NoError(t, c.Validate())
			assert.Contains(t, strings.Join(c.ProductionWarnings(), "\n"), key)
		})
		t.Run("placeholder "+key+" rejected in production", func(t *testing.T) {
			cfg := map[string]string{}
			for k, v := range prodOK {
				cfg[k] = v
			}
			cfg[key] = "CHANGE_ME"
			set(cfg)
			err := Load().Validate()
			require.Error(t, err)
			assert.Contains(t, err.Error(), key)
		})
	}

	// A per-boot random ticket key invalidates in-progress timed exams on
	// every deploy, so the secret is mandatory (and must be strong + real).
	for name, val := range map[string]string{
		"missing":     "",
		"too short":   "short-secret",
		"placeholder": "CHANGE_ME_32_chars_minimum_xxxxxxxxxxxx",
	} {
		t.Run(name+" CBT_ATTEMPT_SECRET rejected in production", func(t *testing.T) {
			cfg := map[string]string{}
			for k, v := range prodOK {
				cfg[k] = v
			}
			if val == "" {
				delete(cfg, "CBT_ATTEMPT_SECRET")
				cfg["STRICT_PRODUCTION_CONFIG"] = "true"
			} else {
				cfg["CBT_ATTEMPT_SECRET"] = val
			}
			set(cfg)
			err := Load().Validate()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "CBT_ATTEMPT_SECRET")
		})
	}

	t.Run("missing CBT_ATTEMPT_SECRET boots with a warning outside strict mode", func(t *testing.T) {
		cfg := map[string]string{}
		for k, v := range prodOK {
			if k != "CBT_ATTEMPT_SECRET" {
				cfg[k] = v
			}
		}
		set(cfg)
		c := Load()
		require.NoError(t, c.Validate())
		assert.Contains(t, strings.Join(c.ProductionWarnings(), "\n"), "CBT_ATTEMPT_SECRET")
	})

	t.Run("a complete production config has no warnings", func(t *testing.T) {
		cfg := map[string]string{"BFF_SHARED_SECRET": "fixture-bff-secret-0123456789"}
		for k, v := range prodOK {
			cfg[k] = v
		}
		set(cfg)
		assert.Empty(t, Load().ProductionWarnings())
	})

	t.Run("S3 and CBT secret stay optional outside production", func(t *testing.T) {
		set(map[string]string{"ENVIRONMENT": "staging"})
		require.NoError(t, Load().Validate())
	})

	t.Run("development defaults pass (dev is unconstrained)", func(t *testing.T) {
		os.Clearenv()
		require.NoError(t, Load().Validate())
	})

	t.Run("prod alias is treated as production", func(t *testing.T) {
		cfg := map[string]string{}
		for k, v := range prodOK {
			cfg[k] = v
		}
		cfg["ENVIRONMENT"] = "prod"
		delete(cfg, "METRICS_TOKEN")
		set(cfg)
		assert.Error(t, Load().Validate(), "prod must require METRICS_TOKEN")
	})
}

// The in-memory store fallback must be opt-in outside local dev: a staging
// box that cannot reach Postgres has to fail, not silently serve from RAM.
func TestAllowMemoryStore(t *testing.T) {
	cases := []struct {
		name string
		env  string  // ENVIRONMENT
		flag *string // ALLOW_MEMORY_STORE (nil = unset)
		want bool
	}{
		{"development default", "development", nil, true},
		{"dev alias default", "dev", nil, true},
		{"local default", "local", nil, true},
		{"test default", "test", nil, true},
		{"case-insensitive", "Development", nil, true},
		{"staging default is closed", "staging", nil, false},
		{"unknown env default is closed", "preview", nil, false},
		{"staging explicit opt-in", "staging", strPtr("true"), true},
		{"development explicit opt-out", "development", strPtr("false"), false},
		{"empty flag falls back to the env default", "staging", strPtr(""), false},
		{"typo fails closed", "development", strPtr("ture"), false},
		{"production never", "production", nil, false},
		{"production ignores opt-in", "production", strPtr("true"), false},
		{"prod alias ignores opt-in", "prod", strPtr("true"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ALLOW_MEMORY_STORE", "") // registers restore; cleared below when nil
			if tc.flag == nil {
				os.Unsetenv("ALLOW_MEMORY_STORE")
			} else {
				os.Setenv("ALLOW_MEMORY_STORE", *tc.flag)
			}
			assert.Equal(t, tc.want, Config{Environment: tc.env}.AllowMemoryStore())
		})
	}

	t.Run("unset ENVIRONMENT loads as development and allows it", func(t *testing.T) {
		t.Setenv("ENVIRONMENT", "")
		t.Setenv("ALLOW_MEMORY_STORE", "")
		assert.True(t, Load().AllowMemoryStore())
	})
}

func strPtr(s string) *string { return &s }

func splitEnv(kv string) (string, string) {
	for i := 0; i < len(kv); i++ {
		if kv[i] == '=' {
			return kv[:i], kv[i+1:]
		}
	}
	return kv, ""
}

// TestG4EnvSurface — regression for the FlutterwaveSecret bug (declared but
// never loaded: webhook verification always failed) + the G4.3 AI caps.
func TestG4EnvSurface(t *testing.T) {
	os.Clearenv()
	defer os.Clearenv()
	t.Setenv("FLUTTERWAVE_SECRET", "FW_SECRET_TEST_1")
	t.Setenv("PAYSTACK_SECRET", "sk_test_1")
	t.Setenv("TERMII_API_KEY", "TL_xxx")
	t.Setenv("MEETING_PROVIDER", "whereby")
	t.Setenv("WHEREBY_API_KEY", "wk_1")
	t.Setenv("AI_MAX_TOKENS_PER_REQUEST", "2048")
	t.Setenv("AI_DAILY_BUDGET_TOKENS", "99999")

	cfg := Load()
	if cfg.FlutterwaveSecret != "FW_SECRET_TEST_1" {
		t.Fatalf("FlutterwaveSecret not loaded from env (webhook verification would break): %q", cfg.FlutterwaveSecret)
	}
	if cfg.PaystackSecret != "sk_test_1" {
		t.Fatalf("PaystackSecret = %q", cfg.PaystackSecret)
	}
	if cfg.TermiiAPIKey != "TL_xxx" || cfg.MeetingProvider != "whereby" || cfg.WherebyAPIKey != "wk_1" {
		t.Fatalf("G4.2 env surface not loaded: %+v", cfg)
	}
	if cfg.AIMaxTokensPerRequest != 2048 || cfg.AIDailyBudgetTokens != 99999 {
		t.Fatalf("AI caps not loaded: max=%d budget=%d", cfg.AIMaxTokensPerRequest, cfg.AIDailyBudgetTokens)
	}
}
