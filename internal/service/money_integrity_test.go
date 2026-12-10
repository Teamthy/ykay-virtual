package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ykay-virtual/internal/domain"
	"ykay-virtual/internal/domain/booking"
	"ykay-virtual/internal/domain/payment"
	"ykay-virtual/internal/domain/plus"
	"ykay-virtual/internal/domain/practice"
	payment_provider "ykay-virtual/internal/payment"
	"ykay-virtual/internal/repository/memory"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Regression tests for the money / data-integrity audit items (H1, H3, H4,
// M3, M4, M5, M6, M10). They run against the in-memory repositories; the
// Postgres-only behaviour (constraints, row locks, SQL) is covered separately
// by internal/repository/postgres/money_integrity_pg_test.go.

// seedOrderWithAmount — a PENDING cohort order + PENDING payment for `amount`.
func seedOrderWithAmount(t *testing.T, env *testEnv, provider payment.PaymentProvider, reference string, amount float64) (uuid.UUID, uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	order := &payment.Order{
		ParentUserID: env.parent, StudentID: &env.student,
		Status: payment.OrderPending, Subtotal: amount, TotalAmount: amount, Currency: "NGN",
	}
	require.NoError(t, env.store.Orders.Create(ctx, order))
	require.NoError(t, env.store.Orders.CreateItem(ctx, &payment.OrderItem{
		OrderID: order.ID, ItemType: "COHORT", ReferenceID: env.cohort,
		Quantity: 1, UnitPrice: amount, TotalPrice: amount,
	}))
	require.NoError(t, env.store.Enrollments.Create(ctx, &booking.CohortEnrollment{
		CohortID: env.cohort, StudentProfileID: env.student, ParentUserID: env.parent,
		OrderID: &order.ID, Status: booking.EnrollmentPending,
	}))
	// The booking flow reserves the seat when the order is created.
	require.NoError(t, env.store.Cohorts.IncrementEnrolledCount(ctx, env.cohort, 1))
	p := &payment.Payment{
		OrderID: order.ID, Provider: provider, ProviderReference: &reference,
		Amount: amount, Currency: "NGN", Status: payment.PaymentPending,
	}
	require.NoError(t, env.store.Payments.Create(ctx, p))
	_, err := env.store.Wallets.GetOrCreate(ctx, env.parent, "NGN")
	require.NoError(t, err)
	return order.ID, p.ID
}

func webhookBody(event, reference, status string, amount any) []byte {
	data := map[string]any{"reference": reference, "tx_ref": reference}
	if status != "" {
		data["status"] = status
	}
	if amount != nil {
		data["amount"] = amount
	}
	body, _ := json.Marshal(map[string]any{"event": event, "data": data})
	return body
}

func (env *testEnv) paystackHook(t *testing.T, body []byte) (*WebhookResult, error) {
	t.Helper()
	return env.pay.ProcessWebhook(context.Background(), payment.ProviderPaystack, body,
		signPaystack(body, paystackSecret), paystackSecret)
}

// ---------------------------------------------------------------- H3 ----

func TestCheckAmount_IntegerMinorUnits(t *testing.T) {
	s := &PaymentService{}
	for _, c := range []struct {
		expected float64
		kobo     float64
	}{{8192.22, 819222}, {0.29, 29}, {1.15, 115}, {19.99, 1999}, {75000, 7500000}} {
		assert.NoError(t, s.checkAmount(payment.ProviderPaystack, c.kobo, c.expected),
			"paystack %v must reconcile with %v kobo", c.expected, c.kobo)
		assert.Error(t, s.checkAmount(payment.ProviderPaystack, c.kobo-1, c.expected),
			"paystack: one kobo short of %v must NOT reconcile", c.expected)
		assert.Error(t, s.checkAmount(payment.ProviderPaystack, c.kobo+1, c.expected),
			"paystack: one kobo over %v must NOT reconcile", c.expected)
		// Flutterwave reports major units.
		assert.NoError(t, s.checkAmount(payment.ProviderFlutterwave, c.expected, c.expected))
		assert.Error(t, s.checkAmount(payment.ProviderFlutterwave, c.expected-0.01, c.expected),
			"flutterwave: one kobo short of %v must NOT reconcile", c.expected)
	}
	assert.Error(t, s.checkAmount(payment.ProviderPaystack, 0, 10))
}

// ₦8,192.22 is sent to Paystack as 819222 kobo (rounded) and Paystack echoes
// exactly that — the order must settle.
func TestWebhook_SettlesFractionalAmount_8192_22(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	orderID, _ := seedOrderWithAmount(t, env, payment.ProviderPaystack, "YK-H3-1", 8192.22)

	_, err := env.paystackHook(t, webhookBody("charge.success", "YK-H3-1", "success", payment_provider.ToMinorUnits(8192.22)))
	require.NoError(t, err)
	o, _ := env.store.Orders.GetByID(ctx, orderID)
	assert.Equal(t, payment.OrderPaid, o.Status)
}

// ---------------------------------------------------------------- H1 ----

// noTutorEnv — the launch situation: a published cohort with NO tutor.
func noTutorEnv(t *testing.T) *testEnv {
	env := newTestEnv(t)
	c, err := env.store.Cohorts.GetByID(context.Background(), env.cohort)
	require.NoError(t, err)
	c.TutorProfileID = nil
	env.store.Cohorts.Seed(c)
	return env
}

func TestEscrowBackfill_CreatesHoldsWhenTutorAssigned(t *testing.T) {
	env := noTutorEnv(t)
	ctx := context.Background()

	orderID, payID := seedOrderWithAmount(t, env, payment.ProviderPaystack, "YK-H1-1", 75000)
	_, err := env.paystackHook(t, webhookBody("charge.success", "YK-H1-1", "success", 7_500_000))
	require.NoError(t, err)

	// Paid, enrolled — but no tutor ⇒ no hold (this is where money got lost).
	holds, _ := env.store.Escrow.GetByOrderID(ctx, orderID)
	require.Len(t, holds, 0)

	// Sweep before a tutor exists: nothing to do, no error.
	n, err := env.pay.BackfillMissingEscrowHolds(ctx, 100)
	require.NoError(t, err)
	assert.Equal(t, 0, n)

	// Admin assigns the tutor.
	require.NoError(t, env.store.Cohorts.UpdateTutor(ctx, env.cohort, &env.tutor))
	n, err = env.pay.BackfillEscrowHoldsForCohort(ctx, env.cohort)
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	holds, _ = env.store.Escrow.GetByOrderID(ctx, orderID)
	require.Len(t, holds, 1)
	assert.Equal(t, env.tutor, holds[0].TutorProfileID)
	assert.Equal(t, payID, holds[0].PaymentID)
	assert.Equal(t, 75000.0, holds[0].Amount)
	assert.Equal(t, payment.EscrowHeld, holds[0].Status)
	require.NotNil(t, holds[0].ReleaseAt)
	assert.Equal(t, fixedTime.Add(env.pay.HoldPeriod), *holds[0].ReleaseAt, "hold period starts at backfill time")

	// Idempotent: cohort backfill and global sweep both find nothing more.
	n, err = env.pay.BackfillEscrowHoldsForCohort(ctx, env.cohort)
	require.NoError(t, err)
	assert.Equal(t, 0, n)
	n, err = env.pay.BackfillMissingEscrowHolds(ctx, 100)
	require.NoError(t, err)
	assert.Equal(t, 0, n)
	holds, _ = env.store.Escrow.GetByOrderID(ctx, orderID)
	assert.Len(t, holds, 1)

	// And the tutor can now actually be paid.
	payout, err := env.pay.ReleaseEscrow(ctx, holds[0].ID, ReleaseClientConfirm, &env.parent, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, env.tutor, payout.TutorProfileID)
}

func TestEscrowBackfill_ConcurrentRunsCreateOneHold(t *testing.T) {
	env := noTutorEnv(t)
	ctx := context.Background()
	orderID, _ := seedOrderWithAmount(t, env, payment.ProviderPaystack, "YK-H1-2", 75000)
	_, err := env.paystackHook(t, webhookBody("charge.success", "YK-H1-2", "success", 7_500_000))
	require.NoError(t, err)
	require.NoError(t, env.store.Cohorts.UpdateTutor(ctx, env.cohort, &env.tutor))

	var created int64
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := env.pay.BackfillMissingEscrowHolds(ctx, 100)
			assert.NoError(t, err)
			atomic.AddInt64(&created, int64(n))
		}()
	}
	wg.Wait()
	assert.Equal(t, int64(1), created)
	holds, _ := env.store.Escrow.GetByOrderID(ctx, orderID)
	assert.Len(t, holds, 1)
}

