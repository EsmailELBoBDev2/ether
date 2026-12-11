# Physical-device playback results

| Device | App | Result |
| --- | --- | --- |
| iPad Pro M1, iPadOS 27.2.1 | Infuse 8.5.12 | Infuse Pro rendered advancing H.264 High 1080p frames from the AAC MKV. Ether delivered both original tracks. The free tier showed the Pro upgrade screen for the same file. |
| iPhone 12 | Apple app pass | USB device discovery failed. The targeted supervised pairing command reported that usbmux could not find the registered UDID. |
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
