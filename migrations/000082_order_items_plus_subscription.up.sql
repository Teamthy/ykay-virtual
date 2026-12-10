-- 000082_order_items_plus_subscription — widen order_items.item_type.
--
-- 000007 created order_items with
--   CHECK (item_type IN ('COHORT','PRIVATE_PACKAGE','PRODUCT','FEE'))
-- but PlusService.PurchasePlus inserts item_type = 'PLUS_SUBSCRIPTION', so on
-- Postgres every YK-Virtual Plus checkout failed with 23514 (check_violation)
-- — the in-memory repo used by the unit tests has no such constraint, which is
-- why this was never caught. Widen the constraint; existing rows are a strict
-- subset of the new set so the re-validation cannot fail.
ALTER TABLE order_items DROP CONSTRAINT IF EXISTS order_items_item_type_check;
ALTER TABLE order_items ADD CONSTRAINT order_items_item_type_check
    CHECK (item_type IN ('COHORT','PRIVATE_PACKAGE','PRODUCT','FEE','PLUS_SUBSCRIPTION'));