func TestEscrowBackfill_SkipsRefundedAndUnpaidOrders(t *testing.T) {
	env := noTutorEnv(t)
	ctx := context.Background()
	unpaid, _ := seedOrderWithAmount(t, env, payment.ProviderPaystack, "YK-H1-3", 75000)
	require.NoError(t, env.store.Cohorts.UpdateTutor(ctx, env.cohort, &env.tutor))
	n, err := env.pay.BackfillMissingEscrowHolds(ctx, 100)
	require.NoError(t, err)
	assert.Equal(t, 0, n, "a PENDING order has no captured money to hold")
	holds, _ := env.store.Escrow.GetByOrderID(ctx, unpaid)
	assert.Len(t, holds, 0)
}

// AssignTutorToCohortAdmin runs the wired backfill.
func TestAssignTutor_RunsEscrowBackfillHook(t *testing.T) {
	env := noTutorEnv(t)
	ctx := context.Background()
	orderID, _ := seedOrderWithAmount(t, env, payment.ProviderPaystack, "YK-H1-4", 75000)
	_, err := env.paystackHook(t, webhookBody("charge.success", "YK-H1-4", "success", 7_500_000))
	require.NoError(t, err)

	admin := NewAdminService(
		memory.NewStatsMemory(), memory.NewAdminBlogMemory(),
		memory.NewInstitutionMemory(), memory.NewReferralMemory(), memory.NewReviewMemory(),
		NewAuditService(env.store.AuditLogs),
	).WithCohortAdmin(env.store.Cohorts, env.store.Lessons).
		WithEscrowBackfill(env.pay.BackfillEscrowHoldsForCohort)

	require.NoError(t, admin.AssignTutorToCohortAdmin(ctx, uuid.New(), env.cohort, env.tutor))
	holds, _ := env.store.Escrow.GetByOrderID(ctx, orderID)
	require.Len(t, holds, 1, "assigning the tutor must create the missing hold")
	assert.Equal(t, env.tutor, holds[0].TutorProfileID)
}

// RefundOrder on an order WITHOUT a hold used to refund the money and leave
// the enrolment CONFIRMED (and the seat taken).
func TestRefundOrder_WithoutHold_ReversesEnrolmentAndSeat(t *testing.T) {
	env := noTutorEnv(t)
	ctx := context.Background()
	fake := &countingProvider{}
	env.pay.providers = map[payment.PaymentProvider]payment_provider.Provider{payment.ProviderPaystack: fake}

	orderID, payID := seedOrderWithAmount(t, env, payment.ProviderPaystack, "YK-H1-5", 75000)
	_, err := env.pay.ProcessWebhook(ctx, payment.ProviderPaystack,
		webhookBody("charge.success", "YK-H1-5", "success", 7_500_000), "sig", "secret")
	require.NoError(t, err)
	enr, _ := env.store.Enrollments.GetByCohortAndStudent(ctx, env.cohort, env.student)
	require.Equal(t, booking.EnrollmentConfirmed, enr.Status)
	c, _ := env.store.Cohorts.GetByID(ctx, env.cohort)
	require.Equal(t, 1, c.EnrolledCount)

	require.NoError(t, env.pay.RefundOrder(ctx, orderID, &env.parent, "requested"))

	o, _ := env.store.Orders.GetByID(ctx, orderID)
	assert.Equal(t, payment.OrderRefunded, o.Status)
	enr, _ = env.store.Enrollments.GetByCohortAndStudent(ctx, env.cohort, env.student)
	assert.Equal(t, booking.EnrollmentRefunded, enr.Status, "enrolment must not stay CONFIRMED after a refund")
	c, _ = env.store.Cohorts.GetByID(ctx, env.cohort)
	assert.Equal(t, 0, c.EnrolledCount, "the seat is released")
	p, _ := env.store.Payments.GetByID(ctx, payID)
	assert.Equal(t, payment.PaymentRefunded, p.Status)
	assert.Equal(t, 1, fake.count())
	w, _ := env.store.Wallets.GetByUserID(ctx, env.parent)
	assert.Equal(t, 0.0, w.Balance, "gateway refund ⇒ no wallet credit")

	// A second refund is a conflict and never reaches the gateway again.
	assert.ErrorIs(t, env.pay.RefundOrder(ctx, orderID, &env.parent, "again"), domain.ErrConflict)
	assert.Equal(t, 1, fake.count())
}

// ---------------------------------------------------------------- M3 ----

func TestRefundOrder_SeatCountFloorsAtZero(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	orderID, _ := seedOrderWithAmount(t, env, payment.ProviderPaystack, "YK-M3-1", 75000)
	_, err := env.paystackHook(t, webhookBody("charge.success", "YK-M3-1", "success", 7_500_000))
	require.NoError(t, err)
	// Simulate a counter that already drifted to 0.
	require.NoError(t, env.store.Cohorts.IncrementEnrolledCount(ctx, env.cohort, -1))

	require.NoError(t, env.pay.RefundOrder(ctx, orderID, &env.parent, "requested"))
	c, _ := env.store.Cohorts.GetByID(ctx, env.cohort)
	assert.Equal(t, 0, c.EnrolledCount, "enrolled_count must never go negative")
}

