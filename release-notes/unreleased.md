# Unreleased

## Subtitles

- Local subtitle files keep their language after a rescan, are offered once per play, and older text encodings read correctly.
- A forced track no longer hides the full dialogue file, and signs-only subtitles are never burned in place of the full ones.
- Hearing-impaired (SDH) subtitles are recognised in track choice, remembered choices, automatic search and Jellyfin/Emby clients.
- Regional languages stay distinct: Brazilian and European Portuguese, Bokmål, and regional audio dubs on the next episode.
- A failed manual download no longer turns off automatic subtitles on later plays, and multi-episode archives give the right episode.
- Uploaded subtitles show up during playback as well as on the detail page, and Vela only marks a subtitle selected when it is in the track list.
- Plex keeps main audio separate from commentary when switching copies, and a reused subtitle slot keeps its new language.
- Subtitle sync keeps the working offset when alignment fails, reports when it could not save, and applies the offset in long WebVTT windows.

## Plex

- Plex library filters work across levels (show year or title on an episode list, episodes in progress on a show list), several decades and resolutions filter correctly, a label that matches nothing no longer empties an OR into the whole library, and jump bars count the same titles the list shows, keep the filter, and work for seasons and episodes.
- Plex sorting keeps a Specials season on date sorts, orders seasons by the dates it shows, honours a second "last viewed" or show-title sort, and "random" really shuffles.
- Plex Home hubs honour the transient-only and card-count options without dropping any of your rows.
- A custom collection order and Sort as names reach every Plex app's Collections tab, title filters there match accents and alternatives past 500 collections, and concerts from the Music plugin appear in Plex as concert extras on the artist page and in search (thanks buugaas, Refs #1304).

## Jellyfin and Emby

- Jellyfin and Emby Live TV match real Jellyfin: the channel list returns every channel when no limit is given and shows what's on now, program filters (one-sided dates, airing, aired, genres, categories) and sorting apply before paging, POST requests use their body, and count-only requests return just the total.
- Jellyfin and Emby collection lists answer count-only requests with just the total.

## Libraries and calendars

- A smart collection with personal rules (such as "unwatched") keeps its card, date rules work for new list members straight away, and "Added to Ether" now means when a title entered Ether.
- Save as collection keeps your title search and OR groups as they were, and says when a filter can't be saved instead of saving something different.
- Home rows scoped to one library fill from the whole collection, a slow collection no longer keeps healthy rows from appearing, combined libraries keep the curator's order, a partly failed plugin list keeps its last full result, and Vela restarts collection paging after you reorder.
