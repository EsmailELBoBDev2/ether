# Unreleased

## Libraries

- Libraries take their titles from metadata sources and local folders in one place: a library can mix folders with catalogue sources, hold movies and shows together, and new libraries show up in Vela, Plex and Jellyfin/Emby by default. Libraries fed by Radarr or Sonarr keep that source.
- Xtream IPTV providers can feed a library with their movies and series. Adult VOD is marked as the provider says, stale VOD lists refresh on their own, and counts match what the provider offers.
- Curated libraries can be filled from title search: Add title opens a picker, and titles can be added to or removed from a manual or collection library from anywhere in the console. Jellyfin and Emby list those libraries next to their collections.
- Library rules can hide specials and choose which seasons a library shows, and every app pages through just the visible seasons and episodes, thanks to @thewikki (#1496).
- Viewers limited to custom libraries keep Continue Watching, and shared History and Home rows show only titles from libraries they can see.
- Collection cards and headers follow the rules of a viewer's only granted library, so movies hidden there stay hidden, thanks to @kesurof for the report (#1542).
- Titles whose ID changed keep working everywhere: old links, watch state and cached metadata reach the current title in every app.
- Episodes that have aired appear in their season straight away while Ether waits for a playable release, and opening an airing season refreshes its episode list.
- The Networks row on Home counts as TV, and keeping it current no longer slows large catalogue imports.

## Playback

- Copied Dolby audio stays in sync after a Windows Quick Sync restart with Fast Start on (#1485).
- Pausing an HLS stream no longer keeps reading far ahead, while resuming still has what it needs, thanks to @needforseed1 (#1532).
- Daily and nightly shows are matched by broadcast date, so the right night plays and dated episodes are found on their own; scripted shows keep their season and episode numbers.
- Shows that use TMDB or another non-scene episode order are searched with TVDB's aired numbers first, and release season and episode numbers are translated before matching, including season packs; when the numbers are ambiguous, the episode title or air date must agree (thanks m0lez on Discord).
- When delivery slows, Ether measures the real connection and moves to a lower-bitrate source that fits, lowers the quality, or stays on the same source, keeping the chosen audio language.
- A debrid provider counts as down only when all of its servers refuse connections; brief resets no longer count, and healthy debrid playback keeps its normal pace.
- Switching sources and recovering a lost original file happen in one handoff, and every playback path makes the same bitrate and audio-language decisions, thanks to @natedoggio (#1406).
- Hardware tone-map calibration survives restarts, upgrades and container rebuilds, so HDR cold starts stay fast, and seeking keeps the calibrated picture size, thanks to @natedoggio for the report (#1538).
- A version picked from the alternatives stays playable at the same resolution, and History records which version was picked.
- A refused cache fill no longer blocks refreshing the stream link, so Play can still retry, thanks to @natedoggio (#1466).
- A dead CDN link recovers to a fresh link or the same file at another provider; one refused link no longer pauses the whole debrid provider first.
- An uploaded NZB found to be missing articles stays marked dead; a slower, earlier check can no longer mark it healthy again.
- Background requests cancelled while waiting their turn give back their share of provider allowances, thanks to @natedoggio (#1465).
- Cold starts overlap their slow steps: the Usenet download, the debrid cache check, server sign-in and the first reads now run side by side, so titles nobody has played start sooner.
- Cold starts race equivalent debrid and Usenet releases side by side, read debrid account inventories while searching, overlap Usenet health checks with the opening, and Plex for Android gets a full first playlist instead of a short stub.
- 4K titles start faster: MKV files are indexed earlier, the Usenet backup is prepared while debrid opens, and Usenet health is checked in stages instead of all before playback.

## Live TV

- A cluster node can be dedicated to Live TV: the guide, tuning, recordings and provider traffic run on that node, with placement controls and worker status under Cluster, thanks to @drondeseries (#1539).
- Copy-first IPTV playback keeps sharing one input while the provider login renews, so it no longer escalates to a Steady broadcast, thanks to @drondeseries (#1459).
- Live streams start at a keyframe, viewers on the same channel no longer slow each other down, and live audio stays in sync, thanks to @needforseed1 (#1534).
- IPTV channels whose video arrives late are detected correctly, and a failed preview says why, thanks to @needforseed1 (#1533).
- Live TV SDR calibration is kept per piece of hardware and survives upgrades.
- Previews a viewer abandons are no longer counted as failures, scheduled previews are checked on the node that runs Live TV, IPTV channels without listings show "No guide information" in Plex, and a provider refusing a channel shows a plain "channel unavailable" with the real reason in History.
- Slow hardware decoding on a Steady channel is noticed within about 3 seconds instead of 6, switches to CPU decoding without an audio gap, and is remembered for seven days per GPU and source format (until the GPU, driver or FFmpeg changes), so retunes start on CPU (#1470).

## Search

- Jellyfin, Emby and Plex wait up to a second for a fast plugin live search when nothing else matched, thanks to @EsmailELBoBDev2 (#1516).

## Plex

- Home and library hubs refresh in the background behind a complete answer and only change when what a viewer can see changes, so they stay quick on large libraries.
- Plex for Kodi (PM4K) pages through collections correctly and refreshes each section separately, thanks to @needforseed1 (#1536).
- Plex for Android plays live streams as MPEG-TS segments, thanks to @needforseed1 (#1535).
- Plex keeps a playable source when only the catalogue's default audio differs, and Auto ranks sources by the audio they actually carry.
- Plex keeps the running stream when a later probe only adds stream details, instead of restarting it, thanks to @machetie (#1530).
- Plex Live discovery cards lead with the programme title and show the channel, keeping episode titles, thanks to @needforseed1 (#1537).
- With Remote Access off and no public port, Plex lists only the server's LAN address instead of a public connection, thanks to @megamikemann for the report (#1507).
- Plugin TV episodes appear in Plex Up Next, and local-file plugin titles show their real media details before playback, thanks to @Snapperito for the report (#1481).
- Plex no longer shows every section when a membership lookup fails, and counts a collection once when there are two movie sections, thanks to @kesurof for the reports (#1543, #1546).
- Plex mobile search shows a film once, while every Live TV airing of it stays listed.
- Plex title details show estimated streams again before a title has been probed.
- Show pages that have never been opened open faster in Plex: the header no longer waits for every season to load.
- Home Screens: Continue Watching can be moved on every Plex app, Wide rows keep clean portrait posters on apps that ignore wide art, music covers are normalised for Fire TV, Apple TV, Roku and Plexamp, the row title editor has a {library} hint with an Insert button, and Split is in the row's ⋯ menu (thanks stormdean on Discord).

## Jellyfin and Emby

- Sonarr and Radarr see each library's real folders and their Arr and Ether paths when they ask Jellyfin or Emby for media folders, so library refreshes reach the right place, thanks to @lordbeavis for the report (#1509).
- Paging through a whole library no longer repeats or skips titles, and new releases appear the moment they become playable instead of after a cached page expires.
- Plugin libraries show exact totals, apply viewer rules before paging, and sort Newest by stored release dates.
- Episode lists, including Played and Unplayed filters, take the same time whatever the library size, and skip the total when the app does not ask for it, thanks to @lordbeavis for the report (#1427).
- Latest no longer times out on large libraries, thanks to @lordbeavis for the report (#1499).
- Asking for a page past 10,000 returns the right titles instead of repeating a page, thanks to @kesurof for the report (#1544).
- Random shuffles the whole library, not just a popular slice, thanks to @EsmailELBoBDev2 (#1519).
- Filters can match any of several studios or people, lists can sort by parental rating, and rare studios open quickly on PostgreSQL, thanks to @EsmailELBoBDev2 (#1522).

## Stremio

- Discover shows a genre picker for Ether's catalogues, thanks to @EsmailELBoBDev2 (#1523).

## Silo

- Searching inside one library ranks results like the global search, and Catch-up says when it cannot apply a search or filter instead of ignoring it, thanks to @EsmailELBoBDev2 (#1527, #1528).

## Vela

- Scrolling to the end of a very long sorted list ends cleanly instead of failing on the next page, thanks to @EsmailELBoBDev2 (#1521).
- Vela can create and delete live recording rules, and shows when a title's details are still loading.
- Switchable profiles show their photos in Vela, thanks to @caseyrichards for the request (#1442).
- Paging past 10,000 titles keeps working instead of refusing the next page, thanks to @kesurof for the report (#1545).
- HDR TVs that can't use Dolby Vision play the HDR10 layer of Dolby Vision 8.1 titles directly instead of a slow conversion, a 4K version Vela can play directly beats a software 4K HDR conversion, and Vela shows the real reason when Ether picks HLS.

## Plugins

- Plugins can act as an indexer by handing Ether an NZB they built, with its password. Ether fetches it once, keeps it in the vault outside the size cap, and History names the plugin as the source. The Go, TypeScript and Python SDKs include helpers for it, thanks to @FizzWhirl for the proposal (#1309).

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
- Problems › Open has Resolve all in its ⋯ menu, thanks to @oleedv (#1547).
- Record a problem lists Vela and recently used playback devices, and Vela's playback requests go into the recording.
- Release History says when a scheduled Live TV channel limit capped the quality, separately from client and profile limits.
- Cache › Library shows one row per title with its releases in a drawer, and release health comes from real playback. Playback removes debrid items it added but did not play.
- The audit log leaves out routine guide, playback and unchanged collection events, shows collection changes, and labels failed playback starts and server starts.
- Title drawers keep their actions in the header and ⋯ menu, posters no longer carry their own watchlist buttons, tags show their contents with Edit tags in the ⋯ menu, and Poster Studio's tabs fit on one row.
- Backups record the Ether version they came from, in the file name and in Backups, recovery, the owner API and MCP, and restoring a backup from a newer Ether warns first.
- Backups › Start fresh resets the server while keeping its identity and Plex claim, the owner and viewers, and their watch state (matched back by TMDB, TVDB or IMDb). It takes a snapshot first with Undo, works on SQLite and PostgreSQL, refuses while other nodes are in the cluster, and is available in the owner API and MCP.
- Automatic updates pause after any restore or a downgrade, so a restored server isn't updated straight away. Maintenance › Updates shows the pause with a Resume button, and the owner API and MCP can resume too (thanks SwordOfWar).
- Every setting's explanation is translated into all 19 console languages, Show all says how many settings are hidden, and searching "changed" lists every setting you've changed, kept current as you save, thanks to @machetie (#1436).
- The Metadata header is compact: the summary strip and design badge are gone, the poster cache size and Clear sit on one row under Posters, and the poster rating controls are under Rating badges.

## Server

- Activity › History totals over long periods come from daily counts, so they load quickly no matter how many plays the server has.
- On PostgreSQL, cast and crew names are kept searchable with far less work when titles are imported or updated.
- Plex play queues no longer write to the database when nothing has expired, and "held writes written" is only logged after the database was really unreachable.
- When PostgreSQL is unreachable, the console shows one reconnecting page, apps get a quick 503, and Ether recovers by itself. Plex address updates follow the 20-second heartbeat, and private playback setup no longer delays startup.
- On SQLite, waiting writes no longer starve reads of database connections, thanks to @EsmailELBoBDev2 (#1520).
- On PostgreSQL, large local and Xtream imports keep added dates and rankings current in small batches, without deadlocks.
- Artwork fetches back off after failures and are written in batches.