func TestRefundOrder_WithHold_GatewayOnly_NoWalletCredit(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	fake := &countingProvider{}
	env.pay.providers = map[payment.PaymentProvider]payment_provider.Provider{payment.ProviderPaystack: fake}
	orderID, holdID := settleOrder(t, env, "YK-M3-2")
	require.NoError(t, env.store.Cohorts.IncrementEnrolledCount(ctx, env.cohort, 1)) // seat taken at booking

	require.NoError(t, env.pay.RefundOrder(ctx, orderID, &env.parent, "requested"))

	require.Equal(t, 1, fake.count())
	assert.Equal(t, 75000.0, fake.refunds[0].Amount)
	w, _ := env.store.Wallets.GetByUserID(ctx, env.parent)
	assert.Equal(t, 0.0, w.Balance, "one refund channel only: the gateway")
	h, _ := env.store.Escrow.GetByID(ctx, holdID)
	assert.Equal(t, payment.EscrowRefunded, h.Status)
	c, _ := env.store.Cohorts.GetByID(ctx, env.cohort)
	assert.Equal(t, 0, c.EnrolledCount)
}

// A manually confirmed (bank transfer) payment has no gateway to refund
// through: the money is returned as wallet credit — exactly once.
func TestRefundOrder_ManualPayment_CreditsWalletOnce(t *testing.T) {
	for _, withTutor := range []bool{true, false} {
		t.Run(fmt.Sprintf("tutor=%v", withTutor), func(t *testing.T) {
			env := newTestEnv(t)
			if !withTutor {
				env = noTutorEnv(t)
			}
			ctx := context.Background()
			fake := &countingProvider{}
			env.pay.providers = map[payment.PaymentProvider]payment_provider.Provider{payment.ProviderPaystack: fake}
			orderID, _ := seedOrderWithAmount(t, env, payment.ProviderPaystack, "YK-M3-3", 75000)
			_, err := env.pay.ConfirmManualPayment(ctx, uuid.New(), orderID, nil)
			require.NoError(t, err)

			require.NoError(t, env.pay.RefundOrder(ctx, orderID, &env.parent, "requested"))
			assert.Equal(t, 0, fake.count(), "no gateway charge exists to refund")
			w, _ := env.store.Wallets.GetByUserID(ctx, env.parent)
			assert.Equal(t, 75000.0, w.Balance, "manual payment is returned as wallet credit, once")
			enr, _ := env.store.Enrollments.GetByCohortAndStudent(ctx, env.cohort, env.student)
			assert.Equal(t, booking.EnrollmentRefunded, enr.Status)
		})
	}
}

func TestRefund_DeactivatesPlusAndPrivatePackage(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	planID := uuid.New()
	require.NoError(t, env.store.Plus.UpsertPlan(ctx, &plus.Plan{
		ID: planID, Code: plus.PlanPlus, Name: "Plus", Billing: "MONTHLY", Price: 52500, Currency: "NGN", IsActive: true}))
	plusSvc := NewPlusService(env.store.Plus, NewAuditService(env.store.AuditLogs))
	plusSvc.now = func() time.Time { return fixedTime }
	env.pay.WithPlus(plusSvc)

	pkg := &booking.PrivatePackage{TutorProfileID: env.tutor, Status: booking.PrivatePackagePendingPayment}
	require.NoError(t, env.store.PrivatePkgs.Create(ctx, pkg))

	order := &payment.Order{ParentUserID: env.parent, Status: payment.OrderPending,
		Subtotal: 60000, TotalAmount: 60000, Currency: "NGN"}
	require.NoError(t, env.store.Orders.Create(ctx, order))
	require.NoError(t, env.store.Orders.CreateItem(ctx, &payment.OrderItem{
		OrderID: order.ID, ItemType: "PLUS_SUBSCRIPTION", ReferenceID: planID, Quantity: 1, UnitPrice: 52500, TotalPrice: 52500}))
	require.NoError(t, env.store.Orders.CreateItem(ctx, &payment.OrderItem{
		OrderID: order.ID, ItemType: "PRIVATE_PACKAGE", ReferenceID: pkg.ID, Quantity: 1, UnitPrice: 7500, TotalPrice: 7500}))
	_, err := env.store.Wallets.GetOrCreate(ctx, env.parent, "NGN")
	require.NoError(t, err)

	_, err = env.pay.ConfirmManualPayment(ctx, uuid.New(), order.ID, nil)
	require.NoError(t, err)
	require.True(t, plusSvc.HasActivePlan(ctx, env.parent))
	got, _ := env.store.PrivatePkgs.GetByID(ctx, pkg.ID)
	require.Equal(t, booking.PrivatePackageActive, got.Status)

	require.NoError(t, env.pay.RefundOrder(ctx, order.ID, &env.parent, "requested"))
	assert.False(t, plusSvc.HasActivePlan(ctx, env.parent), "refunded Plus must not keep granting access")
	got, _ = env.store.PrivatePkgs.GetByID(ctx, pkg.ID)
	assert.Equal(t, booking.PrivatePackageCancelled, got.Status)
}

// --------------------------------------------------------------- M10 ----

func TestIsSuccessEvent(t *testing.T) {
	mk := func(event, status string) webhookPayload {
		var p webhookPayload
		p.Event = event
		p.Data.Status = status
		return p
	}
	cases := []struct {
		provider payment.PaymentProvider
		event    string
		status   string
		want     bool
	}{
		{payment.ProviderFlutterwave, "charge.completed", "successful", true},
		{payment.ProviderFlutterwave, "charge.completed", "failed", false}, // the M10 bug
		{payment.ProviderFlutterwave, "charge.completed", "", false},
		{payment.ProviderFlutterwave, "charge.completed", "pending", false},
		{payment.ProviderPaystack, "charge.success", "success", true},
		{payment.ProviderPaystack, "charge.success", "", true},
		{payment.ProviderPaystack, "charge.success", "failed", false},
		{payment.ProviderPaystack, "charge.failed", "failed", false},
		{payment.ProviderPaystack, "invoice.completed", "", false},
		{payment.ProviderPaystack, "transfer.success", "success", false}, // payout event, never a payment
		{payment.ProviderPaystack, "refund.processed", "success", false},
		{payment.ProviderPaystack, "", "success", true},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, isSuccessEvent(c.provider, mk(c.event, c.status)),
			"%s %q status=%q", c.provider, c.event, c.status)
	}
}

const flwHash = "test-secret" // testProviders() configures Flutterwave with this

