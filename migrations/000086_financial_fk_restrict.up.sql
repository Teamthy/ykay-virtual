-- 000086_financial_fk_restrict — financial records must not be erasable by a
-- cascading delete.
--
-- These foreign keys were ON DELETE CASCADE, so hard-deleting ONE row wiped
-- the money trail behind it:
--   users          → orders → payments → escrow_holds → payouts
--   users/wallets  → wallet_transactions (the append-only ledger, 000081)
--   tutor_profiles → escrow_holds, payouts
--   cohorts        → certificates (issued, verifiable credentials)
-- A single `DELETE FROM users WHERE id = …` (support tooling, a cleanup
-- script, a future "hard purge") would silently destroy paid orders, the
-- escrow/payout history and the wallet journal.
--
-- They become ON DELETE RESTRICT: the delete now FAILS (SQLSTATE 23503) while
-- financial rows still reference the parent. The application never
-- hard-deletes these parents — AccountService.DeleteAccount soft-deletes
-- (status = DELETED) — so normal operation is unaffected; only an accidental
-- or scripted hard delete is stopped.
--
-- The constraints are looked up by (table, column) rather than by name so
-- the migration is correct even where a constraint was created under a
-- different name, and it only touches FKs that are still CASCADE (re-running
-- is a no-op). Not changed on purpose: order_items.order_id (line items are
-- part of the order and cannot outlive it; the order itself is now pinned by
-- payments), coupon_redemptions, wallets.user_id (a wallet with any journal
-- entry is already pinned by wallet_transactions).
DO $$
DECLARE
    r RECORD;
BEGIN
    FOR r IN
        SELECT c.conname,
               format('%I.%I', n.nspname, t.relname) AS tbl,
               pg_get_constraintdef(c.oid)          AS def
        FROM pg_constraint c
        JOIN pg_class t      ON t.oid = c.conrelid
        JOIN pg_namespace n  ON n.oid = t.relnamespace
        JOIN pg_attribute a  ON a.attrelid = c.conrelid AND a.attnum = c.conkey[1]
        WHERE c.contype = 'f'
          AND c.confdeltype = 'c'               -- currently ON DELETE CASCADE
          AND array_length(c.conkey, 1) = 1
          AND n.nspname = current_schema()
          AND (t.relname, a.attname) IN (
              ('orders',              'parent_user_id'),
              ('payments',            'order_id'),
              ('escrow_holds',        'order_id'),
              ('escrow_holds',        'payment_id'),
              ('escrow_holds',        'tutor_profile_id'),
              ('payouts',             'escrow_hold_id'),
              ('payouts',             'tutor_profile_id'),
              ('wallet_transactions', 'user_id'),
              ('wallet_transactions', 'wallet_id'),
              ('certificates',        'cohort_id')
          )
    LOOP
        EXECUTE format('ALTER TABLE %s DROP CONSTRAINT %I', r.tbl, r.conname);
        -- NOT VALID + VALIDATE: the re-check of existing rows runs under a
        -- weaker lock than a plain ADD CONSTRAINT would hold.
        EXECUTE format('ALTER TABLE %s ADD CONSTRAINT %I %s NOT VALID', r.tbl, r.conname,
                       replace(r.def, 'ON DELETE CASCADE', 'ON DELETE RESTRICT'));
        EXECUTE format('ALTER TABLE %s VALIDATE CONSTRAINT %I', r.tbl, r.conname);
    END LOOP;
END $$;
