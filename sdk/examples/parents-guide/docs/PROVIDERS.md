# IMDb GraphQL provider

The plugin sends the IMDb Parents Guide query to `https://api.graphql.imdb.com/` with the headers supplied in the working example. The request includes `User-Agent`, JSON content and accept headers, IMDb `Origin` and `Referer`, and `x-imdb-client-name: imdb-web-next`. All request construction and response parsing live in this plugin; Ether core does not call the endpoint.

IMDb returns categories, severity text, up to 100 guide items per category, spoiler flags, and plain text. The plugin keeps the original severity text, maps categories for compact display and poster badges, and hides items marked as spoilers until revealed.

This is an IMDb web GraphQL endpoint rather than a stable public API. It can change or reject requests; the plugin shows an unavailable state and backs off after errors. No IMDb account, API key, or secret is configured by this plugin.
