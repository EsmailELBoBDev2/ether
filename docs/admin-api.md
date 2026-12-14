# Ether owner API

## OpenAPI

`GET /ether/api/openapi.json` returns the OpenAPI 3.1 document for the owner
routes registered on the running server. In the Console, open **Plugins ›
Developer reference › Owner API docs** to search the operations and download
the same document for tools that read OpenAPI.

Send the current owner credential in `X-Ether-Admin-Token`,
`Authorization: Bearer`, or `X-Plex-Token`. To change settings, also send
`X-Ether-Request: 1` and use `Content-Type: application/json` for JSON bodies.
The document records route identities and includes method-less mounts under
`x-ether-route-mounts` where operations cannot yet be enumerated. It describes
the planned owner token scopes from [#1034](https://github.com/braedonsaunders/ether/issues/1034).
Scoped token access is enabled only when the policy and its reviewed allow-lists
are wired to the console.

See [Settings API parity](settings-api-parity.md) for read/write paths,
environment precedence and settings that belong to the deployment.

## Bulk collection actions

`POST /ether/api/collections/bulk` requires owner authentication. Send JSON
with an `action` of `delete` or `rebuild` and an array of
1–500 nonblank collection IDs from `POST /ether/api/collections/list`. Use strings
for both numeric collection IDs and built-in slugs.

```json
{"ids":["42","builtin-example"],"action":"delete"}
```

A valid request returns HTTP 200 and one result per supplied ID in input order.
Items are processed independently, so some can succeed even if others fail.

```json
{
  "results": [
    {"id":"42","ok":true},
    {"id":"builtin-example","ok":false,"reason":"conflict"}
  ]
}
```

Failure reasons are `not_found`, `conflict` (for example, deleting a built-in
or editing a collection that changed concurrently), `validation`, `timeout`,
and `internal`. Invalid requests return HTTP 400 before applying any actions.

Deleting an already absent collection or setting an existing collection to its
current publication state succeeds without changing it. A successful rebuild
result means the existing refresh scheduler accepted the request. Pending
rebuilds for the same collection are coalesced. A later rebuild request after
completion schedules another build.

## Viewer recommendation languages

`GET /ether/api/viewers/{id}/recommendation-languages` returns the viewer's
saved original-language preferences as `{"languages":["ko","es"]}`.
`PUT` to the same path replaces the list. Send an empty list to clear it.
Both methods require owner authentication. Ether gives each selected language
the same ranking boost the next time it rebuilds the viewer's recommendations.
