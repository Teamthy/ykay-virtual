// Types for the booking + escrow payment flow (Phase 3).
// Mirrors api/openapi.yaml - regenerate from the contract when it changes.

export type OrderStatus = "PENDING" | "PAID" | "FAILED" | "REFUNDED" | "CANCELLED";

export type OrderItem = {
  item_type: "COHORT" | "PRIVATE_PACKAGE" | "PRODUCT" | "FEE";
  reference_id: string;
  description?: string;
  quantity: number;
  total_price: number;
};

export type Order = {
  id: string;
  order_number: string;
  status: OrderStatus;
  subtotal: number;
  discount_amount: number;
  total_amount: number;
  currency: string;
  created_at: string;
  items: OrderItem[];
};

export type BookingResponse = {
  order: Order;
  enrollment_id?: string;
  package_id?: string;
  replayed?: boolean;
  payment_required: boolean;
};

export type PaymentProvider = "PAYSTACK" | "FLUTTERWAVE";

export type InitiatePaymentResponse = {
  payment_id: string;
  order_number: string;
  provider: PaymentProvider;
  provider_reference: string;
  amount: number;
  currency: string;
  payment_link: string;
  status: string;
};

export type WebhookResult = {
  processed: boolean;
  duplicate?: boolean;
  ignored?: boolean;
  reason?: string;
  payment_id?: string;
};

/**
 * What to do with the order a booking call returned.
 *
 * The server answers an idempotency-key replay with the ORIGINAL order and
 * payment_required=false - but a replayed order is not necessarily a paid
 * one: if payment initiation failed after the order was created, the retry
 * replays a still-PENDING order that has never been charged. Decide from the
 * order status, never from the replay flag:
 *
 *   pay   - PENDING: initiate (or re-open) payment for this order
 *   paid  - PAID: nothing to charge; point at the receipt
 *   dead  - FAILED / CANCELLED / REFUNDED: this order can never be paid;
 *           the caller must start a fresh booking (new idempotency key)
 */
export type BookingNextAction = "pay" | "paid" | "dead";

export function nextActionForBooking(booking: Pick<BookingResponse, "order">): BookingNextAction {
  switch (booking.order.status) {
    case "PENDING":
      return "pay";
    case "PAID":
      return "paid";
    default:
      return "dead";
  }
}
