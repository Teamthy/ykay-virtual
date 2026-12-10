package postgres

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"ykay-virtual/internal/domain"
	"ykay-virtual/internal/domain/payment"
	"ykay-virtual/internal/domain/plus"
	"ykay-virtual/internal/domain/practice"
)

// Real-Postgres checks for the money / data-integrity fixes (H1, H2, H4, M4,
// M5, M6, M11, M12, M13): the SQL, constraints and row-lock behaviour that
// the in-memory repositories cannot prove.
//
// Runs only when YK_TEST_DATABASE_URL points at a MIGRATED SCRATCH database
// (never a real one — rows are inserted and left behind):
//
//	YK_TEST_DATABASE_URL='postgres://…/ykmoney?sslmode=disable' go test ./internal/repository/postgres/

func pgTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("YK_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("YK_TEST_DATABASE_URL not set")
	}
	pg, err := New(dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { pg.Close() })
	return pg.DB()
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("exec %q: %v", strings.Join(strings.Fields(q), " "), err)
	}
}

func pgUser(t *testing.T, db *sql.DB) uuid.UUID {
	t.Helper()
	id := uuid.New()
	mustExec(t, db, `INSERT INTO users (id, email, password_hash) VALUES ($1,$2,'x')`, id, "t-"+id.String()+"@example.test")
	return id
}

func pgTutor(t *testing.T, db *sql.DB) uuid.UUID {
	t.Helper()
	id := uuid.New()
	mustExec(t, db, `INSERT INTO tutor_profiles (id, user_id, slug, display_name) VALUES ($1,$2,$3,'T')`,
		id, pgUser(t, db), "t-"+id.String())
	return id
}

func pgCohort(t *testing.T, db *sql.DB, tutor *uuid.UUID) uuid.UUID {
	t.Helper()
	prog, id := uuid.New(), uuid.New()
	mustExec(t, db, `INSERT INTO programmes (id, title, slug) VALUES ($1,'P',$2)`, prog, "p-"+prog.String())
	mustExec(t, db, `INSERT INTO cohorts (id, programme_id, title, slug, tutor_profile_id, start_date, end_date, fee)
		VALUES ($1,$2,'C',$3,$4, CURRENT_DATE, CURRENT_DATE + 30, 75000)`, id, prog, "c-"+id.String(), uuidArgOrNil(tutor))
	return id
}

