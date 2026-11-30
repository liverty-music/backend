-- Reset: an artist marked Ambiguous before artists.mbid_candidates existed has no candidates for the admin console's
-- Artist MBIDs screen to show. Back to Unverified, the daily job decides again and records them. Ambiguous and Unverified
-- artists are both hidden from fans, and an artist an admin corrected is Verified, so nothing a fan or an admin has done
-- changes. Applied after the code that records candidates is live (an older image would mark the reset artists Ambiguous
-- again without candidates, which nothing re-decides).
UPDATE "artists" SET "mbid_status" = 'unverified' WHERE "mbid_status" = 'ambiguous';
