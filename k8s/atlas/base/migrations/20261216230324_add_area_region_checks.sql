-- Modify "area_memberships" table
ALTER TABLE "area_memberships" ADD CONSTRAINT "chk_area_memberships_country" CHECK ("left"(region_code, 2) = "left"(member_code, 2));
-- Modify "areas" table
ALTER TABLE "areas" ADD CONSTRAINT "chk_areas_region" CHECK ((kind <> 'region'::text) OR ((parent_code IS NULL) AND (replaced_by_code IS NULL)));
