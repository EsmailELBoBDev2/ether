package debrid

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// Debridge is a debrid aggregator: it holds the owner's own debrid
// accounts and serves their cached torrents through one endpoint. It
// runs against an operator-chosen base URL (DebridProvider.BaseURL)
// with a bearer token.
//
// Wire assumptions live ONLY in this file. The full API specification
// was not available when this client was written; the endpoint paths
// and the semantics below are known, everything else is inferred
// conservatively and decoded flexibly so small shape differences do
// not break playback:
//
//   - Auth: "Authorization: Bearer <token>" on every call.
//   - POST /v1/cache/check with {"hashes":[...]} answers per hash. The
//     decoder accepts {"results":[{...}]}, a bare [{...}] array, or an
//     object keyed by hash. Each entry may carry "status"
//     (cached / not_cached / degraded / transient / ...), a "cached"
//     boolean, and "ttl_seconds".
//   - POST /v1/streams with {"hash","magnet"} answers the servable
//     files under "files" or "streams", each {name|path, size,
//     url|link}; a per-file index, if sent, is ignored (see below).
//   - GET /v1/account answers {user|username|email|id,
//     premium|is_premium, expires_at|premium_until}.
//   - Errors are non-2xx, or a body with "error" (string or
//     {code,message}); 401/403 mean the token was rejected.
//
// Known semantics honoured here:
//
//   - "degraded" and "transient" answers are non-answers: the hash is
//     reported unknown / the acquire returns ErrTransient, never a
//     not-cached verdict. Any unrecognised status is also unknown.
//   - ttl_seconds: 0 means no caching guarantee: the verdict is used
//     for the current decision and never remembered. A positive TTL
//     caps how long Ether remembers the verdict.
//   - File order may differ from the torrent's (and from call to
//     call), so files are sorted into one canonical order (path, then
//     size) before Choose sees them — that is the order FileIndex
//     counts for this provider — and Link matches a stored payload to
//     a fresh listing by name and size, never by position.
//
// Nothing is added to or removed from an account by this client:
// Find is unsupported and Remove is a no-op (the aggregator owns the
// underlying accounts). The "torrent id" is the info hash.
const debridgeLinkTTL = time.Hour

type debridge struct {
	api    *accountPacer
	key    string
	opts   ProviderOptions
	recent recentLinks
}

func newDebridge(key string, opts ProviderOptions) *debridge {
	// No public default endpoint is known; NewProvider's factory
	// requires a configured base URL before construction.
	return &debridge{api: opts.paces.forAccount("debridge", key, opts.Now), key: key, opts: opts.withDefaults("")}
}

func (p *debridge) apiAccount() *accountPacer { return p.api }

func (p *debridge) Kind() string { return "debridge" }

type dbErrorBody struct {
	Error   json.RawMessage `json:"error"`
	Message string          `json:"message"`
	Status  string          `json:"status"`
}

// dbTransientStatus reports whether a status word is a non-answer.
func dbTransientStatus(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "degraded", "transient", "unknown", "pending", "unavailable", "error", "timeout", "busy":
		return true
	}
	return false
}

