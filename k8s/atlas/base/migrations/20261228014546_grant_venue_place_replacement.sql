-- The job venue-coordinates-refresh looks up a place the map catalog no longer
-- has: it gives the Venue another place or removes its place
-- (VenueRepository.ReplacePlace), and the place search reads the Areas to tell
-- which one a place is in.
GRANT UPDATE (google_place_id) ON app.venues TO venue_coordinates_refresh;
GRANT SELECT ON app.areas TO venue_coordinates_refresh;
GRANT SELECT ON app.area_memberships TO venue_coordinates_refresh;
