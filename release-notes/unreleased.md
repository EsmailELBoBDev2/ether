# Unreleased

- A new beta push no longer cancels the CI run for a release commit.
- The two-node Torrin adoption test now waits for the second node to record its claim.
- CI reports database work counts while keeping request failures, latency limits, and upgrade correctness blocking.
- Go and PostgreSQL checks keep database work reports alongside each test run.
- CI reports database work limits for Roku search and episode preparation.
- CI reports the Jellyfin guide’s database work while still checking what viewers see.
- CI reports fixed query limits for Continue Watching and Home during upgrades.
- CI reports database work for Live TV broadcasts and catch-up listings.
- SQLite upgrades can reclaim a large database journal even when short writes keep arriving.
- Connected accounts stops looking up Plex watch sync when Plex is disabled. Plex server mappings stay available.
- Home tests now check that Plex, Vela, and Jellyfin serve cached views during an upgrade.
- The Jellyfin upgrade test also checks that legacy view lists keep their entries and order.
- Keep can recover interrupted requests and better protect adopted items from automatic cleanup.
- Usenet direct play uses the playback position and available cache space to plan how far ahead to fetch.
- Jellyfin and Emby can show resume progress using the title runtime when the saved watch state has no duration.
- A cluster node can resume playback when another node holds the saved Usenet file.
- Plex and Jellyfin identify machine-translated subtitles before you pick a track.
- The logs now explain why a video conversion stayed on the local node.