// do sends one JSON request and returns the raw body, classifying
// errors. A top-level degraded/transient status on a 2xx body is
// ErrTransient: the aggregator answered, but said nothing usable.
func (p *debridge) do(ctx context.Context, r apiRequest, body any) (json.RawMessage, error) {
	r.pace = p.api
	if body != nil {
		b, _ := json.Marshal(body)
		r.body, r.ctype = bytes.NewReader(b), "application/json"
	}
	status, data, err := call(ctx, p.opts.HTTPClient, p.opts.BaseURL, r, func(req *http.Request) {
		req.Header.Set("Authorization", "Bearer "+p.key)
	})
	if err != nil {
		if status != 0 {
			logProviderHTTPError(ctx, p.key, status, data)
		}
		return nil, err
	}
	t := bytes.TrimSpace(data)
	var eb dbErrorBody
	if len(t) > 0 && t[0] == '{' {
		_ = json.Unmarshal(t, &eb)
	}
	code, msg := "", eb.Message
	if len(eb.Error) > 0 {
		var s string
		if json.Unmarshal(eb.Error, &s) == nil {
			code = s
		} else {
			var nested struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			_ = json.Unmarshal(eb.Error, &nested)
			code = nested.Code
			if msg == "" {
				msg = nested.Message
			}
		}
	}
	if status >= 200 && status < 300 && code == "" {
		if dbTransientStatus(eb.Status) {
			return t, fmt.Errorf("debridge: status %s: %w", eb.Status, ErrTransient)
		}
		return t, nil
	}
	if msg == "" {
		msg = code
	}
	logProviderResponse(ctx, p.key, status, code, msg)
	lower := strings.ToLower(msg + " " + code)
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden ||
		strings.Contains(lower, "unauthorized") || strings.Contains(lower, "invalid token") ||
		strings.Contains(lower, "api key") || strings.Contains(lower, "not premium") || strings.Contains(lower, "expired"):
		return nil, fmt.Errorf("debridge: %s: %w", msg, ErrAuth)
	case dbTransientStatus(code) || dbTransientStatus(msg) || dbTransientStatus(eb.Status):
		return nil, fmt.Errorf("debridge: %s: %w", msg, ErrTransient)
	case strings.Contains(lower, "not cached") || strings.Contains(lower, "not_cached") || strings.Contains(lower, "uncached"):
		return nil, fmt.Errorf("debridge: %s: %w", msg, core.ErrNotCached)
	case strings.Contains(lower, "not found") || strings.Contains(lower, "no such"):
		return nil, fmt.Errorf("debridge: %s: %w", msg, ErrGone)
	case strings.Contains(lower, "too many") || strings.Contains(lower, "rate limit") || strings.Contains(lower, "rate_limit"):
		return nil, fmt.Errorf("debridge: %s: %w", msg, ErrRateLimited)
	case strings.Contains(lower, "blocked") || strings.Contains(lower, "infring") || strings.Contains(lower, "dmca"):
		return nil, fmt.Errorf("debridge: %s: %w", msg, ErrBlocked)
	}
	if status >= 200 && status < 300 {
		status = http.StatusBadGateway
	}
	return nil, statusError("debridge", status, msg)
}

// dbCacheEntry is one hash's cache/check answer.
type dbCacheEntry struct {
	Hash       string `json:"hash"`
	Status     string `json:"status"`
	Cached     *bool  `json:"cached"`
	TTLSeconds *int64 `json:"ttl_seconds"`
}

func (e dbCacheEntry) verdict() CacheVerdict {
	ttl := time.Duration(-1)
	if e.TTLSeconds != nil {
		ttl = time.Duration(*e.TTLSeconds) * time.Second
	}
	state := CacheUnknown
	switch strings.ToLower(strings.TrimSpace(e.Status)) {
	case "cached", "hit", "available", "ready":
		state = CacheCached
	case "not_cached", "notcached", "miss", "uncached", "not_found", "missing":
		state = CacheNotCached
	case "":
		if e.Cached != nil {
			if *e.Cached {
				state = CacheCached
			} else {
				state = CacheNotCached
			}
		}
	}
	// Any other status word — degraded, transient, or one this client
	// does not know — stays CacheUnknown: never a not-cached verdict.
	return CacheVerdict{State: state, TTL: ttl}
}

// decodeCacheCheck accepts the three plausible body shapes.
func decodeCacheCheck(data json.RawMessage, hashes []string) (map[string]CacheVerdict, error) {
	want := map[string]bool{}
	for _, h := range hashes {
		want[strings.ToLower(h)] = true
	}
	out := map[string]CacheVerdict{}
	add := func(e dbCacheEntry) {
		h := strings.ToLower(strings.TrimSpace(e.Hash))
		if h != "" && want[h] {
			out[h] = e.verdict()
		}
	}
	t := bytes.TrimSpace(data)
	switch {
	case len(t) > 0 && t[0] == '[':
		var items []dbCacheEntry
		if err := json.Unmarshal(t, &items); err != nil {
			return nil, errors.New("debridge: unexpected cache response")
		}
		for _, it := range items {
			add(it)
		}
	case len(t) > 0 && t[0] == '{':
		var wrap struct {
			Results []dbCacheEntry `json:"results"`
		}
		_ = json.Unmarshal(t, &wrap)
		if len(wrap.Results) > 0 {
			for _, it := range wrap.Results {
				add(it)
			}
			return out, nil
		}
		var byHash map[string]dbCacheEntry
		if err := json.Unmarshal(t, &byHash); err != nil {
			return nil, errors.New("debridge: unexpected cache response")
		}
		for h, it := range byHash {
			if it.Hash == "" {
				it.Hash = h
			}
			add(it)
		}
	default:
		return nil, errors.New("debridge: unexpected cache response")
	}
	return out, nil
}

