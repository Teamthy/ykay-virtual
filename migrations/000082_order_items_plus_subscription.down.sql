-- 000082 down — restore the original (narrow) item_type constraint.
-- NOT VALID: PLUS_SUBSCRIPTION rows written while 000082 was applied are real
-- sales records and must not be deleted (or block the rollback); the narrow
-- rule is re-imposed for new rows only.
ALTER TABLE order_items DROP CONSTRAINT IF EXISTS order_items_item_type_check;
ALTER TABLE order_items ADD CONSTRAINT order_items_item_type_check
    CHECK (item_type IN ('COHORT','PRIVATE_PACKAGE','PRODUCT','FEE')) NOT VALID;
