-- ArtistService.ListSimilar reads the stored similar artists (OpenSpec change
-- keep-similar-artists-in-own-db). The fan API serves it, and the admin console
-- API mounts the same service.

GRANT SELECT ON app.artist_similar_mbids TO fan_api, admin_console_api;
GRANT SELECT ON app.listening_dump_state TO fan_api, admin_console_api;