func TestFlutterwaveWebhook_FailedChargeCompletedDoesNotSettle_ThenSuccessDoes(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	orderID, _ := seedOrderWithAmount(t, env, payment.ProviderFlutterwave, "YK-M10-1", 8192.22)

	// 1) charge.completed with data.status = failed — authenticated by verif-hash.
	failed := webhookBody("charge.completed", "YK-M10-1", "failed", 8192.22)
	res, err := env.pay.ProcessWebhook(ctx, payment.ProviderFlutterwave, failed, flwHash, flwHash)
	require.NoError(t, err)
	assert.True(t, res.Ignored)
	o, _ := env.store.Orders.GetByID(ctx, orderID)
	require.Equal(t, payment.OrderPending, o.Status, "a FAILED charge.completed must not settle the order")

	// 2) the customer retries; the success for the SAME tx_ref must settle
	// (it used to be dropped as already_processed).
	ok := webhookBody("charge.completed", "YK-M10-1", "successful", 8192.22)
	res, err = env.pay.ProcessWebhook(ctx, payment.ProviderFlutterwave, ok, flwHash, flwHash)
	require.NoError(t, err)
	assert.False(t, res.Ignored)
	assert.False(t, res.Duplicate)
	o, _ = env.store.Orders.GetByID(ctx, orderID)
	assert.Equal(t, payment.OrderPaid, o.Status)

	// 3) replay of the success is an idempotent duplicate.
	res, err = env.pay.ProcessWebhook(ctx, payment.ProviderFlutterwave, ok, flwHash, flwHash)
	require.NoError(t, err)
	assert.True(t, res.Duplicate)
}

func TestFlutterwaveWebhook_WrongVerifHashRejected(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	orderID, _ := seedOrderWithAmount(t, env, payment.ProviderFlutterwave, "YK-M10-2", 1000)
	body := webhookBody("charge.completed", "YK-M10-2", "successful", 1000)
	_, err := env.pay.ProcessWebhook(ctx, payment.ProviderFlutterwave, body, "not-the-hash", flwHash)
	require.ErrorIs(t, err, domain.ErrInvalidSignature)
	_, err = env.pay.ProcessWebhook(ctx, payment.ProviderFlutterwave, body, "", "")
	require.ErrorIs(t, err, domain.ErrInvalidSignature, "no configured hash ⇒ nothing authenticates")
	o, _ := env.store.Orders.GetByID(ctx, orderID)
	assert.Equal(t, payment.OrderPending, o.Status)
}

func TestPaystackWebhook_FailedThenSuccessSameReferenceSettles(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	orderID, _ := seedOrderWithAmount(t, env, payment.ProviderPaystack, "YK-M10-3", 75000)

	res, err := env.paystackHook(t, webhookBody("charge.failed", "YK-M10-3", "failed", 7_500_000))
	require.NoError(t, err)
	require.True(t, res.Ignored)

	res, err = env.paystackHook(t, webhookBody("charge.success", "YK-M10-3", "success", 7_500_000))
	require.NoError(t, err)
	assert.False(t, res.Duplicate, "the success after a failure must not be dropped as already processed")
	o, _ := env.store.Orders.GetByID(ctx, orderID)
	assert.Equal(t, payment.OrderPaid, o.Status)
}

func TestPaystackWebhook_EmptySecretRejected(t *testing.T) {
	env := newTestEnv(t)
	seedOrderWithAmount(t, env, payment.ProviderPaystack, "YK-M10-4", 75000)
	body := webhookBody("charge.success", "YK-M10-4", "success", 7_500_000)
	_, err := env.pay.ProcessWebhook(context.Background(), payment.ProviderPaystack, body, signPaystack(body, ""), "")
	require.ErrorIs(t, err, domain.ErrInvalidSignature)
}

// ---------------------------------------------------------------- M4 ----

func transferHook(t *testing.T, env *testEnv, event, reference, code, reason string) *WebhookResult {
	t.Helper()
	data := map[string]any{"reference": reference}
	if code != "" {
		data["transfer_code"] = code
	}
	if reason != "" {
		data["reason"] = reason
	}
	body, _ := json.Marshal(map[string]any{"event": event, "data": data})
	res, err := env.paystackHook(t, body)
	require.NoError(t, err)
	return res
}

func seedPayout(t *testing.T, env *testEnv, status payment.PayoutStatus) *payment.Payout {
	t.Helper()
	p := &payment.Payout{ID: uuid.New(), TutorProfileID: env.tutor, EscrowHoldID: uuid.New(),
		Amount: 30000, Currency: "NGN", Status: status}
	require.NoError(t, env.store.Payouts.Create(context.Background(), p))
	return p
}

func TestTransferWebhook_SuccessMarksProcessingPayoutPaid(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	p := seedPayout(t, env, payment.PayoutProcessing)

	res := transferHook(t, env, "transfer.success", p.ID.String(), "TRF_ok", "")
	assert.Equal(t, "payout_paid", res.Reason)
	got, _ := env.store.Payouts.GetByID(ctx, p.ID)
	assert.Equal(t, payment.PayoutPaid, got.Status)
	require.NotNil(t, got.ProviderReference)
	assert.Equal(t, "TRF_ok", *got.ProviderReference)
	assert.NotNil(t, got.ProcessedAt)

	// Replay: idempotent, still PAID.
	res = transferHook(t, env, "transfer.success", p.ID.String(), "TRF_ok", "")
	assert.True(t, res.Duplicate)
	got, _ = env.store.Payouts.GetByID(ctx, p.ID)
	assert.Equal(t, payment.PayoutPaid, got.Status)
}

func TestTransferWebhook_FailedThenRetryable_AndReversalAfterSuccess(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	// failed → FAILED with reason
	p := seedPayout(t, env, payment.PayoutProcessing)
	res := transferHook(t, env, "transfer.failed", p.ID.String(), "TRF_x", "Account number is invalid")
	assert.Equal(t, "payout_failed", res.Reason)
	got, _ := env.store.Payouts.GetByID(ctx, p.ID)
	assert.Equal(t, payment.PayoutFailed, got.Status)
	require.NotNil(t, got.FailureReason)
	assert.Contains(t, *got.FailureReason, "Account number is invalid")
	assert.Nil(t, got.TransferCode, "transfer state cleared so the payout is claimable again")

	// payable again: a manual bank confirmation is accepted for a FAILED payout
	_, err := env.pay.PayoutSvc.ConfirmBankPayout(ctx, uuid.New(), p.ID, "BANK-REF-1")
	require.NoError(t, err)
	got, _ = env.store.Payouts.GetByID(ctx, p.ID)
	assert.Equal(t, payment.PayoutPaid, got.Status)
	assert.Nil(t, got.FailureReason)

	// success, then the bank reverses it → FAILED (tutor is unpaid again)
	p2 := seedPayout(t, env, payment.PayoutProcessing)
	transferHook(t, env, "transfer.success", p2.ID.String(), "TRF_2", "")
	res = transferHook(t, env, "transfer.reversed", p2.ID.String(), "TRF_2", "reversed by bank")
	assert.Equal(t, "payout_failed", res.Reason, "reversed is a different event for the same reference — must not be deduped")
	got, _ = env.store.Payouts.GetByID(ctx, p2.ID)
	assert.Equal(t, payment.PayoutFailed, got.Status)

	// a late transfer.failed must NOT un-pay a PAID payout
	p3 := seedPayout(t, env, payment.PayoutPaid)
	res = transferHook(t, env, "transfer.failed", p3.ID.String(), "", "late")
	assert.True(t, res.Ignored)
	got, _ = env.store.Payouts.GetByID(ctx, p3.ID)
	assert.Equal(t, payment.PayoutPaid, got.Status)

	// unknown reference is consumed, not an error
	res = transferHook(t, env, "transfer.success", uuid.NewString(), "", "")
	assert.Equal(t, "no_matching_payout", res.Reason)
}

