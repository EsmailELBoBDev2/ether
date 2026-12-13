# Unreleased

- Jellyfin and Emby episode lists no longer slow down with the size of the library: listing, sorting and filtering episodes runs as one database query, so large libraries answer in milliseconds instead of timing out (thanks lordbeavis, Refs #1426, #1427).
- Pressing Play on a show starts at season 1 instead of the Specials, and a Play that finds no copy says "No copy was found" instead of blaming quality rules.
- Plex episodes play on older Android TV boxes that need the audio converted (the TX1 class), and HLS switching on those boxes no longer restarts the stream.
- 4K HDR movies with subtitles start promptly in Jellyfin and Emby apps: subtitles arrive alongside the video instead of the app waiting for the whole track. Jellyfin for Android on phones and tablets selects those subtitles too, and a subtitle piece requested right after a seek waits for its stretch instead of failing. Auto also prefers a version that avoids 4K tone mapping when the server would have to do it in software.
- HDR titles in Vela open on an HDR quality level instead of starting in SDR.
- Vela subtitles from large Blu-ray (M2TS) files keep working far into the file.
- Vela apps can say which picture-based subtitle formats they can show as separate windows.
- Direct play sends its first bytes straight away instead of holding them until the next read (thanks natedoggio, Refs #1428). Indexer pacing checks now compare the same lane the pacer uses (thanks natedoggio, Refs #1429), and the shared audio-language check is used everywhere (thanks natedoggio, Refs #1415).
- Plex's Collections tab follows the order set in Ether even when the Plex app asks for alphabetical order, and add-on collections whose titles Ether already knows (for example AIOMetadata lists) now match them. An add-on list that comes back empty says "The add-on returned no titles." (Refs #1386)
- On servers with more than one GPU, a stream whose GPU fails or is full moves to the next GPU that can do the job (for example Intel Quick Sync to NVIDIA) before Ether falls back to software, and Activity shows the switch.
- Plex JSON responses are written faster: plain text is copied straight into the response, roughly halving the time to encode a page of titles (thanks natedoggio, Refs #1435).
- Local library scans that map Sonarr and Radarr paths resolve each folder once per scan instead of once per file, which cuts scan CPU on large libraries on rclone and other network mounts (thanks drondeseries for the profile, Refs #1433).
- Jellyfin and Emby HLS streams keep the same encoder settings from the first segment instead of switching a few seconds in, which some older Android TV boxes couldn't decode.
- A stream that is already playing and loses its source can wait out Ether's debrid account spacing to switch to another copy, instead of giving up after two seconds.
- Faster NZB parsing (thanks natedoggio, Refs #1430), Home skips building Continue Watching and Recently Added when the viewer's page hides them (thanks natedoggio, Refs #1431), and a plugin call that succeeds clears its recent failures so one bad stretch no longer adds up to an automatic disable (thanks machetie, Refs #1432, #1401).
- Plugin calls reuse the plugin's permissions instead of reading them from the database on every call, so a music Play that made hundreds of identical queries now makes one. Disabling a plugin or revoking a permission still takes effect on the next call (Refs #1434).
