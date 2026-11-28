# Owner API for manual titles

Routes below are relative to `/ether/api`. All require an owner session. Send
`X-Ether-Request: 1` with every mutation and use `Content-Type: application/json`
for JSON bodies. Title keys are decimal strings.

| Method and path | Request and response |
| --- | --- |
| `POST /metadata/manual-titles` | Create a movie or other video. Returns a title card with status 201. |
| `GET /metadata/manual-titles` | List titles with `list=manual\|edited\|suggestions` and optional `after`. Returns `{items, next?}`. Edited cards include `locked`. Suggested cards include `match` with `source` and `providerId`. |
| `GET /catalog/title/{key}/edits` | Read editable `fields`, the `locked` field names and the optional `manualType`. |
| `PATCH /catalog/title/{key}/edits` | Accepts `{fields?, reset?, resetAll?}`. Returns the same representation as GET. |
| `GET /metadata/manual-files` | List granted hosted plugin folders. With `plugin`, `root`, optional `path` and optional `cursor`, returns a bounded `{items,next?}` file page. |
| `GET /metadata/manual-files/matches` | Search a movie metadata provider using `q`, optional `year` and `source`. |
| `PUT /metadata/manual-files/match` | Attach `{file, source, providerId}` to the selected provider title. Returns `{key}`. |
| `POST /catalog/title/{key}/manual-artwork/{kind}` | Save `poster`, `backdrop` or `logo` for a manual title. Send a same-origin `application/octet-stream` body or pass an image URL as the `url` query parameter. Returns 204. |
| `GET /catalog/title/{key}/manual-artwork/{kind}` | Read the saved image with owner authentication. |
| `PUT /catalog/title/{key}/match` | Apply the existing Fix match operation to a provider or manual title with `{source, providerId}`. Returns `{key}`. |

The create body requires `type` (`movie` or `other`) and `title`. Optional
fields are `originalTitle`, `year`, `releaseDate` (YYYY-MM-DD), `summary`,
`runtimeMinutes`, `language`, `genres`, `contentRating`, `tags`, `cast`
(a list of names), `collections` (shared collection IDs), `ids`
(`imdb`, `tmdb`, `tvdb`), `libraryId`, `searchTerms`, and `source`.
A source has `plugin` (the installed plugin ID), `kind` (`file` or `lazy`),
and `ref` (a granted path or a plugin stream ID). The release date takes
precedence over the year when supplied. An empty rating becomes `Unrated`.
An empty `searchTerms` disables release search.

Edits support `title`, `originalTitle`, `summary`, `year`, `releaseDate`,
`runtimeMinutes`, `language`, `genres`, and `contentRating`, plus
`searchTerms` on manual titles. Setting a field creates or replaces its lock.
`reset` takes field names and restores their latest source values.
`resetAll` clears the title's locks. A manual title resets to the value
supplied at creation.

Manual keys, source references, locks and manual artwork are part of the
database backup. The catalogue migration uses the store's transactional
migration mechanism in SQLite and PostgreSQL. To return to pre-migration
state, restore the pre-upgrade data backup.

A file cursor is node-local and expires after inactivity. Reopen a folder to
restart its listing. Suggested matches make at most three title lookups per
page using the normal TMDB request budget. Artwork accepts JPEG, PNG and WebP
up to 15 MiB and uses Ether's untrusted-image fetcher for URLs.
