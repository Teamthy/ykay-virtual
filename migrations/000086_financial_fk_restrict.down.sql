-- 000086 down — restore ON DELETE CASCADE on exactly the foreign keys the up
-- migration switched to RESTRICT (matched by table + column).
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
          AND c.confdeltype = 'r'               -- currently ON DELETE RESTRICT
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
                       replace(r.def, 'ON DELETE RESTRICT', 'ON DELETE CASCADE'));
        EXECUTE format('ALTER TABLE %s VALIDATE CONSTRAINT %I', r.tbl, r.conname);
    END LOOP;
END $$;
