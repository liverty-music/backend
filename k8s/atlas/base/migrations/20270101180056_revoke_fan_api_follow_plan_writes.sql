-- OpenSpec change limit-what-one-caller-can-cause, design decision 6: since the
-- workflow start-follow-plan, the workflow worker stores FollowPlans and the
-- fan API only reads them, so fan_api loses the writes that only the release
-- before it used. Apply only after the release with start-follow-plan runs.
SET LOCAL lock_timeout = '5s';

REVOKE INSERT ON app.follow_plans FROM fan_api;
REVOKE UPDATE (next_tier, period_end_time, provider_customer_id, provider_subscription_id, status, tier)
  ON app.follow_plans FROM fan_api;
