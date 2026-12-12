# Unreleased

- Trakt scrobbles from Plex, Jellyfin and Emby land again: pause sends the real progress, and start and stop are sent; failed scrobbles are logged as warnings (Refs #1403).
- Local folders libraries no longer hide files that don't match the streamed catalogue's discovery rules, for movies and TV alike (Refs #1404).
- A title opened for the first time lists its real versions when the search finishes in time, Plex pages refresh once their placeholder versions fill in, and language versions are listed before the first search (Refs #1405).
- Jellyfin Web's Wide and Square card options use landscape and square artwork, the details page image keeps its real shape, and Home rows serve artwork in the shape set on each library or collection (Refs #1407).
- A device that can't decode the HEVC video it claims to support now gets H.264 on the next attempt, and Ether remembers that for the device; a Play that never shows a picture is recorded in History as a failed start.
- Plugin app streams work behind a reverse proxy: stream links are served under the plugin's own path, and the hosting guide lists the media path among direct routes (Refs #1413).
- Faster plugin search rebuilds, restricted episode counts, episode matching, NZB building and Continue Watching on SQLite (thanks natedoggio, Refs #1408, #1409, #1410, #1411, #1412).
- Background database writes no longer queue far ahead of a foreground write (thanks machetie, Refs #1400).
- When a title's search finishes, version entries it could not fill are removed from the menu on Plex, Jellyfin, Emby and Vela, and Plex pages refresh when that happens.
- The H.264 fallback also steps down to 1080p, then 720p, for a device that can't show the picture, and Ether remembers the size that worked; Jellyfin only counts a Play as watched once the position actually moves.
- Plex search reads local subtitle files for all shown versions in one query instead of one per episode.
- History counts viewing time only after the picture shows and while the position moves, so a Play that never started or kept stalling no longer shows minutes watched; older rows for Plays that never started are corrected.
- On PostgreSQL, availability checks run again instead of failing on every title (Refs #1422).