func (p *debridge) checkCachedVerdicts(ctx context.Context, hashes []string) (map[string]CacheVerdict, error) {
	out := make(map[string]CacheVerdict, len(hashes))
	for start := 0; start < len(hashes); start += 100 {
		batch := hashes[start:min(start+100, len(hashes))]
		lower := make([]string, len(batch))
		for i, h := range batch {
			lower[i] = strings.ToLower(h)
		}
		data, err := p.do(ctx, apiRequest{method: http.MethodPost, path: "/v1/cache/check"}, map[string]any{"hashes": lower})
		if err != nil {
			if errors.Is(err, ErrTransient) {
				// The whole batch is a non-answer: every hash in it
				// stays unknown (absent), other batches still count.
				continue
			}
			return nil, err
		}
		got, err := decodeCacheCheck(data, batch)
		if err != nil {
			return nil, err
		}
		for h, v := range got {
			out[h] = v
		}
	}
	return out, nil
}

func (p *debridge) CheckCached(ctx context.Context, hashes []string) (map[string]bool, error) {
	verdicts, err := p.checkCachedVerdicts(ctx, hashes)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(verdicts))
	for h, v := range verdicts {
		switch v.State {
		case CacheCached:
			out[h] = true
		case CacheNotCached:
			out[h] = false
		}
		// CacheUnknown stays absent: the tri-state contract.
	}
	return out, nil
}

func (p *debridge) Find(context.Context, string) (string, error) { return "", ErrUnsupported }

// dbFile is one file in a /v1/streams answer.
type dbFile struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	Filename   string `json:"filename"`
	Size       int64  `json:"size"`
	Bytes      int64  `json:"bytes"`
	URL        string `json:"url"`
	Link       string `json:"link"`
	Download   string `json:"download_url"`
	TTLSeconds *int64 `json:"ttl_seconds"`
}

func (f dbFile) file() (File, time.Duration, bool) {
	path := f.Path
	if path == "" {
		path = f.Name
	}
	if path == "" {
		path = f.Filename
	}
	link := f.URL
	if link == "" {
		link = f.Link
	}
	if link == "" {
		link = f.Download
	}
	size := f.Size
	if size <= 0 {
		size = f.Bytes
	}
	if path == "" || link == "" {
		return File{}, 0, false
	}
	ttl := debridgeLinkTTL
	if f.TTLSeconds != nil && *f.TTLSeconds > 0 {
		ttl = time.Duration(*f.TTLSeconds) * time.Second
	}
	// The file's own identity is its path; there is no stable provider
	// file id or index to trust.
	return File{ID: path, Path: path, Size: size, Link: link}, ttl, true
}

// streams lists the servable files for a torrent in canonical order,
// with each file's link TTL.
func (p *debridge) streams(ctx context.Context, hash, magnet string) ([]File, map[string]time.Duration, error) {
	data, err := p.do(ctx, apiRequest{method: http.MethodPost, path: "/v1/streams"}, map[string]string{"hash": strings.ToLower(hash), "magnet": magnet})
	if err != nil {
		return nil, nil, err
	}
	var wrap struct {
		Status  string   `json:"status"`
		Files   []dbFile `json:"files"`
		Streams []dbFile `json:"streams"`
	}
	t := bytes.TrimSpace(data)
	if len(t) > 0 && t[0] == '[' {
		if err := json.Unmarshal(t, &wrap.Files); err != nil {
			return nil, nil, errors.New("debridge: unexpected streams response")
		}
	} else if err := json.Unmarshal(t, &wrap); err != nil {
		return nil, nil, errors.New("debridge: unexpected streams response")
	}
	if dbTransientStatus(wrap.Status) {
		return nil, nil, fmt.Errorf("debridge: streams status %s: %w", wrap.Status, ErrTransient)
	}
	raw := wrap.Files
	if len(raw) == 0 {
		raw = wrap.Streams
	}
	files := make([]File, 0, len(raw))
	ttls := map[string]time.Duration{}
	for _, rf := range raw {
		if f, ttl, ok := rf.file(); ok {
			files = append(files, f)
			ttls[f.Path] = ttl
		}
	}
	// File order from the aggregator is not the torrent's and may vary
	// between calls. One canonical order everywhere keeps FileIndex
	// stable for this provider.
	sort.SliceStable(files, func(i, j int) bool {
		if files[i].Path != files[j].Path {
			return files[i].Path < files[j].Path
		}
		return files[i].Size < files[j].Size
	})
	return files, ttls, nil
}