func TestPayoutViaPaystack_PendingStaysProcessing_WebhookSettles_RetryUsesNewReference(t *testing.T) {
	svc, store, admin, _, p := newTransferEnv(t)
	ctx := context.Background()
	rec := &recordingTransfer{fakeTransferProvider: fakeTransferProvider{
		recipientCode: "RCP_x",
		initiate:      payment_provider.TransferResult{Status: payment_provider.TransferPending, TransferCode: "TRF_p1"},
	}}
	svc.WithTransferProvider(rec)

	needsOTP, err := svc.PayoutViaPaystack(ctx, admin, p.ID)
	require.NoError(t, err)
	assert.False(t, needsOTP)
	got, _ := store.Payouts.GetByID(ctx, p.ID)
	assert.Equal(t, payment.PayoutProcessing, got.Status, "a pending bank transfer must not leave the payout PENDING")
	require.Equal(t, []string{p.ID.String()}, rec.refs, "first attempt uses the bare payout id")

	// A second click while in flight is refused and moves no money.
	_, err = svc.PayoutViaPaystack(ctx, admin, p.ID)
	require.ErrorIs(t, err, domain.ErrConflict)
	assert.Len(t, rec.refs, 1)

	// The bank fails the transfer → webhook → FAILED.
	pay := NewPaymentService(memory.NewMemoryUnitOfWorkFactory(store), testProviders(), NewAuditService(store.AuditLogs), store.Escrow)
	body, _ := json.Marshal(map[string]any{"event": "transfer.failed",
		"data": map[string]any{"reference": p.ID.String(), "transfer_code": "TRF_p1", "reason": "insufficient balance"}})
	_, err = pay.ProcessWebhook(ctx, payment.ProviderPaystack, body, signPaystack(body, paystackSecret), paystackSecret)
	require.NoError(t, err)
	got, _ = store.Payouts.GetByID(ctx, p.ID)
	require.Equal(t, payment.PayoutFailed, got.Status)

	// Retry: new reference, and this time the provider settles immediately.
	rec.initiate = payment_provider.TransferResult{Status: payment_provider.TransferSuccess, TransferCode: "TRF_p2"}
	_, err = svc.PayoutViaPaystack(ctx, admin, p.ID)
	require.NoError(t, err)
	require.Len(t, rec.refs, 2)
	assert.Equal(t, p.ID.String()+"-r2", rec.refs[1], "a retry after FAILED needs a fresh provider reference")
	got, _ = store.Payouts.GetByID(ctx, p.ID)
	assert.Equal(t, payment.PayoutPaid, got.Status)

	// A stale webhook for attempt 1 must not touch the paid attempt 2.
	body, _ = json.Marshal(map[string]any{"event": "transfer.reversed",
		"data": map[string]any{"reference": p.ID.String(), "reason": "old attempt"}})
	res, err := pay.ProcessWebhook(ctx, payment.ProviderPaystack, body, signPaystack(body, paystackSecret), paystackSecret)
	require.NoError(t, err)
	assert.Equal(t, "stale_transfer_attempt", res.Reason)
	got, _ = store.Payouts.GetByID(ctx, p.ID)
	assert.Equal(t, payment.PayoutPaid, got.Status)
}

// recordingTransfer records the reference of every InitiateTransfer call.
type recordingTransfer struct {
	fakeTransferProvider
	refs []string
}

func (r *recordingTransfer) InitiateTransfer(ctx context.Context, amount float64, currency, recipientCode, reference, reason string) (payment_provider.TransferResult, error) {
	r.refs = append(r.refs, reference)
	return r.fakeTransferProvider.InitiateTransfer(ctx, amount, currency, recipientCode, reference, reason)
}

func TestTransferReferenceRoundTrip(t *testing.T) {
	p := &payment.Payout{ID: uuid.New()}
	for _, attempt := range []int{1, 2, 3, 12} {
		id, n, ok := payment.ParseTransferReference(p.TransferReference(attempt))
		require.True(t, ok)
		assert.Equal(t, p.ID, id)
		assert.Equal(t, attempt, n)
	}
	_, _, ok := payment.ParseTransferReference("YKAY-20260811-ABC")
	assert.False(t, ok)
	_, _, ok = payment.ParseTransferReference(p.ID.String() + "-rX")
	assert.False(t, ok)
}

// slowPayoutProvider counts transfers per recipient and can fail.
type slowPayoutProvider struct {
	mu    sync.Mutex
	calls map[string]int
	fail  bool
}

func (s *slowPayoutProvider) Transfer(_ float64, _ string, recipientRef string) (string, error) {
	time.Sleep(2 * time.Millisecond) // widen the race window
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.calls == nil {
		s.calls = map[string]int{}
	}
	s.calls[recipientRef]++
	if s.fail {
		return "", errors.New("bank says no")
	}
	return "REF-" + recipientRef, nil
}

// Two workers running the payout batch at once must transfer each payout once.
func TestProcessPendingPayouts_ConcurrentWorkersPayOnce(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	prov := &slowPayoutProvider{}
	env.pay.PayoutSvc.WithProvider(prov)
	var ids []uuid.UUID
	for i := 0; i < 10; i++ {
		p := &payment.Payout{ID: uuid.New(), TutorProfileID: uuid.New(), EscrowHoldID: uuid.New(),
			Amount: 1000, Currency: "NGN", Status: payment.PayoutPending}
		require.NoError(t, env.store.Payouts.Create(ctx, p))
		ids = append(ids, p.ID)
	}
	var paid int64
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := env.pay.PayoutSvc.ProcessPendingPayouts(ctx, 200)
			assert.NoError(t, err)
			atomic.AddInt64(&paid, int64(n))
		}()
	}
	wg.Wait()
	assert.Equal(t, int64(10), paid)
	for recipient, n := range prov.calls {
		assert.Equal(t, 1, n, "recipient %s was transferred %d times", recipient, n)
	}
	assert.Len(t, prov.calls, 10)
	for _, id := range ids {
		p, _ := env.store.Payouts.GetByID(ctx, id)
		assert.Equal(t, payment.PayoutPaid, p.Status)
	}
}

