-- Reset: the artists marked Ambiguous under the official-homepage rule recorded every namesake, without the
-- knowledge base's Japanese name and description. From this release a fan is offered an Ambiguous artist with
-- recorded namesakes in name search and chooses among them, so those old records must not reach a fan. Back to
-- Unverified with no candidates, the daily job decides them again with the well-known-namesake rule. Unverified and
-- Ambiguous artists were both hidden from fans until this release, and an artist an admin corrected is Verified, so
-- nothing a fan or an admin has done changes.
UPDATE "artists" SET "mbid_status" = 'unverified', "mbid_candidates" = NULL WHERE "mbid_status" = 'ambiguous';
