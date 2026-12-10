package main

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/joho/godotenv"

	"ykay-virtual/internal/config"
	"ykay-virtual/internal/domain/digest"
	"ykay-virtual/internal/domain/identity"
	"ykay-virtual/internal/domain/leads"
	"ykay-virtual/internal/domain/learning"
	"ykay-virtual/internal/domain/payment"
	"ykay-virtual/internal/domain/plus"
	"ykay-virtual/internal/domain/practice"
	"ykay-virtual/internal/logx"
	"ykay-virtual/internal/notification"
	payment_provider "ykay-virtual/internal/payment"
	"ykay-virtual/internal/repository"
	"ykay-virtual/internal/repository/memory"
	"ykay-virtual/internal/repository/postgres"
	"ykay-virtual/internal/service"
	"ykay-virtual/internal/storage"
	"ykay-virtual/internal/telemetry"
	"ykay-virtual/internal/worker"

	goredis "github.com/redis/go-redis/v9"
)

// newRedisClient — returns nil when Redis is unreachable (dev fallback).
func newRedisClient(url string) *goredis.Client {
	opts, err := goredis.ParseURL(url)
	if err != nil {
		return nil
	}
	client := goredis.NewClient(opts)
	pingCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := client.Ping(pingCtx).Err(); err != nil {
		_ = client.Close()
		return nil
	}
	return client
}

// Worker — background jobs + crons per AGENTS.md:
//   - expire_stale_booking_holds   (every 15 min; Tuteria 3-day auto-release)
//   - process_weekly_tutor_payouts (weekly; PENDING → PAID)
//   - compute_tutor_ranking_score, regenerate_sitemaps etc. land in later phases.
//
// All jobs are idempotent; failures are logged and retried on the next tick.

type repos struct {
	uowFactory repository.UnitOfWorkFactory
	escrowRead payment.EscrowHoldRepository
	auditRepo  identity.AuditLogRepository
	learning   learning.AssessmentRepository
	devices    identity.DeviceRepository
	users      identity.UserRepository
	leadsRepo  leads.Repository
	orders     payment.OrderRepository
	dripRepo   identity.EmailDripRepository
	roleRepo   identity.RoleRepository
	students   identity.StudentProfileRepository
	exams      practice.Repository
	digest     digest.Repository
	// plusRepo — POOL-backed Plus repository (never one bound to a finished
	// transaction; see the PlusReportService wiring below).
	plusRepo plus.Repository
	// db — the Postgres pool (nil in the in-memory dev fallback). Backs the
	// durable job schedule (worker_job_runs).
	db *sql.DB
	// retention — session / auth-token purge (nil without Postgres).
	retention authRetention
}

// authRetention — M13 daily cleanup of dead auth rows.
type authRetention interface {
	DeleteExpiredBefore(ctx context.Context, cutoff time.Time) (int64, error)
	PurgeAuthTokensBefore(ctx context.Context, cutoff time.Time) (int64, error)
}

