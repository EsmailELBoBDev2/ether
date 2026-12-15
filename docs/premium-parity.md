# Premium feature parity

Ether exposes several client-compatible frontends. Premium subscriptions belong
to the original products, but Ether can implement equivalent server behavior
without claiming those products' licenses.

## Current scope

| Product | Ether surface | Paid server tier | Ether status |
| --- | --- | --- | --- |
| Plex | `/` Plex API | Plex Pass | Download queue, remote playback, DVR/Live TV, hardware transcoding, HDR tone mapping, trailers, restrictions, webhooks, and playback metadata are implemented in Ether. |
| Emby | `/emby` Emby API | Emby Premiere | Playback, transcoding, Live TV/DVR, restrictions, trailers, backups, and marker data are implemented. Movie/TV offline downloads and hosted Emby Web remain incomplete. |
| Jellyfin | `/jellyfin` MediaBrowser API | None | No premium entitlement is required. Ether provides the compatible server surface; downloads remain client-dependent. |
| Silo | `/silo` | None | No subscription or paid server tier. Ether provides the compatible server surface. |
| Stremio | `/stremio` addon API | Supporter account | Ether provides viewer-specific catalogs, metadata, images, and streams. Supporter account unlocks are client/account features, not server entitlements. |

## Implementation rule

Ether should advertise only capabilities it can serve. It may provide an
Ether-native equivalent of a premium feature, but it must not report a forged
Plex Pass, Emby Premiere, or Stremio Supporter entitlement.

## Remaining implementation targets

1. Finish movie and TV offline downloads on the Emby surface using the existing
   shared download/remux pipeline.
2. Expose consistent intro and credit marker controls across Plex and Emby.
3. Add client capability responses for Ether-native downloads, markers, and
   cinema trailers.
4. Add commercial-marker handling for DVR recordings where the source provides
   reliable commercial boundaries.
5. Extend the Stremio addon with Ether-native profiles, child restrictions,
   watch-together state, and download links where the client supports them.

These are server behaviors. Native app purchases, proprietary web assets,
Plexamp premium analysis, Plex Dash, CarPlay, Apple Watch, and other vendor-
owned account or client features remain outside Ether's server API.
