# Console import API

These routes are served under `/ether/api` and require an owner session.

## Trakt viewing progress

- `GET /viewers/{id}/trakt` includes a `progress` object on a linked account.
  It contains the direction, last check, count imported on that check,
  unmatched count, a first page of unmatched titles, and check/failure status.
- `PUT /viewers/{id}/trakt/direction` accepts `{"direction":"send"}`.
  Supported values are `send`, `receive`, and `both`. The response is the
  updated Trakt status.
- `POST /viewers/{id}/trakt/check` requests a check and returns current
  status. Poll the status endpoint for completion. The check respects an
  in-flight check and Trakt's retry cooldown.
- `GET /viewers/{id}/trakt/unmatched?offset=0` returns an array of up to 100 unmatched
  titles, starting at the requested offset.