func (p *debridge) Acquire(ctx context.Context, req AcquireRequest) (*Acquired, error) {
	if req.Private && !req.privateChecked {
		var perr error
		req, perr = prepareAcquire(ctx, p, req, false)
		if perr != nil {
			return nil, perr
		}
	}
	hash := strings.ToLower(strings.TrimSpace(req.InfoHash))
	if req.CachedOnly {
		// A streams call may make the aggregator fetch through an
		// underlying account; in cached-only mode ask first and let a
		// non-answer skip the release without marking it.
		verdicts, err := p.checkCachedVerdicts(ctx, []string{hash})
		if err != nil {
			return nil, err
		}
		switch verdicts[hash].State {
		case CacheNotCached:
			return nil, fmt.Errorf("debridge: %w", core.ErrNotCached)
		case CacheCached:
		default:
			return nil, fmt.Errorf("debridge: cache state unknown for %s: %w", hash, ErrTransient)
		}
	}
	magnet := req.Magnet
	if magnet == "" {
		magnet = bareMagnet(hash)
	}
	files, _, err := p.streams(ctx, hash, magnet)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("debridge: no servable files: %w", core.ErrNotCached)
	}
	chosen, err := req.Choose(files)
	if err != nil {
		return nil, err
	}
	p.recent.put(hash, chosen.ID, chosen.Link, p.opts.Now())
	return &Acquired{TorrentID: hash, File: chosen, Added: false}, nil
}

// Link re-lists the torrent's streams and matches the stored file by
// name and size — never by position, since upstream order varies.
func (p *debridge) Link(ctx context.Context, h Handle) (DirectLink, error) {
	hash := strings.ToLower(strings.TrimSpace(h.TorrentID))
	if hash == "" {
		hash = strings.ToLower(strings.TrimSpace(h.InfoHash))
	}
	if hash == "" {
		return DirectLink{}, ErrGone
	}
	now := p.opts.Now()
	if u := p.recent.take(hash, h.FileID, now); u != "" {
		return DirectLink{URL: u, Size: h.Size, Expires: now.Add(debridgeLinkTTL)}, nil
	}
	magnet := h.Magnet
	if magnet == "" {
		magnet = bareMagnet(hash)
	}
	files, ttls, err := p.streams(ctx, hash, magnet)
	if err != nil {
		return DirectLink{}, err
	}
	if len(files) == 0 {
		return DirectLink{}, ErrGone
	}
	f, err := sameFile(Payload{Path: h.Path, Size: h.Size})(files)
	if err != nil {
		return DirectLink{}, err
	}
	size := f.Size
	if size <= 0 {
		size = h.Size
	}
	ttl := debridgeLinkTTL
	if t, ok := ttls[f.Path]; ok {
		ttl = t
	}
	return DirectLink{URL: f.Link, Size: size, Expires: now.Add(ttl)}, nil
}

// Remove is a no-op: this client adds nothing to any account.
func (p *debridge) Remove(_ context.Context, torrentID string) error {
	p.recent.forget(strings.ToLower(strings.TrimSpace(torrentID)))
	return nil
}

func (p *debridge) Account(ctx context.Context) (Account, error) {
	data, err := p.do(ctx, apiRequest{method: http.MethodGet, path: "/v1/account"}, nil)
	if err != nil {
		return Account{}, err
	}
	var out struct {
		User         string `json:"user"`
		Username     string `json:"username"`
		Email        string `json:"email"`
		ID           string `json:"id"`
		Premium      *bool  `json:"premium"`
		IsPremium    *bool  `json:"is_premium"`
		ExpiresAt    string `json:"expires_at"`
		PremiumUntil string `json:"premium_until"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return Account{}, errors.New("debridge: unexpected account response")
	}
	a := Account{User: out.User, Premium: true}
	for _, s := range []string{out.Username, out.Email, out.ID} {
		if a.User == "" {
			a.User = s
		}
	}
	for _, b := range []*bool{out.Premium, out.IsPremium} {
		if b != nil {
			a.Premium = *b
		}
	}
	for _, s := range []string{out.ExpiresAt, out.PremiumUntil} {
		if s == "" {
			continue
		}
		for _, layout := range []string{time.RFC3339, time.DateOnly} {
			if t, err := time.Parse(layout, s); err == nil {
				a.Expires = t
				if !t.After(p.opts.Now()) {
					a.Premium = false
				}
				break
			}
		}
		if !a.Expires.IsZero() {
			break
		}
	}
	return a, nil
}
