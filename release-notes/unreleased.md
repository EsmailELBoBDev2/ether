# Unreleased

## Libraries

- Libraries take their titles from metadata sources and local folders in one place: a library can mix folders with catalogue sources, hold movies and shows together, and new libraries show up in Vela, Plex and Jellyfin/Emby by default. Libraries fed by Radarr or Sonarr keep that source.
- Xtream IPTV providers can feed a library with their movies and series. Adult VOD is marked as the provider says, stale VOD lists refresh on their own, and counts match what the provider offers.
- Curated libraries can be filled from title search: Add title opens a picker, and titles can be added to or removed from a manual or collection library from anywhere in the console. Jellyfin and Emby list those libraries next to their collections.

## Playback

- Activity › History opens again on servers that were upgraded from v0.4.1 to a v0.4.2 beta on SQLite, instead of failing with "History unavailable"; opening History no longer writes to the database, and one unreadable row no longer fails the whole page, thanks to @roadhazard for the report and @thewikki for finding the cause (#1525, #1531).
- Usenet playback reads ahead further and in parallel, sized to how fast articles actually arrive, so fast connections keep the picture fed and a single slow article no longer holds up the rest.
- When a local drive is unplugged or offline, playback says so plainly, History shows the drive outage as the reason, and the drive is checked again as soon as someone presses Play.
- History keeps every failed play with the real reason, including starts that stalled before the first picture, and no longer mixes failed attempts in with viewings that actually started.
- Infuse gets the quality and source it asks for, and a source that failed to start on a device is avoided on that device's next automatic pick.
- Copied Dolby audio stays in sync after a Windows Quick Sync restart with Fast Start on (#1485).
- Pausing an HLS stream no longer keeps reading far ahead, while resuming still has what it needs, thanks to @needforseed1 (#1532).

## Downloads

- Ether keeps a record of every title it holds for you, and background downloads give way to playback, so a download running at the same time does not hold up pressing Play, thanks to @natedoggio (#1508).
- Arr downloads check pack files in parallel, can be retried after a failed import, and say when an NZB is missing too many pieces to repair. Current grab failures show in the console as dated warnings.

## Search

- Searching for a person's IMDb or TMDB id or link finds their films and shows, and TVDB and anime database ids and links find the matching title (#1513).

## Plex

- Season lists open quickly, with the right episode counts, on shows nobody has opened yet.
- Home and library hubs refresh in the background behind a complete answer and only change when what a viewer can see changes, so they stay quick on large libraries.
- Plex for Kodi (PM4K) pages through collections correctly and refreshes each section separately, thanks to @needforseed1 (#1536).
- Plex for Android plays live streams as MPEG-TS segments, thanks to @needforseed1 (#1535).

## Jellyfin and Emby

- Scrolling deep into very large TV libraries pages quickly in every sort, and sorting episodes by Date Played no longer takes tens of seconds per page on SQLite.
- Pages for people from plugin libraries list their titles, and episode lists filtered by those people answer at once, thanks to @EsmailELBoBDev2 (#1517).
- Sonarr and Radarr see each library's real folders and their Arr and Ether paths when they ask Jellyfin or Emby for media folders, so library refreshes reach the right place, thanks to @lordbeavis for the report (#1509).
- Paging through a whole library no longer repeats or skips titles, and new releases appear the moment they become playable instead of after a cached page expires.
- Plugin libraries show exact totals, apply viewer rules before paging, and sort Newest by stored release dates.

## Stremio

- Discover shows a genre picker for Ether's catalogues, thanks to @EsmailELBoBDev2 (#1523).

## Silo

- Searching inside one library ranks results like the global search, and Catch-up says when it cannot apply a search or filter instead of ignoring it, thanks to @EsmailELBoBDev2 (#1527, #1528).

## Vela

- Choosing a sort without a direction uses that sort's natural order: titles A to Z, and newest, highest rated and most popular first, thanks to @EsmailELBoBDev2 (#1526).
- Scrolling to the end of a very long sorted list ends cleanly instead of failing on the next page, thanks to @EsmailELBoBDev2 (#1521).

## DLNA

- TVs and players that ask for a sort order when browsing now see their folders instead of an empty list, thanks to @EsmailELBoBDev2 (#1524).

## Console

- The whole console works on phones: drawers open full-screen, tables turn into cards or scroll sideways, toolbars fit on one line with less-used actions in a ⋯ menu, and buttons are large enough to tap.
- Restoring a backup shows its progress and explains a failure in plain words. Backups open in a drawer with their actions, and a failed restore at startup shows one alert with the reason and the next step.
- The viewer portal (Me) is split into subtabs with their own addresses.
- The viewer portal (Me) has a Watch together card listing the rooms the signed-in viewer can join, thanks to @EsmailELBoBDev2 (#1235).
- Poster badges have a new Poster Studio with presets, a split preview and style rules per library, and Metadata lists every title that needs attention in one Titles list.
- Cache › Library shows indexer names instead of IDs, sorts on the server, finds titles with or without accents (amelie finds Amélie), and fits on a phone.
- Activity can send a message to a stream's player from the stream's ⋯ menu, thanks to @EsmailELBoBDev2 (#1418).
- Overview's Now playing panel grows with its streams on narrower screens instead of scrolling inside itself, thanks to @machetie (#1541).
- Playback › Devices lists Vela, so its video codecs can be changed from the console instead of the config file, thanks to @aZuiZui (#1316).
- Plugins › Reference serves the owner API documentation for each token's scope, with the OpenAPI file in the page's ⋯ menu, thanks to @thedancingdeveloper for the proposal (#1226).
- Ask Ether and owner MCP clients can read viewers, preview and edit Home screens (also as a given viewer or on a given date), and set per-viewer catalogue visibility and taste overrides, with every change shown for approval first, thanks to @drondeseries (#1300).

## Server

- Show episode counts stay exact for viewers with content restrictions, even after what they are allowed to see changes.
- Ratings lookups stay within each provider's real daily limit, wait until the date the provider gives before trying again, and say in Maintenance whether a key was rejected, a daily limit was reached or a provider was briefly unavailable (#1304).
- Posters and other artwork are no longer held up while the server is busy writing the catalogue, thanks to @EsmailELBoBDev2 (#1518).
- Activity › History totals over long periods come from daily counts, so they load quickly no matter how many plays the server has.
- On PostgreSQL, cast and crew names are kept searchable with far less work when titles are imported or updated.
- Plex play queues no longer write to the database when nothing has expired, and "held writes written" is only logged after the database was really unreachable.