func main() {
	_ = godotenv.Load()
	cfg := config.Load()
	logx.Setup(cfg.Environment)
	if !notification.EmailDeliveryConfigured() {
		slog.Error("EMAIL DELIVERY NOT CONFIGURED — queued emails will fail and dead-letter. Set RESEND_API_KEY (recommended) or SMTP_HOST/SMTP_USER/SMTP_PASS/EMAIL_FROM.")
	} else {
		slog.Info("email provider active", "provider", notification.EmailProviderActive())
		slog.Info("whatsapp provider active", "provider", notification.WhatsAppProviderActive())
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Same fallback strategy as the API: Postgres when available, else memory.
	r := setupRepos(ctx, cfg)

	audit := service.NewAuditService(r.auditRepo)
	providers := map[payment.PaymentProvider]payment_provider.Provider{
		payment.ProviderPaystack:    payment_provider.NewPaystack(cfg.PaystackSecret),
		payment.ProviderFlutterwave: payment_provider.NewFlutterwave(cfg.FlutterwaveSecret),
	}
	paymentSvc := service.NewPaymentService(r.uowFactory, providers, audit, r.escrowRead)

	// YK-005 fail-closed: in production, never record MOCK payouts as PAID.
	// Until a real, certified payout provider is configured, tutor payouts stay
	// PENDING rather than silently pretending money moved.
	if cfg.IsProduction() {
		paymentSvc.PayoutSvc.SetFailClosed(true)
		slog.Warn("worker: automatic payout processing DISABLED (production, no certified provider) — payouts stay PENDING until an admin confirms the bank transfer from Admin → Payouts")
	}
	vettingSvc := service.NewVettingService(r.uowFactory, storage.NewLocalStorage(), audit, nil, nil)
	// Seat-leak recovery: abandoned checkouts (PENDING enrollment + unpaid
	// order) release their reserved cohort seat after pendingEnrollmentTTL.
	bookingSvc := service.NewBookingService(r.uowFactory, nil, nil, audit)
	const pendingEnrollmentTTL = 2 * time.Hour

	// Payment-abandon nudge (revenue recovery): one WhatsApp per stalled
	// checkout, 45 min – 24 h after the order went PENDING unpaid.
	const nudgeMinAge = 45 * time.Minute
	const nudgeMaxAge = 24 * time.Hour

	// --- Notification dispatch (G4): email/SMS/push adapters ---
	pushSvc := service.NewPushService(r.devices, service.NewExpoPushSender(cfg.ExpoAccessToken))
	dispatchSvc := service.NewDispatchService(
		notification.NewEmailSender(),
		notification.NewSMSSender(),
		notification.NewWhatsAppSender(),
		pushSvc,
		r.users,
	)

	// YK-Virtual Plus weekly report email (000067 / P4).
	//
	// H5: this used to be built from uow.Plus() of a unit of work that was
	// rolled back on the very next line — the service kept a repository bound
	// to a FINISHED transaction, so every later call failed with "sql:
	// transaction has already been committed or rolled back" and no weekly
	// report was ever sent. It now gets a pool-backed repository.
	var plusReportSvc *service.PlusReportService
	if r.plusRepo != nil {
		plusReportSvc = service.NewPlusReportService(r.plusRepo, r.users, notification.NewEmailSender(), cfg.SiteURL)
	}

	// Weekly parent progress digest (feature 3, 000076): honest per-child
	// activity summaries emailed to opted-in parents.
	digestSvc := service.NewDigestService(r.digest, r.users, r.students, r.exams,
		notification.NewEmailSender(), cfg.SiteURL)

	// --- Durable job queue (G3.1) ---
	// Redis-backed with retries + dead-letter; consumers are idempotent.
	// The client is hoisted so the cron scheduler can share it for leader
	// election (A-09).
	redisClient := newRedisClient(cfg.RedisURL)
	telemetry.RedisConnected(redisClient != nil)
	cronLock := worker.NewCronLock(redisClient)
	// leadSvc powers the payment-abandon WhatsApp nudge cron. With Redis the
	// sends go through the durable send_whatsapp queue; without it they
	// dispatch directly through the configured WhatsApp sender.
	var leadSvc *service.LeadService
	var queue *worker.RedisQueue // hoisted: the shutdown path drains it
	if redisClient != nil {
		queue = worker.NewRedisQueue(redisClient)
		leadSvc = service.NewLeadService(r.leadsRepo, service.NewNotifierService(queue, nil), r.users, audit).
			WithEmail(notification.NewEmailSender()) // nudge fallback when WhatsApp cannot reach the lead
		queue.Register(worker.JobSendEmail, func(jctx context.Context, job worker.Job) error {
			return dispatchSvc.HandleSendEmail(jctx, job.Payload)
		})
		queue.Register(worker.JobSendSMS, func(jctx context.Context, job worker.Job) error {
			return dispatchSvc.HandleSendSMS(jctx, job.Payload)
		})
		queue.Register(worker.JobSendWhatsApp, func(jctx context.Context, job worker.Job) error {
			return dispatchSvc.HandleSendWhatsApp(jctx, job.Payload)
		})
		queue.Register(worker.JobSendPush, func(jctx context.Context, job worker.Job) error {
			return dispatchSvc.HandleSendPush(jctx, job.Payload)
		})
		queue.Register(worker.JobExpireStaleBookingHolds, func(jctx context.Context, _ worker.Job) error {
			n, err := paymentSvc.ExpireStaleHolds(jctx, 200)
			if err == nil && n > 0 {
				slog.Info("job: expire_stale_booking_holds", "released", n)
			}
			return err
		})
		queue.Register(worker.JobExpirePendingEnrollments, func(jctx context.Context, _ worker.Job) error {
			n, err := bookingSvc.ExpireStalePendingEnrollments(jctx, pendingEnrollmentTTL, 200)
			if err == nil && n > 0 {
				slog.Info("job: expire_stale_pending_enrollments", "seats_released", n)
			}
			return err
		})
		queue.Register(worker.JobProcessWeeklyPayouts, func(jctx context.Context, _ worker.Job) error {
			n, err := paymentSvc.PayoutSvc.ProcessPendingPayouts(jctx, 200)
			if err == nil {
				slog.Info("job: process_weekly_tutor_payouts", "paid", n)
			}
			return err
		})
		queue.Register(worker.JobComputeTutorRanking, func(jctx context.Context, _ worker.Job) error {
			n, err := vettingSvc.RecomputeAllRankings(jctx)
			if err == nil {
				slog.Info("job: compute_tutor_ranking_score", "updated", n)
			}
			return err
		})
		queue.Register(worker.JobArchiveAuditLogs, func(jctx context.Context, _ worker.Job) error {
			n, err := r.auditRepo.ArchiveOlderThan(jctx, auditCutoff(), 1000)
			if err == nil && n > 0 {
				slog.Info("job: archive_audit_logs", "archived", n)
			}
			return err
		})
		go queue.Run(ctx)
		slog.Info("worker: durable Redis queue consuming (retry + dead-letter enabled)")
	} else {
		slog.Warn("worker: Redis unavailable — cron-only mode (no durable queue)")
		leadSvc = service.NewLeadService(r.leadsRepo, service.NewNotifierService(nil, notification.NewWhatsAppSender()), r.users, audit).
			WithEmail(notification.NewEmailSender())
	}

	// Onboarding email drip (000062) — welcome + conversion nudges. Gated on
	// a real email transport so dev/console workers skip it entirely.
	var dripSvc *service.DripService
	if os.Getenv("RESEND_API_KEY") != "" || os.Getenv("SMTP_HOST") != "" {
		dripSvc = service.NewDripService(r.users, r.roleRepo, r.orders, r.dripRepo,
			notification.NewEmailSender(), cfg.SiteURL)
		slog.Info("drip: onboarding email sequence enabled")
	} else {
		slog.Info("drip: email not configured — onboarding drip disabled")
	}

	// --- Cron scheduler ---
	dripTicker := time.NewTicker(30 * time.Minute)
	defer dripTicker.Stop()
	expireTicker := time.NewTicker(15 * time.Minute)
	defer expireTicker.Stop()

	// --- Durable schedule for the long-interval jobs (H5) ---
	// Daily/weekly jobs were driven by time.NewTicker(24h / 7*24h), which
	// counts from process start: every deploy reset the clock, so these jobs
	// effectively never ran. Their last-run time now lives in Postgres
	// (worker_job_runs) and each job runs whenever it is due — including
	// right now at boot if it came due while no worker was up. See
	// internal/worker/schedule.go.
	var jobStore worker.JobRunStore = worker.NewMemoryJobRunStore()
	if r.db != nil {
		jobStore = worker.NewPgJobRunStore(r.db)
	}
	scheduler := worker.NewScheduler(jobStore)
	scheduler.OnRun = func(name string, ok bool) { telemetry.CronRun(name, ok) }
	const week, day = 7 * 24 * time.Hour, 24 * time.Hour

	if !cfg.IsProduction() {
		// Production is fail-closed (YK-005, above): the batch would only
		// return "payouts disabled" every run, so it is not scheduled there.
		scheduler.Add(worker.ScheduledJob{Name: "process_weekly_tutor_payouts", Interval: week, Lease: time.Hour,
			Run: func(jctx context.Context) error {
				n, err := paymentSvc.PayoutSvc.ProcessPendingPayouts(jctx, 200)
				if err == nil {
					slog.Info("cron: process_weekly_tutor_payouts", "paid", n)
				}
				return err
			}})
	}
	if plusReportSvc != nil {
		scheduler.Add(worker.ScheduledJob{Name: "send_plus_weekly_reports", Interval: week, Lease: time.Hour,
			Run: func(jctx context.Context) error {
				n, err := plusReportSvc.SendWeeklyReports(jctx)
				if err == nil && n > 0 {
					slog.Info("cron: send_plus_weekly_reports", "sent", n)
				}
				return err
			}})
	}
	if digestSvc != nil {
		scheduler.Add(worker.ScheduledJob{Name: "send_parent_progress_digests", Interval: week, Lease: time.Hour,
			Run: func(jctx context.Context) error {
				n, err := digestSvc.SendDigests(jctx)
				if err == nil && n > 0 {
					slog.Info("cron: send_parent_progress_digests", "sent", n)
				}
				return err
			}})
	}
	scheduler.Add(worker.ScheduledJob{Name: "compute_tutor_ranking_score", Interval: day, Lease: time.Hour,
		Run: func(jctx context.Context) error {
			n, err := vettingSvc.RecomputeAllRankings(jctx)
			if err == nil {
				slog.Info("cron: compute_tutor_ranking_score", "updated", n)
			}
			return err
		}})
	scheduler.Add(worker.ScheduledJob{Name: "archive_audit_logs", Interval: day, Lease: time.Hour, // G7.3 audit retention
		Run: func(jctx context.Context) error {
			n, err := r.auditRepo.ArchiveOlderThan(jctx, auditCutoff(), 1000)
			if err == nil && n > 0 {
				slog.Info("cron: archive_audit_logs", "archived", n)
			}
			return err
		}})
	if r.retention != nil {
		// M13: nothing ever called SessionRepo.DeleteExpired and nothing
		// purged auth_tokens — both tables grew without bound.
		scheduler.Add(worker.ScheduledJob{Name: "cleanup_expired_auth", Interval: day, Lease: 30 * time.Minute,
			Run: func(jctx context.Context) error {
				now := time.Now().UTC()
				sessions, err := r.retention.DeleteExpiredBefore(jctx, now.AddDate(0, 0, -30))
				if err != nil {
					return err
				}
				tokens, err := r.retention.PurgeAuthTokensBefore(jctx, now.AddDate(0, 0, -7))
				if err != nil {
					return err
				}
				if sessions > 0 || tokens > 0 {
					slog.Info("cron: cleanup_expired_auth", "sessions_deleted", sessions, "auth_tokens_deleted", tokens)
				}
				return nil
			}})
	}
	// H1: orders paid while their cohort had no tutor have no escrow hold, so
	// the tutor would never be paid. Idempotent sweep (also runs at boot):
	// creates the missing hold once the cohort has a tutor.
	scheduler.Add(worker.ScheduledJob{Name: "backfill_missing_escrow_holds", Interval: 15 * time.Minute, Lease: 14 * time.Minute,
		Run: func(jctx context.Context) error {
			n, err := paymentSvc.BackfillMissingEscrowHolds(jctx, 500)
			if n > 0 {
				slog.Info("cron: backfill_missing_escrow_holds", "holds_created", n)
			}
			return err
		}})
	scheduler.Start(ctx)

	// Run once at boot so restarts immediately recover stale holds + attempts.
	// Leader-election (A-09): a replica booting alongside a live winner skips
	// its boot recovery rather than double-running.
	go func() {
		if release, ok := cronLock.TryLock(ctx, "expire_stale_booking_holds", 14*time.Minute); ok {
			if _, err := paymentSvc.ExpireStaleHolds(ctx, 200); err != nil {
				slog.Error("cron boot: expire_stale_booking_holds", "error", err)
				telemetry.CronRun("expire_stale_booking_holds", false)
			} else {
				telemetry.CronRun("expire_stale_booking_holds", true)
			}
			release()
		}
		if release, ok := cronLock.TryLock(ctx, "expire_stale_learning_attempts", 14*time.Minute); ok {
			if _, err := r.learning.ExpireStaleAttempts(ctx, time.Now().UTC()); err != nil {
				slog.Error("cron boot: expire_stale_learning_attempts", "error", err)
				telemetry.CronRun("expire_stale_learning_attempts", false)
			} else {
				telemetry.CronRun("expire_stale_learning_attempts", true)
			}
			release()
		}
		if release, ok := cronLock.TryLock(ctx, "expire_stale_pending_enrollments", 14*time.Minute); ok {
			if _, err := bookingSvc.ExpireStalePendingEnrollments(ctx, pendingEnrollmentTTL, 200); err != nil {
				slog.Error("cron boot: expire_stale_pending_enrollments", "error", err)
				telemetry.CronRun("expire_stale_pending_enrollments", false)
			} else {
				telemetry.CronRun("expire_stale_pending_enrollments", true)
			}
			release()
		}
		if release, ok := cronLock.TryLock(ctx, "expire_plus_subscriptions", 14*time.Minute); ok {
			// H5: this ran ExpireEnded inside a unit of work and then called
			// Rollback() — the UPDATE was always undone, so subscriptions
			// never became EXPIRED. expirePlusSubscriptions commits.
			if _, perr := expirePlusSubscriptions(ctx, r); perr != nil {
				slog.Error("cron boot: expire_plus_subscriptions", "error", perr)
				telemetry.CronRun("expire_plus_subscriptions", false)
			} else {
				telemetry.CronRun("expire_plus_subscriptions", true)
			}
			release()
		}
	}()

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-dripTicker.C:
				if dripSvc != nil {
					if release, ok := cronLock.TryLock(ctx, "send_onboarding_drip", 25*time.Minute); ok {
						total := 0
						for _, step := range service.OnboardingDripSteps {
							if n, derr := dripSvc.SendOnboardingStep(ctx, step, 100); derr != nil {
								slog.Error("cron: send_onboarding_drip", "step", step.Step, "error", derr)
								telemetry.CronRun("send_onboarding_drip", false)
							} else {
								total += n
							}
						}
						telemetry.CronRun("send_onboarding_drip", true)
						if total > 0 {
							slog.Info("cron: send_onboarding_drip", "sent", total)
						}
						release()
					}
				}
			case <-expireTicker.C:
				// A-09: leader election — only one replica runs each tick.
				if release, ok := cronLock.TryLock(ctx, "expire_stale_booking_holds", 14*time.Minute); ok {
					n, err := paymentSvc.ExpireStaleHolds(ctx, 200)
					if err != nil {
						slog.Error("cron: expire_stale_booking_holds", "error", err)
						telemetry.CronRun("expire_stale_booking_holds", false)
					} else {
						telemetry.CronRun("expire_stale_booking_holds", true)
						if n > 0 {
							slog.Info("cron: expire_stale_booking_holds", "released", n)
						}
					}
					release()
				}
				if release, ok := cronLock.TryLock(ctx, "expire_stale_learning_attempts", 14*time.Minute); ok {
					if n, aerr := r.learning.ExpireStaleAttempts(ctx, time.Now().UTC()); aerr != nil {
						slog.Error("cron: expire_stale_learning_attempts", "error", aerr)
						telemetry.CronRun("expire_stale_learning_attempts", false)
					} else {
						telemetry.CronRun("expire_stale_learning_attempts", true)
						if n > 0 {
							slog.Info("cron: expire_stale_learning_attempts", "expired", n)
						}
					}
					release()
				}
				if release, ok := cronLock.TryLock(ctx, "expire_stale_pending_enrollments", 14*time.Minute); ok {
					if n, eerr := bookingSvc.ExpireStalePendingEnrollments(ctx, pendingEnrollmentTTL, 200); eerr != nil {
						slog.Error("cron: expire_stale_pending_enrollments", "error", eerr)
						telemetry.CronRun("expire_stale_pending_enrollments", false)
					} else {
						telemetry.CronRun("expire_stale_pending_enrollments", true)
						if n > 0 {
							slog.Info("cron: expire_stale_pending_enrollments", "seats_released", n)
						}
					}
					release()
				}
				// YK-Virtual Plus: expire subscriptions whose term passed, so the
				// entitlement gate stops granting access after the period.
				if release, ok := cronLock.TryLock(ctx, "expire_plus_subscriptions", 14*time.Minute); ok {
					// Committed (was Rollback() — see expirePlusSubscriptions).
					n, perr := expirePlusSubscriptions(ctx, r)
					if perr != nil {
						slog.Error("cron: expire_plus_subscriptions", "error", perr)
						telemetry.CronRun("expire_plus_subscriptions", false)
					} else {
						telemetry.CronRun("expire_plus_subscriptions", true)
						if n > 0 {
							slog.Info("cron: expire_plus_subscriptions", "expired", n)
						}
					}
					release()
				}
				if release, ok := cronLock.TryLock(ctx, "send_payment_nudges", 14*time.Minute); ok {
					if n, nerr := leadSvc.SendPaymentNudges(ctx, cfg.SiteURL, nudgeMinAge, nudgeMaxAge, 100); nerr != nil {
						slog.Error("cron: send_payment_nudges", "error", nerr)
						telemetry.CronRun("send_payment_nudges", false)
					} else {
						telemetry.CronRun("send_payment_nudges", true)
						if n > 0 {
							slog.Info("cron: send_payment_nudges", "nudged", n)
						}
					}
					release()
				}
			}
		}
	}()

	// --- Metrics HTTP endpoint (G3.3) ---
	// The worker's only HTTP surface: cron heartbeats + queue depths for
	// Prometheus. Disable with WORKER_METRICS_PORT=0.
	metricsPort := os.Getenv("WORKER_METRICS_PORT")
	if metricsPort == "" {
		metricsPort = "8081"
	}
	metricsSrv := serveMetrics(metricsPort, os.Getenv("METRICS_TOKEN"))

	slog.Info("worker started", "crons", "expire_stale_booking_holds (15m), durable schedule: weekly payouts/reports/digests (7d), ranking + audit archive + auth cleanup (24h), escrow backfill (15m)")

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	slog.Info("worker shutting down")
	// M2 graceful drain: the old path returned straight away, killing any
	// handler mid-flight and stranding its job in the processing list.
	// Cancelling ctx stops the queue from TAKING new jobs and stops the cron
	// loops; in-flight queue handlers keep an un-cancelled context and get a
	// bounded window to finish and acknowledge. Anything still running after
	// that stays in the processing list and is re-queued by the next
	// worker's reaper (visibility timeout).
	cancel()
	const drainTimeout = 25 * time.Second // under the usual 30s SIGTERM→SIGKILL grace
	if queue != nil {
		if queue.Wait(drainTimeout) {
			slog.Info("worker: job queue drained")
		} else {
			slog.Warn("worker: drain timeout — unfinished jobs will be re-queued after the visibility timeout")
		}
	}
	if !scheduler.Wait(5 * time.Second) {
		slog.Warn("worker: a scheduled job was still running at shutdown — its lease expires and it is retried")
	}
	if metricsSrv != nil {
		shCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = metricsSrv.Shutdown(shCtx)
	}
}