func TestProcessPendingPayouts_ProviderFailureRecordedAsFailed(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	env.pay.PayoutSvc.WithProvider(&slowPayoutProvider{fail: true})
	p := seedPayout(t, env, payment.PayoutPending)
	inFlight := seedPayout(t, env, payment.PayoutPending)
	code := "TRF_inflight"
	require.NoError(t, env.store.Payouts.SetTransferMeta(ctx, inFlight.ID, &code, true))

	n, err := env.pay.PayoutSvc.ProcessPendingPayouts(ctx, 200)
	require.NoError(t, err)
	assert.Equal(t, 0, n)
	got, _ := env.store.Payouts.GetByID(ctx, p.ID)
	assert.Equal(t, payment.PayoutFailed, got.Status, "must not be left stuck in PROCESSING")
	require.NotNil(t, got.FailureReason)
	assert.Contains(t, *got.FailureReason, "bank says no")
	got, _ = env.store.Payouts.GetByID(ctx, inFlight.ID)
	assert.Equal(t, payment.PayoutPending, got.Status, "a payout with a Paystack transfer in flight is not paid a second way")
}

// ---------------------------------------------------------------- M5 ----

func couponEnv(t *testing.T, in CreateCouponInput) (*CouponService, *memory.MemoryStore, *payment.Coupon) {
	t.Helper()
	store := memory.NewMemoryStore()
	svc := NewCouponService(store.Coupons)
	c, err := svc.CreateCoupon(context.Background(), uuid.New(), in)
	require.NoError(t, err)
	return svc, store, c
}

func newOrder(t *testing.T, store *memory.MemoryStore, user uuid.UUID, currency string, total float64) *payment.Order {
	t.Helper()
	o := &payment.Order{ParentUserID: user, Status: payment.OrderPending, Subtotal: total, TotalAmount: total, Currency: currency}
	require.NoError(t, store.Orders.Create(context.Background(), o))
	return o
}