func pgOrder(t *testing.T, db *sql.DB, user uuid.UUID, status payment.OrderStatus, currency string) *payment.Order {
	t.Helper()
	o := &payment.Order{ParentUserID: user, Status: status, Subtotal: 75000, TotalAmount: 75000, Currency: currency}
	if err := NewOrderRepo(db).Create(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	return o
}

func pgPayment(t *testing.T, db *sql.DB, orderID uuid.UUID) uuid.UUID {
	t.Helper()
	id := uuid.New()
	mustExec(t, db, `INSERT INTO payments (id, order_id, provider, provider_reference, amount, status)
		VALUES ($1,$2,'PAYSTACK',$3,75000,'SUCCESS')`, id, orderID, "ref-"+id.String())
	return id
}

// ---------------------------------------------------------------- H2 ----

func TestPG_OrderItemAcceptsPlusSubscription(t *testing.T) {
	db := pgTestDB(t)
	ctx := context.Background()
	o := pgOrder(t, db, pgUser(t, db), payment.OrderPending, "NGN")
	repo := NewOrderRepo(db)
	for _, typ := range []string{"PLUS_SUBSCRIPTION", "COHORT", "PRIVATE_PACKAGE"} {
		err := repo.CreateItem(ctx, &payment.OrderItem{OrderID: o.ID, ItemType: typ, ReferenceID: uuid.New(),
			Quantity: 1, UnitPrice: 52500, TotalPrice: 52500})
		if err != nil {
			t.Fatalf("item_type %s must be accepted by order_items_item_type_check: %v", typ, err)
		}
	}
	// The CHECK is still there for junk.
	err := repo.CreateItem(ctx, &payment.OrderItem{OrderID: o.ID, ItemType: "NOT_A_TYPE", ReferenceID: uuid.New(),
		Quantity: 1, UnitPrice: 1, TotalPrice: 1})
	if err == nil {
		t.Fatal("unknown item_type must still be rejected")
	}
}

// ---------------------------------------------------------------- H1 ----

func TestPG_ListPaidOrderIDsMissingHold(t *testing.T) {
	db := pgTestDB(t)
	ctx := context.Background()
	user, tutor := pgUser(t, db), pgTutor(t, db)
	withTutor, noTutor := pgCohort(t, db, &tutor), pgCohort(t, db, nil)
	orders, escrow := NewOrderRepo(db), NewEscrowHoldRepo(db)
	mk := func(status payment.OrderStatus, cohort uuid.UUID) uuid.UUID {
		o := pgOrder(t, db, user, status, "NGN")
		if err := orders.CreateItem(ctx, &payment.OrderItem{OrderID: o.ID, ItemType: "COHORT", ReferenceID: cohort,
			Quantity: 1, UnitPrice: 75000, TotalPrice: 75000}); err != nil {
			t.Fatal(err)
		}
		return o.ID
	}
	missing := mk(payment.OrderPaid, withTutor)    // ← the one to backfill
	pending := mk(payment.OrderPending, withTutor) // not paid
	orphan := mk(payment.OrderPaid, noTutor)       // still no tutor
	held := mk(payment.OrderPaid, withTutor)       // already has a hold
	if err := escrow.Create(ctx, &payment.EscrowHold{OrderID: held, PaymentID: pgPayment(t, db, held),
		TutorProfileID: tutor, Amount: 75000, Status: payment.EscrowHeld}); err != nil {
		t.Fatal(err)
	}

	got, err := escrow.ListPaidOrderIDsMissingHold(ctx, &withTutor, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != missing {
		t.Fatalf("cohort-scoped: want [%s], got %v (pending=%s orphan=%s held=%s)", missing, got, pending, orphan, held)
	}
	if got, err = escrow.ListPaidOrderIDsMissingHold(ctx, &noTutor, 50); err != nil || len(got) != 0 {
		t.Fatalf("tutorless cohort must yield nothing: %v %v", got, err)
	}
	// Global sweep (nil cohort) sees it too.
	all, err := escrow.ListPaidOrderIDsMissingHold(ctx, nil, 10000)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[uuid.UUID]bool{}
	for _, id := range all {
		seen[id] = true
	}
	if !seen[missing] || seen[pending] || seen[orphan] || seen[held] {
		t.Fatalf("global sweep wrong: missing=%v pending=%v orphan=%v held=%v", seen[missing], seen[pending], seen[orphan], seen[held])
	}
	// Assigning the tutor later makes the orphan visible.
	mustExec(t, db, `UPDATE cohorts SET tutor_profile_id = $2 WHERE id = $1`, noTutor, tutor)
	if got, err = escrow.ListPaidOrderIDsMissingHold(ctx, &noTutor, 50); err != nil || len(got) != 1 || got[0] != orphan {
		t.Fatalf("after assignment want [%s], got %v %v", orphan, got, err)
	}
}

// ---------------------------------------------------------------- M4 ----

func pgPayout(t *testing.T, db *sql.DB) *payment.Payout {
	t.Helper()
	user, tutor := pgUser(t, db), pgTutor(t, db)
	o := pgOrder(t, db, user, payment.OrderPaid, "NGN")
	h := &payment.EscrowHold{OrderID: o.ID, PaymentID: pgPayment(t, db, o.ID), TutorProfileID: tutor,
		Amount: 75000, Status: payment.EscrowReleased}
	if err := NewEscrowHoldRepo(db).Create(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	p := &payment.Payout{TutorProfileID: tutor, EscrowHoldID: h.ID, Amount: 60000, Currency: "NGN", Status: payment.PayoutPending}
	if err := NewPayoutRepo(db).Create(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPG_PayoutTransitionIsCompareAndSet(t *testing.T) {
	db := pgTestDB(t)
	ctx := context.Background()
	repo := NewPayoutRepo(db)
	p := pgPayout(t, db)

	// 16 workers race PENDING → PROCESSING: exactly one wins.
	var wins int32
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := repo.TransitionStatus(ctx, p.ID, []payment.PayoutStatus{payment.PayoutPending},
				payment.PayoutProcessing, nil, nil, nil)
			if err != nil {
				t.Error(err)
			}
			if ok {
				atomic.AddInt32(&wins, 1)
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("%d workers claimed the same payout, want 1", wins)
	}

	// → FAILED with a reason; visible through GetByID and ListByStatus.
	reason := "Account number is invalid"
	if ok, err := repo.TransitionStatus(ctx, p.ID, []payment.PayoutStatus{payment.PayoutPending, payment.PayoutProcessing},
		payment.PayoutFailed, nil, nil, &reason); err != nil || !ok {
		t.Fatalf("→FAILED ok=%v err=%v", ok, err)
	}
	got, err := repo.GetByID(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != payment.PayoutFailed || got.FailureReason == nil || *got.FailureReason != reason {
		t.Fatalf("failed payout not recorded: %+v", got)
	}
	// A late "success" for a payout that is not in flight must not apply.
	ref, now := "TRF_late", time.Now()
	if ok, _ := repo.TransitionStatus(ctx, p.ID, []payment.PayoutStatus{payment.PayoutProcessing},
		payment.PayoutPaid, &ref, &now, nil); ok {
		t.Fatal("CAS must refuse a transition from a status the row is not in")
	}
	// FAILED → PAID (manual confirmation) clears the reason, keeps ref + time.
	if ok, err := repo.TransitionStatus(ctx, p.ID, []payment.PayoutStatus{payment.PayoutFailed},
		payment.PayoutPaid, &ref, &now, nil); err != nil || !ok {
		t.Fatalf("FAILED→PAID ok=%v err=%v", ok, err)
	}
	got, _ = repo.GetByID(ctx, p.ID)
	if got.Status != payment.PayoutPaid || got.FailureReason != nil || got.ProviderReference == nil ||
		*got.ProviderReference != ref || got.ProcessedAt == nil {
		t.Fatalf("paid payout wrong: %+v", got)
	}
}

func TestPG_BeginTransferAttempt(t *testing.T) {
	db := pgTestDB(t)
	ctx := context.Background()
	repo := NewPayoutRepo(db)
	p := pgPayout(t, db)

	// Double click: one claim.
	var wins int32
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			attempt, ok, err := repo.BeginTransferAttempt(ctx, p.ID)
			if err != nil {
				t.Error(err)
			}
			if ok {
				atomic.AddInt32(&wins, 1)
				if attempt != 1 {
					t.Errorf("first attempt number = %d, want 1", attempt)
				}
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("%d concurrent transfer claims succeeded, want 1", wins)
	}
	got, _ := repo.GetByID(ctx, p.ID)
	if got.Status != payment.PayoutProcessing || got.TransferAttempts != 1 {
		t.Fatalf("after claim: %+v", got)
	}
	if ref := got.TransferReference(got.TransferAttempts); ref != p.ID.String() {
		t.Fatalf("attempt 1 reference = %q", ref)
	}

	// Outcome unknown (network error) → reverted to PENDING → same attempt
	// number, hence the same provider reference (provider-side idempotency).
	if ok, _ := repo.TransitionStatus(ctx, p.ID, []payment.PayoutStatus{payment.PayoutProcessing}, payment.PayoutPending, nil, nil, nil); !ok {
		t.Fatal("revert failed")
	}
	if attempt, ok, err := repo.BeginTransferAttempt(ctx, p.ID); err != nil || !ok || attempt != 1 {
		t.Fatalf("re-submit of an unknown-outcome attempt: attempt=%d ok=%v err=%v", attempt, ok, err)
	}
	// Definitively FAILED → next claim is attempt 2 with a fresh reference.
	reason := "declined"
	repo.TransitionStatus(ctx, p.ID, []payment.PayoutStatus{payment.PayoutProcessing}, payment.PayoutFailed, nil, nil, &reason)
	attempt, ok, err := repo.BeginTransferAttempt(ctx, p.ID)
	if err != nil || !ok || attempt != 2 {
		t.Fatalf("retry after FAILED: attempt=%d ok=%v err=%v", attempt, ok, err)
	}
	got, _ = repo.GetByID(ctx, p.ID)
	if got.FailureReason != nil || got.TransferReference(attempt) != p.ID.String()+"-r2" {
		t.Fatalf("retry state wrong: %+v", got)
	}

	// Awaiting an OTP: not claimable; found by transfer code.
	code := "TRF_" + uuid.NewString()
	if err := repo.SetTransferMeta(ctx, p.ID, &code, true); err != nil {
		t.Fatal(err)
	}
	repo.TransitionStatus(ctx, p.ID, []payment.PayoutStatus{payment.PayoutProcessing}, payment.PayoutPending, nil, nil, nil)
	if _, ok, _ := repo.BeginTransferAttempt(ctx, p.ID); ok {
		t.Fatal("a payout waiting on its OTP must not start a second transfer")
	}
	byCode, err := repo.GetByTransferCode(ctx, code)
	if err != nil || byCode.ID != p.ID {
		t.Fatalf("GetByTransferCode: %v %v", byCode, err)
	}
	if _, err := repo.GetByTransferCode(ctx, "TRF_missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown transfer code: %v", err)
	}
	// PAID is terminal for claims.
	repo.TransitionStatus(ctx, p.ID, []payment.PayoutStatus{payment.PayoutPending}, payment.PayoutPaid, nil, nil, nil)
	if _, ok, _ := repo.BeginTransferAttempt(ctx, p.ID); ok {
		t.Fatal("a PAID payout must never be claimable")
	}
}

// ---------------------------------------------------------------- M5 ----

func TestPG_CouponClaimReleaseReclaim(t *testing.T) {
	db := pgTestDB(t)
	ctx := context.Background()
	repo := NewCouponRepo(db)
	c := &payment.Coupon{Code: "T" + strings.ToUpper(uuid.NewString()[:12]), DiscountType: payment.CouponPercent,
		DiscountValue: 10, Currency: "NGN", UsageLimit: 5, PerUserLimit: 1, IsActive: true}
	if err := repo.Create(ctx, c); err != nil {
		t.Fatal(err)
	}

	// 60 concurrent checkouts, limit 5.
	var wins int32
	var wg sync.WaitGroup
	for i := 0; i < 60; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := repo.ClaimUsage(ctx, c.ID)
			if err != nil {
				t.Error(err)
			}
			if ok {
				atomic.AddInt32(&wins, 1)
			}
		}()
	}
	wg.Wait()
	got, _ := repo.GetByID(ctx, c.ID)
	if wins != 5 || got.UsedCount != 5 {
		t.Fatalf("claims=%d used_count=%d, want 5/5 (usage_limit oversold)", wins, got.UsedCount)
	}

	// Release / reclaim follow the order.
	mustExec(t, db, `UPDATE coupons SET used_count = 1 WHERE id = $1`, c.ID)
	user := pgUser(t, db)
	o := pgOrder(t, db, user, payment.OrderPending, "USD")
	if err := repo.RecordRedemption(ctx, c.ID, user, o.ID, 7500); err != nil {
		t.Fatal(err)
	}
	if cur, err := repo.OrderCurrency(ctx, o.ID); err != nil || cur != "USD" {
		t.Fatalf("OrderCurrency = %q %v", cur, err)
	}
	if n, _ := repo.CountUserRedemptions(ctx, c.ID, user); n != 1 {
		t.Fatalf("user redemptions = %d", n)
	}
	if n, err := repo.ReleaseByOrder(ctx, o.ID); err != nil || n != 1 {
		t.Fatalf("release: n=%d err=%v", n, err)
	}
	if n, err := repo.ReleaseByOrder(ctx, o.ID); err != nil || n != 0 {
		t.Fatalf("second release must be a no-op: n=%d err=%v", n, err)
	}
	got, _ = repo.GetByID(ctx, c.ID)
	if n, _ := repo.CountUserRedemptions(ctx, c.ID, user); got.UsedCount != 0 || n != 0 {
		t.Fatalf("after release used_count=%d user=%d, want 0/0", got.UsedCount, n)
	}
	if n, err := repo.ReclaimByOrder(ctx, o.ID); err != nil || n != 1 {
		t.Fatalf("reclaim: n=%d err=%v", n, err)
	}
	if n, err := repo.ReclaimByOrder(ctx, o.ID); err != nil || n != 0 {
		t.Fatalf("second reclaim must be a no-op: n=%d err=%v", n, err)
	}
	got, _ = repo.GetByID(ctx, c.ID)
	if n, _ := repo.CountUserRedemptions(ctx, c.ID, user); got.UsedCount != 1 || n != 1 {
		t.Fatalf("after reclaim used_count=%d user=%d, want 1/1", got.UsedCount, n)
	}
	// used_count never goes below zero even if the counter drifted.
	mustExec(t, db, `UPDATE coupons SET used_count = 0 WHERE id = $1`, c.ID)
	if _, err := repo.ReleaseByOrder(ctx, o.ID); err != nil {
		t.Fatal(err)
	}
	got, _ = repo.GetByID(ctx, c.ID)
	if got.UsedCount != 0 {
		t.Fatalf("used_count = %d, must floor at 0", got.UsedCount)
	}
	// Orders without a redemption: nothing happens, no error.
	if n, err := repo.ReleaseByOrder(ctx, uuid.New()); err != nil || n != 0 {
		t.Fatalf("release unknown order: %d %v", n, err)
	}
}

// ---------------------------------------------------------------- M6 ----

func TestPG_InsertPlanIfMissingKeepsAdminChanges(t *testing.T) {
	db := pgTestDB(t)
	ctx := context.Background()
	repo := NewPlusRepo(db)
	code := "T_" + uuid.NewString()[:8]
	t.Cleanup(func() { db.Exec(`DELETE FROM subscription_plans WHERE code = $1`, code) })
	seed := &plus.Plan{Code: code, Name: "Seed", Billing: "MONTHLY", Price: 52500, Currency: "NGN", IsActive: true}
	if err := repo.InsertPlanIfMissing(ctx, seed); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `UPDATE subscription_plans SET price = 39999, is_active = FALSE WHERE code = $1`, code)
	if err := repo.InsertPlanIfMissing(ctx, seed); err != nil { // next boot
		t.Fatal(err)
	}
	p, err := repo.GetPlanByCode(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	if p.Price != 39999 || p.IsActive {
		t.Fatalf("boot seeding overwrote an admin change: price=%v active=%v", p.Price, p.IsActive)
	}
}

// ---------------------------------------------------------------- H4 ----

func pgExam(t *testing.T, repo *PracticeExamRepo) *practice.Exam {
	t.Helper()
	e := &practice.Exam{ID: uuid.New(), TutorID: uuid.New(), Subject: "Maths", Title: "Mock", DurationMinutes: 30,
		PassingScore: 50, Status: practice.StatusActive}
	for i, txt := range []string{"Q1", "Q2", "Q3"} {
		e.Questions = append(e.Questions, practice.Question{ID: uuid.New(), ExamID: e.ID, Position: i + 1,
			Text: txt, Options: []string{"a", "b", "c", "d"}, CorrectIndex: 1})
	}
	if err := repo.CreateExam(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	return e
}

func editOf(e *practice.Exam, texts ...string) *practice.Exam {
	c := *e
	c.Questions = nil
	for i, txt := range texts {
		c.Questions = append(c.Questions, practice.Question{Position: i + 1, Text: txt,
			Options: []string{"a", "b", "c", "d"}, CorrectIndex: 1})
	}
	return &c
}

func TestPG_PracticeExamUpdateKeepsIDsAndGuardsAttempts(t *testing.T) {
	db := pgTestDB(t)
	ctx := context.Background()
	repo := NewPracticeExamRepo(db)
	e := pgExam(t, repo)
	ids := []uuid.UUID{e.Questions[0].ID, e.Questions[1].ID, e.Questions[2].ID}

	// Wording edit without client ids: ids are kept (matched by position).
	upd := editOf(e, "Q1 fixed", "Q2", "Q3")
	if err := repo.UpdateExam(ctx, upd); err != nil {
		t.Fatal(err)
	}
	stored, err := repo.GetExam(ctx, e.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i := range ids {
		if stored.Questions[i].ID != ids[i] {
			t.Fatalf("question %d id changed on edit: %s → %s", i+1, ids[i], stored.Questions[i].ID)
		}
	}
	if stored.Questions[0].Text != "Q1 fixed" {
		t.Fatalf("text not updated: %q", stored.Questions[0].Text)
	}
	// Before any attempt a structural edit is fine: drop Q3, add Q4.
	if err := repo.UpdateExam(ctx, editOf(e, "Q1", "Q2")); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateExam(ctx, editOf(e, "Q1", "Q2", "Q3 new")); err != nil {
		t.Fatal(err)
	}
	stored, _ = repo.GetExam(ctx, e.ID)
	if len(stored.Questions) != 3 || stored.Questions[0].ID != ids[0] || stored.Questions[1].ID != ids[1] {
		t.Fatalf("structural edit before attempts went wrong: %+v", stored.Questions)
	}

	// A student starts.
	a := &practice.Attempt{ID: uuid.New(), ExamID: e.ID, StudentID: uuid.New(),
		StartedAt: time.Now(), ExpiresAt: time.Now().Add(30 * time.Minute)}
	if err := repo.CreateAttempt(ctx, a); err != nil {
		t.Fatal(err)
	}
	// Structural edits are now refused, atomically.
	bad := editOf(e, "Q1 CHANGED", "Q2")
	err = repo.UpdateExam(ctx, bad)
	if !errors.Is(err, practice.ErrExamHasAttempts) || !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("structural edit after attempt: want ErrExamHasAttempts, got %v", err)
	}
	after, _ := repo.GetExam(ctx, e.ID)
	if len(after.Questions) != 3 || after.Questions[0].Text != "Q1" {
		t.Fatalf("refused edit must change nothing (rolled back): %+v", after.Questions)
	}
	wrongKey := editOf(e, "Q1", "Q2", "Q3 new")
	wrongKey.Questions[2].CorrectIndex = 3
	if err := repo.UpdateExam(ctx, wrongKey); !errors.Is(err, practice.ErrExamHasAttempts) {
		t.Fatalf("answer-key change after attempt: %v", err)
	}
	// Wording + metadata still editable; ids unchanged.
	ok := editOf(e, "Q1 reworded", "Q2", "Q3 new")
	ok.Title = "Mock (revised)"
	if err := repo.UpdateExam(ctx, ok); err != nil {
		t.Fatal(err)
	}
	final, _ := repo.GetExam(ctx, e.ID)
	if final.Title != "Mock (revised)" || final.Questions[0].Text != "Q1 reworded" ||
		final.Questions[0].ID != after.Questions[0].ID || final.Questions[2].ID != after.Questions[2].ID {
		t.Fatalf("non-structural edit after attempt wrong: %+v", final)
	}
	if err := repo.UpdateExam(ctx, editOf(&practice.Exam{ID: uuid.New()}, "x")); !errors.Is(err, practice.ErrNotFound) {
		t.Fatalf("update of a missing exam: %v", err)
	}
}

func TestPG_PracticeExamDeleteArchivesAndSubmitIsCAS(t *testing.T) {
	db := pgTestDB(t)
	ctx := context.Background()
	repo := NewPracticeExamRepo(db)
	e := pgExam(t, repo)
	a := &practice.Attempt{ID: uuid.New(), ExamID: e.ID, StudentID: uuid.New(),
		StartedAt: time.Now(), ExpiresAt: time.Now().Add(30 * time.Minute)}
	if err := repo.CreateAttempt(ctx, a); err != nil {
		t.Fatal(err)
	}

	// 10 concurrent submits with different scores: one write wins.
	var wins, conflicts int32
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			now, score, passed := time.Now(), i*10, i >= 5
			sub := *a
			sub.SubmittedAt, sub.Score, sub.Passed = &now, &score, &passed
			sub.Answers = map[string]int{e.Questions[0].ID.String(): i % 4}
			switch err := repo.UpdateAttempt(ctx, &sub); {
			case err == nil:
				atomic.AddInt32(&wins, 1)
			case errors.Is(err, practice.ErrAttemptSubmitted):
				atomic.AddInt32(&conflicts, 1)
			default:
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if wins != 1 || conflicts != 9 {
		t.Fatalf("submit wins=%d conflicts=%d, want 1/9 (last-write-wins overwrote a marked attempt)", wins, conflicts)
	}
	first, err := repo.GetAttempt(ctx, a.ID)
	if err != nil || first.Score == nil || first.SubmittedAt == nil {
		t.Fatalf("stored attempt: %+v %v", first, err)
	}
	// A later write cannot change it.
	zero, failed, now := 0, false, time.Now()
	again := *a
	again.SubmittedAt, again.Score, again.Passed, again.Answers = &now, &zero, &failed, map[string]int{}
	if err := repo.UpdateAttempt(ctx, &again); !errors.Is(err, practice.ErrAttemptSubmitted) {
		t.Fatalf("second submit: %v", err)
	}
	kept, _ := repo.GetAttempt(ctx, a.ID)
	if *kept.Score != *first.Score || len(kept.Answers) != 1 {
		t.Fatalf("marked attempt was overwritten: %+v", kept)
	}
	missing := *a
	missing.ID = uuid.New()
	if err := repo.UpdateAttempt(ctx, &missing); !errors.Is(err, practice.ErrAttemptNotFound) {
		t.Fatalf("unknown attempt: %v", err)
	}

	// Delete with attempts ⇒ archived; attempts + questions survive.
	if err := repo.DeleteExam(ctx, e.ID); err != nil {
		t.Fatal(err)
	}
	arch, err := repo.GetExam(ctx, e.ID)
	if err != nil || arch.Status != practice.StatusArchived || len(arch.Questions) != 3 {
		t.Fatalf("attempted exam must be archived, not deleted: %+v %v", arch, err)
	}
	if _, err := repo.GetAttempt(ctx, a.ID); err != nil {
		t.Fatalf("attempt destroyed by exam delete: %v", err)
	}
	active, _ := repo.ListActive(ctx)
	for _, x := range active {
		if x.ID == e.ID {
			t.Fatal("archived exam still listed as active")
		}
	}
	// Delete without attempts ⇒ gone.
	fresh := pgExam(t, repo)
	if err := repo.DeleteExam(ctx, fresh.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.GetExam(ctx, fresh.ID); !errors.Is(err, practice.ErrNotFound) {
		t.Fatalf("unattempted exam should be deleted: %v", err)
	}
}

// --------------------------------------------------------------- M12 ----

func TestPG_AuditArchiveMovesEveryRowExactlyOnce(t *testing.T) {
	db := pgTestDB(t)
	ctx := context.Background()
	repo := NewAuditLogRepo(db)
	// 250 old rows that ALL share one created_at (the tie that lost rows),
	// tagged by a unique target_type, plus 20 recent rows that must stay.
	tag := "t_" + uuid.NewString()[:13]
	old := time.Now().AddDate(-2, 0, 0).UTC().Truncate(time.Second)
	mustExec(t, db, `INSERT INTO audit_logs (action, target_type, target_id, after_json, request_id, created_at)
		SELECT 'UPDATE', $1, gen_random_uuid(), jsonb_build_object('n', g), 'req-' || g, $2
		FROM generate_series(1, 250) g`, tag, old)
	mustExec(t, db, `INSERT INTO audit_logs (action, target_type, created_at)
		SELECT 'UPDATE', $1, NOW() FROM generate_series(1, 20)`, tag)
	var before []string
	rows, err := db.Query(`SELECT id::text FROM audit_logs WHERE target_type = $1 AND created_at = $2`, tag, old)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		rows.Scan(&id)
		before = append(before, id)
	}
	rows.Close()

	cutoff := time.Now().AddDate(-1, 0, 0)
	// Two workers archive at once, in small batches.
	var total int64
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := repo.ArchiveOlderThan(ctx, cutoff, 37)
			if err != nil {
				t.Error(err)
			}
			atomic.AddInt64(&total, n)
		}()
	}
	wg.Wait()
	// SKIP LOCKED can end a worker's loop early; one more pass drains.
	n, err := repo.ArchiveOlderThan(ctx, cutoff, 37)
	if err != nil {
		t.Fatal(err)
	}
	total += n

	count := func(q string, args ...any) int {
		var c int
		if err := db.QueryRow(q, args...).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	if live := count(`SELECT COUNT(*) FROM audit_logs WHERE target_type = $1 AND created_at = $2`, tag, old); live != 0 {
		t.Fatalf("%d old rows left in audit_logs", live)
	}
	if arch := count(`SELECT COUNT(*) FROM audit_logs_archive WHERE target_type = $1`, tag); arch != 250 {
		t.Fatalf("archive holds %d of 250 rows — audit history lost", arch)
	}
	if recent := count(`SELECT COUNT(*) FROM audit_logs WHERE target_type = $1`, tag); recent != 20 {
		t.Fatalf("%d recent rows left, want 20 untouched", recent)
	}
	if total < 250 {
		t.Fatalf("reported %d moved, want ≥ 250", total)
	}
	// Every original id is in the archive with its payload intact.
	for _, id := range before {
		if count(`SELECT COUNT(*) FROM audit_logs_archive WHERE id = $1 AND after_json ? 'n' AND request_id LIKE 'req-%'`, id) != 1 {
			t.Fatalf("row %s missing or damaged in archive", id)
		}
	}
	mustExec(t, db, `DELETE FROM audit_logs_archive WHERE target_type = $1`, tag)
	mustExec(t, db, `DELETE FROM audit_logs WHERE target_type = $1`, tag)
}

// --------------------------------------------------------------- M13 ----

func TestPG_SessionAndAuthTokenRetention(t *testing.T) {
	db := pgTestDB(t)
	ctx := context.Background()
	repo := NewSessionRepo(db)
	user := pgUser(t, db)
	ins := func(expires string, revoked *string) {
		mustExec(t, db, `INSERT INTO sessions (user_id, token_hash, expires_at, revoked_at)
			VALUES ($1, $2, NOW() + $3::interval, CASE WHEN $4::text IS NULL THEN NULL ELSE NOW() + $4::interval END)`,
			user, uuid.NewString(), expires, revoked)
	}
	long, recent := "-40 days", "-2 days"
	ins("-45 days", nil)    // expired long ago        → purge
	ins("-3 days", nil)     // expired recently        → keep (grace)
	ins("10 days", nil)     // live                    → keep
	ins("10 days", &long)   // revoked long ago        → purge
	ins("10 days", &recent) // revoked recently       → keep
	for _, exp := range []string{"-10 days", "-1 day", "1 day"} {
		mustExec(t, db, `INSERT INTO auth_tokens (user_id, purpose, token_hash, expires_at)
			VALUES ($1, 'PASSWORD_RESET', $2, NOW() + $3::interval)`, user, uuid.NewString(), exp)
	}
	left := func(table string) int {
		var c int
		db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE user_id = $1`, user).Scan(&c)
		return c
	}
	if _, err := repo.DeleteExpiredBefore(ctx, time.Now().AddDate(0, 0, -30)); err != nil {
		t.Fatal(err)
	}
	if got := left("sessions"); got != 3 {
		t.Fatalf("sessions left = %d, want 3", got)
	}
	if _, err := repo.PurgeAuthTokensBefore(ctx, time.Now().AddDate(0, 0, -7)); err != nil {
		t.Fatal(err)
	}
	if got := left("auth_tokens"); got != 2 {
		t.Fatalf("auth_tokens left = %d, want 2", got)
	}
}

// --------------------------------------------------------------- M11 ----

func TestPG_FinancialRowsSurviveParentDelete(t *testing.T) {
	db := pgTestDB(t)
	ctx := context.Background()
	user, tutor := pgUser(t, db), pgTutor(t, db)
	o := pgOrder(t, db, user, payment.OrderPaid, "NGN")
	payID := pgPayment(t, db, o.ID)
	h := &payment.EscrowHold{OrderID: o.ID, PaymentID: payID, TutorProfileID: tutor, Amount: 75000, Status: payment.EscrowReleased}
	if err := NewEscrowHoldRepo(db).Create(ctx, h); err != nil {
		t.Fatal(err)
	}
	p := &payment.Payout{TutorProfileID: tutor, EscrowHoldID: h.ID, Amount: 60000, Currency: "NGN", Status: payment.PayoutPaid}
	if err := NewPayoutRepo(db).Create(ctx, p); err != nil {
		t.Fatal(err)
	}
	// Each of these used to CASCADE and silently erase financial history.
	for name, q := range map[string]string{
		"user with orders":          `DELETE FROM users WHERE id = '` + user.String() + `'`,
		"order with payments":       `DELETE FROM orders WHERE id = '` + o.ID.String() + `'`,
		"payment with escrow":       `DELETE FROM payments WHERE id = '` + payID.String() + `'`,
		"escrow hold with payout":   `DELETE FROM escrow_holds WHERE id = '` + h.ID.String() + `'`,
		"tutor with escrow/payouts": `DELETE FROM tutor_profiles WHERE id = '` + tutor.String() + `'`,
	} {
		_, err := db.Exec(q)
		if err == nil {
			t.Fatalf("deleting a %s must be blocked by ON DELETE RESTRICT", name)
		}
		if !strings.Contains(err.Error(), "foreign key") {
			t.Fatalf("%s: unexpected error %v", name, err)
		}
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM payouts WHERE id = $1`, p.ID).Scan(&n)
	if n != 1 {
		t.Fatal("payout row lost")
	}
}
