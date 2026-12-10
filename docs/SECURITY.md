# YK-Virtual security model

## Authentication

- Passwords: bcrypt, min 8 chars, letter + digit, max 72.
- Email/password login requires `ACTIVE` (email verified). PENDING users must verify first.
- Login codes prove email ownership and activate PENDING accounts.
- Sessions: 32-byte random token, SHA-256 stored, httpOnly cookie (web) or Bearer (mobile).
- Platform admins (`SUPER_ADMIN`, `ACADEMIC_ADMIN`) require emailed MFA before a session is issued.
- OTP/MFA codes are never written to production logs.
- Password change requires the current password and rotates every session.

## Authorization

- Self-service roles: STUDENT, PARENT, TUTOR only.
- `IsAdmin` is SUPER_ADMIN + ACADEMIC_ADMIN only.
- Object-level checks on payments, LMS, chat, messaging.

## Payments

- Webhooks HMAC-verified; unique provider reference; amount reconciliation.
- Gateway refund is attempted before marking an order refunded.
- Production refuses refunds if no payment secret is configured.

## Operators

- Do not seed production from `seed-admins.sql` with published hashes.
- Supply bcrypt hashes via session settings; rotate after first login.
- Cookie `Domain` must be your custom domain (e.g. `virtual.ykaycollege.com`). Never `.vercel.app` (public suffix).

## Hardening rules (do not regress)

These were added in the production-readiness pass. Each closes a real hole;
tests named below fail if the rule is removed.

- **One-time codes are guess-limited.** Five wrong login or MFA codes lock the
  account's code sign-in and invalidate outstanding codes
  (`auth_hardening_test.go`).
- **Admins sign in with password + MFA only.** Login codes, Google and College
  SSO are refused for `SUPER_ADMIN` / `ACADEMIC_ADMIN`, so a mailbox takeover
  is not an admin takeover.
- **No pre-registration hijack.** When an email is proven by a federated
  provider or login code, an older *unverified* password account on that email
  has its password replaced and sessions revoked before it is adopted.
- **Cross-site writes are refused.** `middleware.OriginGuard` rejects unsafe
  methods whose `Origin` is not allow-listed or same-host
  (`origin_guard_test.go`). New browser clients must be added to
  `ALLOWED_ORIGINS`.
- **Client IP is not caller-controlled.** Use `BFF_SHARED_SECRET` (web proxy)
  and `TRUSTED_PROXY_HOPS` / `TRUST_CF_IP` (edge). If Redis is down the
  limiter falls back to an in-process limiter; it never fails open.
- **Paid content requires a CONFIRMED enrolment** — a pending (unpaid)
  enrolment unlocks nothing.
- **Tutors act only on their own learners.** Grading, progress reports,
  diagnostics and cohort-targeted exams check a teaching link; authoring
  requires an APPROVED tutor profile.
- **Institution managers cannot self-serve entitlements.** Seat capacity is
  platform-admin only, seats go to existing members, roster links require the
  learner or guardian to be a member, and only an owner can change an owner.
- **Uploads are content-sniffed** against the declared type before storage.

## Reporting

Email security@ykaycollege.com (or the ops owner) for vulnerabilities.