func TestCoupon_ConcurrentRedemptionsRespectUsageLimit(t *testing.T) {
	ctx := context.Background()
	svc, store, c := couponEnv(t, CreateCouponInput{Code: "LAST3", DiscountType: payment.CouponPercent,
		DiscountValue: 10, UsageLimit: 3, PerUserLimit: 0})

	var ok, conflict int64
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			user := uuid.New()
			o := newOrder(t, store, user, "NGN", 1000)
			err := svc.Record(ctx, store.Coupons, c.ID, user, o.ID, 100)
			switch {
			case err == nil:
				atomic.AddInt64(&ok, 1)
			case errors.Is(err, domain.ErrConflict):
				atomic.AddInt64(&conflict, 1)
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()
	assert.Equal(t, int64(3), ok, "exactly usage_limit redemptions may succeed")
	assert.Equal(t, int64(37), conflict)
	got, _ := store.Coupons.GetByID(ctx, c.ID)
	assert.Equal(t, 3, got.UsedCount)
}

func TestCoupon_PerUserLimitEnforcedAtRecord(t *testing.T) {
	ctx := context.Background()
	svc, store, c := couponEnv(t, CreateCouponInput{Code: "ONCE", DiscountType: payment.CouponPercent,
		DiscountValue: 10, PerUserLimit: 1})
	user := uuid.New()
	require.NoError(t, svc.Record(ctx, store.Coupons, c.ID, user, newOrder(t, store, user, "NGN", 1000).ID, 100))
	err := svc.Record(ctx, store.Coupons, c.ID, user, newOrder(t, store, user, "NGN", 1000).ID, 100)
	require.ErrorIs(t, err, domain.ErrConflict)
	got, _ := store.Coupons.GetByID(ctx, c.ID)
	assert.Equal(t, 1, got.UsedCount, "the failed claim must be undone")
}

func TestCoupon_FixedCouponCurrencyMustMatchOrder(t *testing.T) {
	ctx := context.Background()
	svc, store, c := couponEnv(t, CreateCouponInput{Code: "NGN5K", DiscountType: payment.CouponFixed,
		DiscountValue: 5000, Currency: "NGN", PerUserLimit: 0})
	user := uuid.New()
	err := svc.Record(ctx, store.Coupons, c.ID, user, newOrder(t, store, user, "USD", 9000).ID, 5000)
	require.ErrorIs(t, err, domain.ErrInvalidInput, "5000 NGN off must not become 5000 USD off")
	got, _ := store.Coupons.GetByID(ctx, c.ID)
	assert.Equal(t, 0, got.UsedCount)
	require.NoError(t, svc.Record(ctx, store.Coupons, c.ID, user, newOrder(t, store, user, "NGN", 9000).ID, 5000))

	// PERCENT coupons are currency-agnostic.
	pct, err := svc.CreateCoupon(ctx, uuid.New(), CreateCouponInput{Code: "PCT", DiscountType: payment.CouponPercent, DiscountValue: 10, Currency: "NGN"})
	require.NoError(t, err)
	require.NoError(t, svc.Record(ctx, store.Coupons, pct.ID, user, newOrder(t, store, user, "USD", 100).ID, 10))
}

func TestCoupon_ReleasedOnExpiry_ReclaimedOnLatePayment(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	coupons := NewCouponService(env.store.Coupons)
	env.booking.WithCoupons(coupons)
	_, err := coupons.CreateCoupon(ctx, uuid.New(), CreateCouponInput{Code: "ONLY1", DiscountType: payment.CouponPercent,
		DiscountValue: 20, UsageLimit: 1, PerUserLimit: 1})
	require.NoError(t, err)

	res, err := env.booking.CreateCohortBooking(ctx, CreateCohortBookingInput{
		CohortID: env.cohort, ParentUserID: env.parent, StudentID: env.student, CouponCode: "ONLY1",
	})
	require.NoError(t, err)
	require.Equal(t, 60000.0, res.Order.TotalAmount)
	c, _ := env.store.Coupons.GetByCode(ctx, "ONLY1")
	require.Equal(t, 1, c.UsedCount)
	_, _, err = coupons.Validate(ctx, "ONLY1", uuid.NewString(), 75000)
	require.Error(t, err, "exhausted while the checkout is open")

	// The checkout is abandoned and expires → the coupon use comes back.
	n, err := env.booking.ExpireStalePendingEnrollments(ctx, -time.Minute, 100)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	c, _ = env.store.Coupons.GetByCode(ctx, "ONLY1")
	assert.Equal(t, 0, c.UsedCount, "an expired checkout must not burn the coupon")
	used, _ := env.store.Coupons.CountUserRedemptions(ctx, c.ID, env.parent)
	assert.Equal(t, 0, used)
	_, _, err = coupons.Validate(ctx, "ONLY1", uuid.NewString(), 75000)
	assert.NoError(t, err, "usable again by someone else")

	// A late (real) payment revives the cancelled order with its discount →
	// the redemption counts again.
	_, err = env.pay.ConfirmManualPayment(ctx, uuid.New(), res.Order.ID, nil)
	require.NoError(t, err)
	c, _ = env.store.Coupons.GetByCode(ctx, "ONLY1")
	assert.Equal(t, 1, c.UsedCount)
}

// A 100% coupon produces a ₦0 order: it settles without any gateway call.
func TestZeroTotalOrder_AutoSettlesThroughNormalSettlement(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	coupons := NewCouponService(env.store.Coupons)
	env.booking.WithCoupons(coupons)
	_, err := coupons.CreateCoupon(ctx, uuid.New(), CreateCouponInput{Code: "FREE100", DiscountType: payment.CouponPercent,
		DiscountValue: 100, PerUserLimit: 1})
	require.NoError(t, err)
	res, err := env.booking.CreateCohortBooking(ctx, CreateCohortBookingInput{
		CohortID: env.cohort, ParentUserID: env.parent, StudentID: env.student, CouponCode: "FREE100",
	})
	require.NoError(t, err)
	require.Equal(t, 0.0, res.Order.TotalAmount)
	require.Equal(t, payment.OrderPending, res.Order.Status)

	// Only the owner may settle it.
	_, err = env.pay.InitiatePayment(ctx, InitiatePaymentInput{OrderID: res.Order.ID, Provider: payment.ProviderPaystack,
		PayerEmail: "p@x.com", ActorUserID: uuid.New()})
	require.ErrorIs(t, err, domain.ErrForbidden)

	out, err := env.pay.InitiatePayment(ctx, InitiatePaymentInput{OrderID: res.Order.ID, Provider: payment.ProviderPaystack,
		PayerEmail: "p@x.com", ActorUserID: env.parent, CallbackURL: "https://site/receipts/x"})
	require.NoError(t, err)
	assert.Equal(t, payment.PaymentSuccess, out.Payment.Status)
	assert.Equal(t, 0.0, out.Payment.Amount)
	assert.Equal(t, payment.ProviderManual, out.Payment.Provider, "no gateway involved")
	require.NotNil(t, out.Payment.ProviderReference)
	assert.Equal(t, "https://site/receipts/x", out.PaymentLink)

	o, _ := env.store.Orders.GetByID(ctx, res.Order.ID)
	assert.Equal(t, payment.OrderPaid, o.Status)
	enr, _ := env.store.Enrollments.GetByCohortAndStudent(ctx, env.cohort, env.student)
	assert.Equal(t, booking.EnrollmentConfirmed, enr.Status)
	holds, _ := env.store.Escrow.GetByOrderID(ctx, res.Order.ID)
	assert.Len(t, holds, 0, "nothing was captured, so nothing is held or paid out")
	n, err := env.pay.BackfillMissingEscrowHolds(ctx, 100)
	require.NoError(t, err)
	assert.Equal(t, 0, n, "the backfill must not invent a hold for a free order")

	// Settling again is a conflict, not a second settlement.
	_, err = env.pay.InitiatePayment(ctx, InitiatePaymentInput{OrderID: res.Order.ID, Provider: payment.ProviderPaystack,
		PayerEmail: "p@x.com", ActorUserID: env.parent})
	require.ErrorIs(t, err, domain.ErrConflict)
}

func TestZeroTotalOrder_VerifySettles(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	orderID, _ := seedOrderWithAmount(t, env, payment.ProviderPaystack, "YK-M5-Z", 0)
	res, err := env.pay.VerifyOrder(ctx, VerifyOrderInput{OrderID: orderID, ActorUserID: env.parent})
	require.NoError(t, err)
	assert.True(t, res.Settled)
	assert.Equal(t, payment.OrderPaid, res.OrderStatus)
}

// ---------------------------------------------------------------- M6 ----

func TestEnsureDefaultPlans_DoesNotRevertAdminChanges(t *testing.T) {
	ctx := context.Background()
	store := memory.NewMemoryStore()
	svc := NewPlusService(store.Plus, NewAuditService(store.AuditLogs))

	svc.EnsureDefaultPlans(ctx) // fresh DB: seeded
	p, err := store.Plus.GetPlanByCode(ctx, plus.PlanPlus)
	require.NoError(t, err)
	require.Equal(t, 52500.0, p.Price)

	// Admin re-prices one plan and retires another.
	p.Price = 39999
	require.NoError(t, store.Plus.UpsertPlan(ctx, p))
	fam, _ := store.Plus.GetPlanByCode(ctx, plus.PlanPlusFamily)
	fam.IsActive = false
	require.NoError(t, store.Plus.UpsertPlan(ctx, fam))

	svc.EnsureDefaultPlans(ctx) // next API boot
	p, _ = store.Plus.GetPlanByCode(ctx, plus.PlanPlus)
	assert.Equal(t, 39999.0, p.Price, "boot must not reset an admin price change")
	fam, _ = store.Plus.GetPlanByCode(ctx, plus.PlanPlusFamily)
	assert.False(t, fam.IsActive, "boot must not re-activate a retired plan")
}

// ---------------------------------------------------------------- H4 ----

func examEnv(t *testing.T) (*PracticeExamService, *memory.PracticeExamMemory, uuid.UUID, *practice.Exam) {
	t.Helper()
	repo := memory.NewPracticeExamMemory()
	svc := NewPracticeExamService(repo, memory.NewEnrollmentMemory())
	tutorID := uuid.New()
	e, err := svc.CreateExam(context.Background(), tutorID, examInput("Q1", "Q2", "Q3"))
	require.NoError(t, err)
	return svc, repo, tutorID, e
}

func examInput(texts ...string) CreateExamInput {
	in := CreateExamInput{Subject: "Maths", Title: "Mock 1", DurationMinutes: 30, PassingScore: 50}
	for _, txt := range texts {
		in.Questions = append(in.Questions, ExamQuestionInput{Text: txt, Options: []string{"a", "b", "c", "d"}, CorrectIndex: 1})
	}
	return in
}

func TestUpdateExam_KeepsQuestionIDsStable(t *testing.T) {
	svc, _, tutorID, e := examEnv(t)
	ctx := context.Background()
	ids := []uuid.UUID{e.Questions[0].ID, e.Questions[1].ID, e.Questions[2].ID}

	// Wording-only edit, no ids supplied by the client → matched by position.
	upd, err := svc.UpdateExam(ctx, tutorID, e.ID, examInput("Q1 (typo fixed)", "Q2", "Q3"))
	require.NoError(t, err)
	for i := range ids {
		assert.Equal(t, ids[i], upd.Questions[i].ID, "question %d must keep its id across an edit", i+1)
	}
	stored, _ := svc.GetTutorExam(ctx, tutorID, e.ID)
	assert.Equal(t, "Q1 (typo fixed)", stored.Questions[0].Text)
	assert.Equal(t, ids[0], stored.Questions[0].ID)

	// Client-supplied ids win over position: reorder Q3 to the front (allowed
	// while nobody has attempted the exam).
	in := examInput("Q3", "Q1", "Q2")
	in.Questions[0].ID, in.Questions[1].ID, in.Questions[2].ID = ids[2].String(), ids[0].String(), ids[1].String()
	upd, err = svc.UpdateExam(ctx, tutorID, e.ID, in)
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{ids[2], ids[0], ids[1]},
		[]uuid.UUID{upd.Questions[0].ID, upd.Questions[1].ID, upd.Questions[2].ID})

	// An id from another exam is never trusted.
	in = examInput("A", "B", "C")
	foreign := uuid.New()
	in.Questions[0].ID = foreign.String()
	upd, err = svc.UpdateExam(ctx, tutorID, e.ID, in)
	require.NoError(t, err)
	assert.NotEqual(t, foreign, upd.Questions[0].ID)
}

