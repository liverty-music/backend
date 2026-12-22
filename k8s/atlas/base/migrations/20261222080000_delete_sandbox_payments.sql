-- Delete the payments production recorded against the Stripe sandbox, before it switches to the live account
-- (charge-follow-plans-in-livemode, design decision 4). A sandbox id does not exist in the live account, so any
-- later call that uses one would fail.
--
-- The test purchases all belong to production's Organizer "E2E Test". A database without that Organizer (dev, CI,
-- local) keeps its rows. When an Order belongs to another Organizer, or to none, it might be a real purchase: the
-- migration aborts and changes nothing. A purchase record it does not name (a lottery or resale entry, a resale
-- listing, an admission) also aborts it, through that table's RESTRICT foreign key. Refunds go with their Order and
-- splits with their Settlement (CASCADE).
-- The FollowPlans are deleted while their sandbox subscriptions still run. Cancelling those first would move the fans
-- to LIVE HOUSE through FollowPlanUseCase.Sync, which unfollows every artist above its limit of 30. A fan without a
-- FollowPlan is on LIVE HOUSE too, but keeps the artists already followed.
DO $$
DECLARE
  e2e_organizer CONSTANT UUID := '01a124ae-c0b7-7a11-8bbe-5cfedacd9082';
BEGIN
  IF NOT EXISTS (SELECT 1 FROM "organizers" WHERE "id" = e2e_organizer) THEN
    RETURN;
  END IF;

  IF EXISTS (
    SELECT 1 FROM "orders" o
    JOIN "ticket_stocks" k ON k."id" = o."ticket_stock_id"
    JOIN "events" e ON e."id" = k."event_id"
    JOIN "series" s ON s."id" = e."series_id"
    WHERE s."organizer_id" IS DISTINCT FROM e2e_organizer
  ) THEN
    RAISE EXCEPTION 'an order does not belong to the Organizer E2E Test';
  END IF;

  DELETE FROM "disputes";
  DELETE FROM "settlements";
  DELETE FROM "tickets";
  DELETE FROM "checkouts";
  DELETE FROM "orders";
  DELETE FROM "card_authorizations";
  DELETE FROM "payout_accounts" WHERE "organizer_id" = e2e_organizer;
  DELETE FROM "follow_plans";
END
$$;
