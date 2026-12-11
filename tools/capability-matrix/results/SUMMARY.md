# Physical-device playback results

| Device | App | Result |
| --- | --- | --- |
| iPad Pro M1, iPadOS 27.2.1 | Infuse 8.5.12 | Infuse Pro rendered the AAC and AC3 H.264 MKVs, the HEVC HDR10 MP4, and the Dolby Vision 8.1 MP4 with original delivery. HDR/Dolby Vision display mode and audio rendering were unverified. Dolby Vision 5 MP4 was refused by Ether (HTTP 409). The free tier showed the Pro upgrade screen on the AAC MKV. |
| iPad Pro M1, iPadOS 27.2.1 | Swiftfin 1.7.1 | Rendered advancing H.264 High 1080p frames from the AAC MKV. Ether delivered both original streams. |
| iPhone 12 | Apple app pass | USB device discovery recovered after the owner reconnected the phone. Playback is unmeasured. |
| tvOS | All apps | Unmeasured. The Basement Apple TV is excluded. |

All other combinations are unmeasured. A paywall or a server refusal provides
no evidence about decoder support. An Ether direct-play decision describes what
it delivered. To establish support, also observe what the app actually plays.
A successful video must show advancing frames. Record HDR or Dolby Vision as
unverified unless display or player diagnostics confirm the mode. Record audio
rendering separately from the original audio codec Ether delivered. Record
subtitle rendering with the test track selected.

For Infuse, publishing this corpus as Home Videos let the app browse the
local personal-video entries over Jellyfin. The Movies presentation resulted
in an empty folder in Infuse even though Ether's Items endpoint returned 46
entries. The inspected Ether debug logs contained parsed profile fields and
the delivery decision. The full PlaybackInfo request body was unavailable.
