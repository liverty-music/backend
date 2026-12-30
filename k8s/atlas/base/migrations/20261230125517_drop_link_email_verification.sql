-- The emailed verification link is gone: a fan confirms an address with the
-- code of an EmailVerification. The fan API was the only caller of
-- app.start_reissue_email_verification, and no run of
-- reissue-email-verification, send-verification or receive:verify-user-email
-- is left (checked in production, 2026-12-30). Until the next release is out,
-- a call of the old UserService.ResendEmailVerification fails; no fan app
-- sends it any more. emails rows of the kind user_verification stay.
SET LOCAL lock_timeout = '5s';

-- Set comment to column: "kind" on table: "emails"
COMMENT ON COLUMN "emails"."kind" IS 'Which email it is: order_confirmation, order_cancellation, order_refund, lottery_loss, resale_entry_ended, resale_sold, passkey_registration_link, passkey_change, sign_in_links, email_verification_code, email_address_taken, email_change_requested, email_change_done; user_verification on rows from before the product issued its own codes';

DROP FUNCTION app.start_reissue_email_verification(text, json, text, bigint, bigint, integer, text, jsonb);