func TestUpdateExam_MidAttemptStudentIsStillGradedCorrectly(t *testing.T) {
	svc, _, tutorID, e := examEnv(t)
	ctx := context.Background()
	student := uuid.New()
	a, err := svc.StartAttempt(ctx, student, e.ID, uuid.New())
	require.NoError(t, err)

	// The tutor fixes a typo while the student is sitting the exam.
	_, err = svc.UpdateExam(ctx, tutorID, e.ID, examInput("Q1 fixed", "Q2", "Q3"))
	require.NoError(t, err)

	// The student submits answers keyed by the ids they were served.
	res, err := svc.SubmitAttempt(ctx, student, a.ID, map[string]int{
		e.Questions[0].ID.String(): 1, e.Questions[1].ID.String(): 1, e.Questions[2].ID.String(): 0,
	})
	require.NoError(t, err)
	assert.Equal(t, 2, res.Correct, "was 0 when every edit minted new question ids")
	assert.Equal(t, 67, res.Score)
}

func TestUpdateExam_StructuralEditRefusedOnceAttemptsExist(t *testing.T) {
	svc, _, tutorID, e := examEnv(t)
	ctx := context.Background()
	_, err := svc.StartAttempt(ctx, uuid.New(), e.ID, uuid.New())
	require.NoError(t, err)

	// remove a question
	_, err = svc.UpdateExam(ctx, tutorID, e.ID, examInput("Q1", "Q2"))
	require.ErrorIs(t, err, practice.ErrExamHasAttempts)
	require.ErrorIs(t, err, domain.ErrConflict, "maps to HTTP 409")
	// add a question
	_, err = svc.UpdateExam(ctx, tutorID, e.ID, examInput("Q1", "Q2", "Q3", "Q4"))
	require.ErrorIs(t, err, practice.ErrExamHasAttempts)
	// change a correct answer
	in := examInput("Q1", "Q2", "Q3")
	in.Questions[1].CorrectIndex = 3
	_, err = svc.UpdateExam(ctx, tutorID, e.ID, in)
	require.ErrorIs(t, err, practice.ErrExamHasAttempts)
	// reorder
	in = examInput("Q2", "Q1", "Q3")
	in.Questions[0].ID, in.Questions[1].ID = e.Questions[1].ID.String(), e.Questions[0].ID.String()
	_, err = svc.UpdateExam(ctx, tutorID, e.ID, in)
	require.ErrorIs(t, err, practice.ErrExamHasAttempts)

	// nothing was changed by the refused edits
	stored, _ := svc.GetTutorExam(ctx, tutorID, e.ID)
	require.Len(t, stored.Questions, 3)
	assert.Equal(t, 1, stored.Questions[1].CorrectIndex)

	// wording / metadata edits are still fine
	in = examInput("Q1 reworded", "Q2", "Q3")
	in.Title = "Mock 1 (revised)"
	upd, err := svc.UpdateExam(ctx, tutorID, e.ID, in)
	require.NoError(t, err)
	assert.Equal(t, "Mock 1 (revised)", upd.Title)
	assert.Equal(t, e.Questions[0].ID, upd.Questions[0].ID)
}

func TestDeleteExam_ArchivesWhenAttemptsExist(t *testing.T) {
	svc, repo, tutorID, e := examEnv(t)
	ctx := context.Background()
	student := uuid.New()
	a, err := svc.StartAttempt(ctx, student, e.ID, uuid.New())
	require.NoError(t, err)
	_, err = svc.SubmitAttempt(ctx, student, a.ID, map[string]int{e.Questions[0].ID.String(): 1})
	require.NoError(t, err)

	require.NoError(t, svc.DeleteExam(ctx, tutorID, e.ID))

	stored, err := repo.GetExam(ctx, e.ID)
	require.NoError(t, err, "an attempted exam is archived, not deleted")
	assert.Equal(t, practice.StatusArchived, stored.Status)
	// The student's result and review survive.
	review, err := svc.GetAttemptReview(ctx, student, a.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, review.Correct)
	attempts, _ := repo.ListAttemptsByStudent(ctx, student, 10)
	assert.Len(t, attempts, 1)
	// …and it is no longer offered to students.
	_, err = svc.StartAttempt(ctx, uuid.New(), e.ID, uuid.New())
	assert.ErrorIs(t, err, practice.ErrNotAvailable)

	// A never-attempted exam is really deleted.
	fresh, err := svc.CreateExam(ctx, tutorID, examInput("X"))
	require.NoError(t, err)
	require.NoError(t, svc.DeleteExam(ctx, tutorID, fresh.ID))
	_, err = repo.GetExam(ctx, fresh.ID)
	assert.ErrorIs(t, err, practice.ErrNotFound)
}

func TestSubmitAttempt_DoubleSubmitNeverOverwrites(t *testing.T) {
	svc, repo, _, e := examEnv(t)
	ctx := context.Background()
	student := uuid.New()
	a, err := svc.StartAttempt(ctx, student, e.ID, uuid.New())
	require.NoError(t, err)
	right := map[string]int{e.Questions[0].ID.String(): 1, e.Questions[1].ID.String(): 1, e.Questions[2].ID.String(): 1}

	first, err := svc.SubmitAttempt(ctx, student, a.ID, right)
	require.NoError(t, err)
	require.Equal(t, 100, first.Score)

	// Repository contract: a second write is a conflict.
	stored, _ := repo.GetAttempt(ctx, a.ID)
	zero, failed := 0, false
	stored.Answers, stored.Score, stored.Passed = map[string]int{}, &zero, &failed
	require.ErrorIs(t, repo.UpdateAttempt(ctx, stored), practice.ErrAttemptSubmitted)

	// Service: a second submit with different answers returns the ORIGINAL
	// marked result and changes nothing.
	second, err := svc.SubmitAttempt(ctx, student, a.ID, map[string]int{})
	require.NoError(t, err)
	assert.Equal(t, 100, second.Score)
	kept, _ := repo.GetAttempt(ctx, a.ID)
	require.NotNil(t, kept.Score)
	assert.Equal(t, 100, *kept.Score)
	assert.Len(t, kept.Answers, 3)
}
