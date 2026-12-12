# Unreleased

- Viewers can sign in with their company or home directory account (LDAP / Active Directory) through the new LDAP plugin. Directory groups decide each person's access, and your own owner account always keeps working. (Refs #1375)
- Audiobooks from source plugins (such as Soulseek) that come as many files now play: Ether opens each part instead of the whole release.
- When a debrid service, indexer or Usenet account asks Ether to slow down, Ether now pauses that whole account until the given time (at most 5 minutes per request) and uses your other sources meanwhile. Pressing Play again while everything is paused no longer searches again, Problems shows the account once with the retry time, and memory from failed attempts is released (thanks ElfHosted).
- **Away from home → Check now** tests remote access right away. On a cluster, follower nodes no longer show a false "plex.tv connection lost": they show the cluster's real plex.tv state and their own reachability (thanks TheWikki on Discord).
- An existing viewer can be linked to their directory account from the viewer's **Actions** menu, so they keep their history, lists and devices. Ether never links accounts by matching names on its own; you confirm each link, and unlinking restores local sign-in. (Refs #1375)
- On a cluster, the Overview health panel lists every node's status, each stream shows which node it plays from, and Docker and desktop nodes report whether they're ready to play (thanks TheWikki, Refs #1377, #1378, #1379).
- Vela shows picture-based subtitles (Blu-ray PGS and DVD) itself instead of having them burned into the video, so playback with these subtitles no longer needs a full transcode. Ether sends them in short windows, so the first lines appear in well under a second. Burning them in is still available when a device can't draw them.
- Library-scoped **Top 10 Today** rows no longer crash Home (broken in 0.4.0) (thanks machetie, Refs #1388).
