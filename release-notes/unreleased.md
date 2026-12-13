# Unreleased

- A device that once failed to start a video is no longer stuck on 1080p H.264 without HDR for every later play. The saved failure now expires after seven days and clears as soon as that codec plays. On Intel Quick Sync, VAAPI and Apple hosts, the fallback keeps decoding, scaling and tone mapping on the GPU and only the final encode runs in software. Activity logs say when the fallback applied and why a transcode ran on the CPU (thanks drondeseries, Refs #1463).
- A hardware tone-map speed test that times out under brief load is measured again the next time it's needed, instead of marking the faster route unavailable until restart (Refs #1463).
- Memory use during several concurrent transcodes is much lower: peak heap in our test dropped from about 2 GB to under 700 MB, with fewer garbage collections (thanks drondeseries, Refs #1458).
- Chromecast from Plex keeps recording progress past the first 15 minutes (thanks ashleh, Refs #1462).
- An episode release named "Title Part 2" is no longer accepted for a different episode when that episode is kept whole (thanks oleedv, Refs #1460, #1461).
- Paused streams that release their resources are timed from when the pause began (thanks machetie, Refs #1456).
- Changing Ether's address keeps Sonarr and Radarr working: saving a connection re-registers Ether as a download client, existing streams keep the last working address, and removing a connection removes the download clients Ether added (thanks lordbeavis, Refs #1454).
- Ether prefers a version that fits the viewer's screen when it chooses automatically, and Activity and History show the screen size reported by Plex, Jellyfin and Emby apps.
- When a viewer's connection can't keep up, Ether lowers the quality to what the connection actually delivers, and Activity and History say so in plain words. Slow sources and slow viewer connections are no longer confused.
- Jellyfin and Emby search keeps working when Live TV is turned off or unavailable.
- Silo movie pages no longer fail while a background search refreshes that title's sources.
- Source health in the AI assistant and MCP matches the console, and checking a Stremio connection no longer rewrites its saved link.
- Support recordings are kept until their deadline and sealed then, and finished support ZIPs are listed in the console.
- Activity › Now playing keeps the progress bar visible on streams with several status badges.
- Opening an artist or album from a plugin such as Music no longer fails with a timeout while the plugin runs background work: viewer requests get their own slots, the app shows loading until the tracks are ready, and refused background expansions stop retrying in a loop.