// serveMetrics starts the worker's Prometheus scrape endpoint. The worker
// has no other HTTP surface; this handler exposes cron heartbeats and queue
// depths for alerting (G3.3). Returns nil when the port is empty/"0".
func serveMetrics(port, token string) *http.Server {
	if port == "" || port == "0" {
		return nil
	}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", telemetry.DefaultMetrics().HandlerWithToken(token))
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	srv := &http.Server{Addr: ":" + port, Handler: mux}
	go func() {
		slog.Info("worker metrics listening", "port", port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("worker metrics server", "error", err)
		}
	}()
	return srv
}

func setupRepos(ctx context.Context, cfg config.Config) *repos {
	pg, err := postgres.New(cfg.DatabaseURL)
	if err != nil {
		if cfg.IsProduction() {
			logx.Fatal("worker: postgres unavailable in production", "error", err)
		}
		slog.Warn("postgres unavailable — worker running against in-memory store (dev mode)", "error", err)
		store := memory.NewMemoryStore()
		return &repos{
			uowFactory: memory.NewMemoryUnitOfWorkFactory(store),
			escrowRead: store.Escrow,
			auditRepo:  store.AuditLogs,
			learning:   store.Learning,
			devices:    memory.NewDeviceMemory(),
			users:      store.Users,
			leadsRepo:  store.Leads,
			orders:     store.Orders,
			dripRepo:   memory.NewEmailDripMemory(),
			roleRepo:   store.Roles,
			students:   store.Students,
			exams:      memory.NewPracticeExamMemory(),
			digest:     memory.NewDigestMemory(),
			plusRepo:   store.Plus,
		}
	}
	_ = ctx
	return &repos{
		uowFactory: postgres.NewPgUnitOfWorkFactory(pg),
		escrowRead: postgres.NewEscrowHoldRepo(pg.DB()),
		auditRepo:  postgres.NewAuditLogRepo(pg.DB()),
		learning:   postgres.NewAssessmentRepo(pg.DB()),
		devices:    postgres.NewDeviceRepo(pg.DB()),
		users:      postgres.NewUserRepo(pg.DB()),
		leadsRepo:  postgres.NewLeadsRepo(pg.DB()),
		orders:     postgres.NewOrderRepo(pg.DB()),
		dripRepo:   postgres.NewEmailDripRepo(pg.DB()),
		roleRepo:   postgres.NewRoleRepo(pg.DB()),
		students:   postgres.NewStudentProfileRepo(pg.DB()),
		exams:      postgres.NewPracticeExamRepo(pg.DB()),
		digest:     postgres.NewDigestRepo(pg.DB()),
		plusRepo:   postgres.NewPlusRepo(pg.DB()),
		db:         pg.DB(),
		retention:  postgres.NewSessionRepo(pg.DB()),
	}
}

// expirePlusSubscriptions marks ACTIVE/TRIAL Plus subscriptions whose term
// has ended as EXPIRED — and COMMITS it. The pool-backed repository runs the
// UPDATE in autocommit mode; the previous code used a unit of work and then
// called Rollback(), so the expiry never persisted.
func expirePlusSubscriptions(ctx context.Context, r *repos) (int, error) {
	if r.plusRepo == nil {
		return 0, nil
	}
	return r.plusRepo.ExpireEnded(ctx, time.Now().UTC())
}

// auditCutoff — G7.3: rows older than AUDIT_RETENTION_DAYS (default 180)
// become eligible for archival into audit_logs_archive.
func auditCutoff() time.Time {
	days := 180
	if v := os.Getenv("AUDIT_RETENTION_DAYS"); v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil && n > 0 {
			days = n
		}
	}
	return time.Now().UTC().AddDate(0, 0, -days)
}
