-- Reset: the artists marked Ambiguous under the official-homepage rule recorded every namesake, without the
-- knowledge base's Japanese name and description. From this release a fan is offered an Ambiguous artist with
-- recorded namesakes in name search and chooses among them, so those old records must not reach a fan. Back to
-- Unverified with no candidates, the daily job decides them again with the well-known-namesake rule. Unverified and
-- Ambiguous artists were both hidden from fans until this release, and an artist an admin corrected is Verified, so
-- nothing a fan or an admin has done changes. Applied on merge, before the new image rolls out: an old consumer that
-- decides an artist in that window records candidates without the Japanese text, and the new code offers an Ambiguous
-- artist with candidates in search, so after the rollout the artists the old consumer's `artist MBID is ambiguous`
-- logs of that window name are reset by id in a second migration (design.md, Migration Plan step 3).
UPDATE "artists" SET "mbid_status" = 'unverified', "mbid_candidates" = NULL WHERE "mbid_status" = 'ambiguous';
