package plexguid

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/braedonsaunders/ether/internal/core"
)

const (
	maxBoundedCreditFlights = 8
	creditFailCooldown      = 5 * time.Minute
	maxCreditFails          = 2048
)

type creditFlight struct {
	done chan struct{}
	out  TitleCredits
	ok   bool
}

// Credit is one person record returned by metadata.provider.plex.tv for a
// verified title. TagKey is always a validated 24-hex plex://person id when
// non-empty; Thumb is always a sanitized Plex CDN HTTPS URL when non-empty.
type Credit struct {
	TagKey string `json:"k"`
	Name   string `json:"n"`
	Role   string `json:"r,omitempty"`
	Thumb  string `json:"t,omitempty"`
	TMDB   int64  `json:"m,omitempty"`
}

// TitleCredits is the durably cached provider credit payload for one title,
// paired with the provider slug and Common Sense Media age rating that arrive
// on the same /library/metadata/{hex} response.
type TitleCredits struct {
	Slug             string   `json:"slug,omitempty"`
	ContentRatingAge int      `json:"age,omitempty"`
	Director         []Credit `json:"d,omitempty"`
	Writer           []Credit `json:"w,omitempty"`
	Role             []Credit `json:"r,omitempty"`
	Producer         []Credit `json:"p,omitempty"`
}

// PersonMapping links a real 24-hex Plex person tagKey to Ether's TMDB person
// id so /library/people/{tagKey} and /library/people/{tagKey}/media resolve
// without scanning titles.
type PersonMapping struct {
	TagKey     string
	PersonTMDB int64
	Name       string
	Thumb      string
}

// IsPersonTagKey reports whether s is a real 24-lowercase-hex Plex person id
// (such as "5d77682654f42c001f8c2650"). Fabricated ids like "tmdb-person-31"
// are always rejected (#653).
func IsPersonTagKey(s string) bool {
	if len(s) != 24 {
		return false
	}
	for i := 0; i < 24; i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func validCreditsGUID(guid string) (kind, hex string, ok bool) {
	for _, k := range []string{"movie", "show", "episode"} {
		if h := guidHex(guid, k); h != "" {
			return k, h, true
		}
	}
	return "", "", false
}

func sanitizePlexThumb(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Path == "" || u.Path == "/" {
		return ""
	}
	switch strings.ToLower(u.Hostname()) {
	case "metadata-static.plex.tv", "image.plex.tv", "images.plex.tv", "metadata.provider.plex.tv":
		return raw
	}
	return ""
}

func extractPersonTagKey(p providerPerson) string {
	for _, candidate := range []string{
		p.TagKey,
		p.ID,
		strings.TrimPrefix(strings.TrimSpace(p.Key), "/library/people/"),
		strings.TrimPrefix(strings.TrimSpace(p.GUID), "plex://person/"),
	} {
		candidate = strings.ToLower(strings.TrimSpace(candidate))
		if IsPersonTagKey(candidate) {
			return candidate
		}
	}
	return ""
}

func extractPersonTMDB(p providerPerson) int64 {
	for _, g := range p.IDs {
		id := strings.TrimSpace(g.ID)
		for _, prefix := range []string{"tmdb://", "themoviedb://"} {
			if rest, ok := strings.CutPrefix(id, prefix); ok {
				if n, err := strconv.ParseInt(rest, 10, 64); err == nil && n > 0 {
					return n
				}
			}
		}
	}
	return 0
}

func extractContentRatingAge(it providerItem) int {
	if it.ContentRatingAge > 0 {
		return it.ContentRatingAge
	}
	fallback := 0
	for _, csm := range it.CommonSenseMedia {
		for _, ar := range csm.AgeRating {
			if ar.Age <= 0 {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(ar.Type), "official") {
				return ar.Age
			}
			if fallback == 0 {
				fallback = ar.Age
			}
		}
	}
	return fallback
}

func creditsFromPeople(in []providerPerson) []Credit {
	if len(in) == 0 {
		return nil
	}
	out := make([]Credit, 0, len(in))
	for _, p := range in {
		name := strings.TrimSpace(p.Tag)
		tagKey := extractPersonTagKey(p)
		if name == "" || tagKey == "" {
			continue
		}
		out = append(out, Credit{
			TagKey: tagKey,
			Name:   name,
			Role:   strings.TrimSpace(p.Role),
			Thumb:  sanitizePlexThumb(p.Thumb),
			TMDB:   extractPersonTMDB(p),
		})
	}
	return out
}

func creditsFromProviderItem(it providerItem) TitleCredits {
	return TitleCredits{
		Slug:             strings.TrimSpace(it.Slug),
		ContentRatingAge: extractContentRatingAge(it),
		Director:         creditsFromPeople(it.Director),
		Writer:           creditsFromPeople(it.Writer),
		Role:             creditsFromPeople(it.Role),
		Producer:         creditsFromPeople(it.Producer),
	}
}

// HasThumb reports whether raw is a sanitized Plex CDN portrait URL present on
// any credit in tc.
func (tc TitleCredits) HasThumb(raw string) bool {
	if raw == "" || sanitizePlexThumb(raw) == "" {
		return false
	}
	for _, list := range [][]Credit{tc.Role, tc.Director, tc.Writer, tc.Producer} {
		for _, c := range list {
			if c.Thumb == raw {
				return true
			}
		}
	}
	return false
}

// Match maps an Ether person onto a verified Plex credit. An explicit TMDB
// ID takes precedence over role and name. Ambiguity at a stronger match
// prevents falling back to weaker evidence.
func (tc TitleCredits) Match(kind string, p core.Person) (Credit, bool) {
	var primary []Credit
	switch kind {
	case "actor":
		primary = tc.Role
	case "director":
		primary = tc.Director
	case "writer":
		primary = tc.Writer
	case "producer":
		primary = tc.Producer
	}
	all := [][]Credit{primary, tc.Role, tc.Director, tc.Writer, tc.Producer}
	wantName := normCreditName(p.Name)
	sameName := func(c Credit) bool {
		return wantName != "" && normCreditName(c.Name) == wantName
	}
	sameRole := func(c Credit) bool {
		return kind == "actor" && creditRolesMatch(c.Role, p.Role)
	}
	compatible := func(c Credit) bool {
		return p.TMDB <= 0 || c.TMDB <= 0 || c.TMDB == p.TMDB
	}
	// A tag can appear in several departments. Reject a selected tag if
	// any of those rows explicitly identifies it as a different person.
	validate := func(c Credit, unique bool) (Credit, bool) {
		if !unique {
			return Credit{}, false
		}
		id := p.TMDB
		for _, list := range all {
			for _, other := range list {
				if other.TagKey != c.TagKey || other.TMDB <= 0 {
					continue
				}
				if id > 0 && id != other.TMDB {
					return Credit{}, false
				}
				id = other.TMDB
			}
		}
		return c, true
	}

	if p.TMDB > 0 {
		exact := func(c Credit) bool { return c.TMDB == p.TMDB }
		if c, found, unique := uniqueCreditMatch(all, exact); found {
			if unique {
				if role, _, ok := uniqueCreditMatch(all[:1], func(c Credit) bool { return exact(c) && sameRole(c) }); ok {
					if role.Thumb == "" {
						role.Thumb = c.Thumb
					}
					c = role
				}
			}
			return validate(c, unique)
		}
	}
	if kind == "actor" && wantName != "" && p.Role != "" {
		if c, found, unique := uniqueCreditMatch(all[:1], func(c Credit) bool {
			return compatible(c) && sameName(c) && sameRole(c)
		}); found {
			return validate(c, unique)
		}
		for _, c := range primary {
			if !compatible(c) && sameName(c) && sameRole(c) {
				return Credit{}, false
			}
		}
	}

	nameMatch := func(c Credit) bool { return compatible(c) && sameName(c) }
	if c, found, unique := uniqueCreditMatch(all[:1], nameMatch); found {
		return validate(c, unique)
	}
	c, _, unique := uniqueCreditMatch(all, nameMatch)
	return validate(c, unique)
}

// uniqueCreditMatch distinguishes absence from multiple different person keys.
func uniqueCreditMatch(lists [][]Credit, pred func(Credit) bool) (Credit, bool, bool) {
	var best Credit
	for _, list := range lists {
		for _, c := range list {
			if !IsPersonTagKey(c.TagKey) || !pred(c) {
				continue
			}
			if best.TagKey == "" {
				best = c
			} else if c.TagKey != best.TagKey {
				return Credit{}, true, false
			} else if best.Thumb == "" {
				best.Thumb = c.Thumb
			}
		}
	}
	return best, best.TagKey != "", best.TagKey != ""
}

func normCreditName(s string) string {
	s = foldName(s)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	space := false
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteRune(r)
			space = false
		} else {
			space = true
		}
	}
	return b.String()
}

func stripParens(s string) string {
	if !strings.ContainsRune(s, '(') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	depth := 0
	for _, r := range s {
		switch r {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		default:
			if depth == 0 {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

func creditRolesMatch(a, b string) bool {
	na := normCreditName(stripParens(a))
	nb := normCreditName(stripParens(b))
	if na == "" || nb == "" {
		return false
	}
	if na == nb {
		return true
	}
	partsA := splitRoleParts(stripParens(a))
	partsB := splitRoleParts(stripParens(b))
	for _, pa := range partsA {
		for _, pb := range partsB {
			if pa == pb {
				return true
			}
		}
	}
	return false
}

func splitRoleParts(s string) []string {
	raw := strings.Split(s, "/")
	out := make([]string, 0, len(raw))
	for _, part := range raw {
		if n := normCreditName(part); n != "" {
			out = append(out, n)
		}
	}
	return out
}

// catalogStamp returns max(detail_at, fetched_at) from catalog_titles for k.
// Any catalogue refresh that updates detail_at or fetched_at advances this
// stamp, automatically invalidating plexguid_title_credits for k.
func (s *Service) catalogStamp(ctx context.Context, k core.RatingKey) int64 {
	var stamp int64
	_ = s.db.QueryRowContext(ctx, `SELECT CASE WHEN COALESCE(detail_at,0) > COALESCE(fetched_at,0) THEN COALESCE(detail_at,0) ELSE COALESCE(fetched_at,0) END FROM catalog_titles WHERE key=?`, int64(k)).Scan(&stamp)
	return stamp
}

// StoreCredits durably caches tc for (k, guid) stamped against the title's
// current catalogue refresh timestamp.
func (s *Service) StoreCredits(ctx context.Context, k core.RatingKey, guid string, tc TitleCredits) error {
	if s == nil || s.db == nil {
		return nil
	}
	if _, _, ok := validCreditsGUID(guid); !ok {
		return nil
	}
	raw, err := json.Marshal(tc)
	if err != nil {
		return err
	}
	stamp := s.catalogStamp(ctx, k)
	_, err = s.db.ExecContext(ctx, `INSERT INTO plexguid_title_credits(rating_key,guid,catalog_stamp,fetched_at,payload) VALUES(?,?,?,?,?)
		ON CONFLICT(rating_key) DO UPDATE SET guid=excluded.guid, catalog_stamp=excluded.catalog_stamp, fetched_at=excluded.fetched_at, payload=excluded.payload`,
		int64(k), guid, stamp, time.Now().Unix(), string(raw))
	return err
}

// CachedCredits returns the durably cached provider credits for (k, guid) if
// present and not invalidated by a GUID change or catalogue refresh. Never
// touches the network.
func (s *Service) CachedCredits(ctx context.Context, k core.RatingKey, guid string) (TitleCredits, bool) {
	if s == nil || s.db == nil || guid == "" {
		return TitleCredits{}, false
	}
	if _, _, ok := validCreditsGUID(guid); !ok {
		return TitleCredits{}, false
	}
	var (
		storedGUID string
		stored     int64
		cur        int64
		payload    string
	)
	err := s.db.QueryRowContext(ctx, `SELECT c.guid, c.catalog_stamp,
		CASE WHEN COALESCE(t.detail_at,0) > COALESCE(t.fetched_at,0) THEN COALESCE(t.detail_at,0) ELSE COALESCE(t.fetched_at,0) END,
		c.payload
		FROM plexguid_title_credits c
		LEFT JOIN catalog_titles t ON t.key = c.rating_key
		WHERE c.rating_key=?`, int64(k)).Scan(&storedGUID, &stored, &cur, &payload)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return TitleCredits{}, false
		}
		// Fallback for minimal test databases without catalog_titles.
		if e2 := s.db.QueryRowContext(ctx, `SELECT guid, payload FROM plexguid_title_credits WHERE rating_key=?`, int64(k)).Scan(&storedGUID, &payload); e2 != nil {
			return TitleCredits{}, false
		}
		stored, cur = 0, 0
	}
	if storedGUID != guid || cur != stored {
		return TitleCredits{}, false
	}
	var tc TitleCredits
	if err := json.Unmarshal([]byte(payload), &tc); err != nil {
		return TitleCredits{}, false
	}
	return tc, true
}

// CachedCreditsMany batch-loads valid cached provider credits for keys that
// hold a verified plex:// guid in guids. Never touches the network.
func (s *Service) CachedCreditsMany(ctx context.Context, keys []core.RatingKey, guids map[core.RatingKey]string) map[core.RatingKey]TitleCredits {
	if s == nil || s.db == nil || len(keys) == 0 || len(guids) == 0 {
		return nil
	}
	want := make([]core.RatingKey, 0, len(keys))
	seen := make(map[core.RatingKey]bool, len(keys))
	for _, k := range keys {
		if k == 0 || seen[k] {
			continue
		}
		seen[k] = true
		if _, _, ok := validCreditsGUID(guids[k]); ok {
			want = append(want, k)
		}
	}
	if len(want) == 0 {
		return nil
	}
	out := make(map[core.RatingKey]TitleCredits, len(want))
	const chunk = 200
	for start := 0; start < len(want); start += chunk {
		part := want[start:min(start+chunk, len(want))]
		args := make([]any, len(part))
		ph := make([]string, len(part))
		for i, k := range part {
			args[i] = int64(k)
			ph[i] = "?"
		}
		in := strings.Join(ph, ",")
		rows, err := s.db.QueryContext(ctx, `SELECT c.rating_key, c.guid, c.catalog_stamp,
			CASE WHEN COALESCE(t.detail_at,0) > COALESCE(t.fetched_at,0) THEN COALESCE(t.detail_at,0) ELSE COALESCE(t.fetched_at,0) END,
			c.payload
			FROM plexguid_title_credits c
			LEFT JOIN catalog_titles t ON t.key = c.rating_key
			WHERE c.rating_key IN (`+in+`)`, args...)
		noCatalog := false
		if err != nil {
			rows, err = s.db.QueryContext(ctx, `SELECT rating_key, guid, 0, 0, payload FROM plexguid_title_credits WHERE rating_key IN (`+in+`)`, args...)
			if err != nil {
				return out
			}
			noCatalog = true
		}
		for rows.Next() {
			var (
				rk         int64
				storedGUID string
				stored     int64
				cur        int64
				payload    string
			)
			if rows.Scan(&rk, &storedGUID, &stored, &cur, &payload) != nil {
				continue
			}
			k := core.RatingKey(rk)
			if storedGUID != guids[k] || (!noCatalog && cur != stored) {
				continue
			}
			var tc TitleCredits
			if json.Unmarshal([]byte(payload), &tc) == nil {
				out[k] = tc
			}
		}
		rows.Close()
	}
	return out
}

// ResolveCreditsBounded returns cached provider credits for (k, guid)
// immediately, or waits at most wait for one deduplicated, concurrency-bounded
// fetch from metadata.provider.plex.tv. If wait expires first (or wait <= 0),
// the fetch completes in the background within the service lifecycle so the
// next open hits the durable cache.
func (s *Service) ResolveCreditsBounded(ctx context.Context, k core.RatingKey, guid string, wait time.Duration) (TitleCredits, bool) {
	if s == nil || s.db == nil || s.ctx.Err() != nil {
		return TitleCredits{}, false
	}
	kind, hex, ok := validCreditsGUID(guid)
	if !ok {
		return TitleCredits{}, false
	}
	if tc, hit := s.CachedCredits(ctx, k, guid); hit {
		return tc, true
	}
	if s.o.Token == nil || s.o.Token() == "" {
		return TitleCredits{}, false
	}
	s.mu.Lock()
	if s.ctx.Err() != nil {
		s.mu.Unlock()
		return TitleCredits{}, false
	}
	if until, failed := s.creditFails[k]; failed && time.Now().Before(until) {
		s.mu.Unlock()
		return TitleCredits{}, false
	}
	f := s.creditFlights[k]
	if f == nil && len(s.creditFlights) < maxBoundedCreditFlights {
		if s.creditFlights == nil {
			s.creditFlights = map[core.RatingKey]*creditFlight{}
		}
		f = &creditFlight{done: make(chan struct{})}
		s.creditFlights[k] = f
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			bg, cancel := context.WithTimeout(s.ctx, bgLookupTimeout)
			defer cancel()
			tc, fetched := s.fetchAndStoreCredits(bg, k, kind, hex, guid)
			f.out = tc
			f.ok = fetched
			s.mu.Lock()
			delete(s.creditFlights, k)
			if !fetched {
				if s.creditFails == nil {
					s.creditFails = map[core.RatingKey]time.Time{}
				}
				if len(s.creditFails) >= maxCreditFails {
					s.creditFails = map[core.RatingKey]time.Time{}
				}
				s.creditFails[k] = time.Now().Add(creditFailCooldown)
			} else {
				delete(s.creditFails, k)
			}
			s.mu.Unlock()
			close(f.done)
		}()
	}
	s.mu.Unlock()
	if f == nil || wait <= 0 {
		return TitleCredits{}, false
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-f.done:
		return f.out, f.ok
	case <-timer.C:
		return TitleCredits{}, false
	case <-ctx.Done():
		return TitleCredits{}, false
	}
}

func (s *Service) fetchAndStoreCredits(ctx context.Context, k core.RatingKey, kind, hex, guid string) (TitleCredits, bool) {
	items, err := s.getItems(ctx, "/library/metadata/"+hex, url.Values{"includeGuids": {"1"}})
	if err != nil {
		return TitleCredits{}, false
	}
	for _, it := range items {
		if it.GUID != "" && it.GUID != guid {
			continue
		}
		if it.Type != "" && it.Type != kind {
			continue
		}
		tc := creditsFromProviderItem(it)
		_ = s.StoreCredits(ctx, k, guid, tc)
		return tc, true
	}
	return TitleCredits{}, false
}

// RecordPersonMappings merges the observations for each provider tag before
// writing the batch. A tag claimed by multiple TMDB people is left untouched.
func (s *Service) RecordPersonMappings(ctx context.Context, mappings []PersonMapping) {
	if s == nil || s.db == nil || len(mappings) == 0 {
		return
	}
	byTag := make(map[string]PersonMapping, len(mappings))
	for _, m := range mappings {
		key := strings.ToLower(strings.TrimSpace(m.TagKey))
		if !IsPersonTagKey(key) || m.PersonTMDB <= 0 {
			continue
		}
		merged, exists := byTag[key]
		if exists && merged.PersonTMDB != m.PersonTMDB {
			byTag[key] = PersonMapping{} // Keep the conflict for the rest of this batch.
			continue
		}
		merged.TagKey = key
		merged.PersonTMDB = m.PersonTMDB
		if name := strings.TrimSpace(m.Name); name != "" {
			merged.Name = name
		}
		if thumb := sanitizePlexThumb(m.Thumb); thumb != "" {
			merged.Thumb = thumb
		}
		byTag[key] = merged
	}
	toWrite := make([]PersonMapping, 0, len(byTag))
	for _, m := range byTag {
		if m.PersonTMDB > 0 {
			toWrite = append(toWrite, m)
		}
	}
	if len(toWrite) == 0 {
		return
	}
	// Shared writers lock tag rows in the same order.
	sort.Slice(toWrite, func(i, j int) bool { return toWrite[i].TagKey < toWrite[j].TagKey })
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	// Evaluate no-ops against the durable row. A local memo cannot see another
	// writer's correction. Only keep omitted fields when the person is the same.
	const chunk = 100
	for start := 0; start < len(toWrite); start += chunk {
		batch := toWrite[start:min(start+chunk, len(toWrite))]
		values := make([]string, 0, len(batch))
		args := make([]any, 0, 5*len(batch))
		for _, m := range batch {
			values = append(values, "(?,?,?,?,?)")
			args = append(args, m.TagKey, m.PersonTMDB, m.Name, m.Thumb, now)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO plexguid_person_map(tag_key,person_tmdb,name,thumb,updated_at) VALUES`+strings.Join(values, ",")+`
			ON CONFLICT(tag_key) DO UPDATE SET
				person_tmdb=excluded.person_tmdb,
				name=CASE WHEN excluded.person_tmdb<>plexguid_person_map.person_tmdb OR excluded.name<>'' THEN excluded.name ELSE plexguid_person_map.name END,
				thumb=CASE WHEN excluded.person_tmdb<>plexguid_person_map.person_tmdb OR excluded.thumb<>'' THEN excluded.thumb ELSE plexguid_person_map.thumb END,
				updated_at=excluded.updated_at
			WHERE excluded.person_tmdb<>plexguid_person_map.person_tmdb
				OR (excluded.name<>'' AND excluded.name<>plexguid_person_map.name)
				OR (excluded.thumb<>'' AND excluded.thumb<>plexguid_person_map.thumb)`, args...); err != nil {
			return
		}
	}
	_ = tx.Commit()
}

// PersonByTagKey resolves a real 24-hex Plex person tagKey to its mapped TMDB
// person id in O(1) via plexguid_person_map's primary key.
func (s *Service) PersonByTagKey(ctx context.Context, tagKey string) (PersonMapping, bool) {
	if s == nil || s.db == nil {
		return PersonMapping{}, false
	}
	tagKey = strings.ToLower(strings.TrimSpace(tagKey))
	if !IsPersonTagKey(tagKey) {
		return PersonMapping{}, false
	}
	var m PersonMapping
	if err := s.db.QueryRowContext(ctx, `SELECT tag_key, person_tmdb, name, thumb FROM plexguid_person_map WHERE tag_key=?`, tagKey).
		Scan(&m.TagKey, &m.PersonTMDB, &m.Name, &m.Thumb); err != nil || m.PersonTMDB <= 0 {
		return PersonMapping{}, false
	}
	return m, true
}

// PersonByTMDB resolves a TMDB person id to its known real 24-hex Plex person
// tagKey (when previously observed) via plexguid_person_map_tmdb.
func (s *Service) PersonByTMDB(ctx context.Context, tmdb int64) (PersonMapping, bool) {
	if s == nil || s.db == nil || tmdb <= 0 {
		return PersonMapping{}, false
	}
	var m PersonMapping
	if err := s.db.QueryRowContext(ctx, `SELECT tag_key, person_tmdb, name, thumb FROM plexguid_person_map WHERE person_tmdb=? ORDER BY updated_at DESC LIMIT 1`, tmdb).
		Scan(&m.TagKey, &m.PersonTMDB, &m.Name, &m.Thumb); err != nil || !IsPersonTagKey(m.TagKey) {
		return PersonMapping{}, false
	}
	return m, true
}

// PeopleByTMDB batch-resolves TMDB person ids to their known real 24-hex Plex
// person tagKeys for search directory pills.
func (s *Service) PeopleByTMDB(ctx context.Context, ids []int64) map[int64]PersonMapping {
	if s == nil || s.db == nil || len(ids) == 0 {
		return nil
	}
	uniq := make([]int64, 0, len(ids))
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			uniq = append(uniq, id)
		}
	}
	if len(uniq) == 0 {
		return nil
	}
	out := make(map[int64]PersonMapping, len(uniq))
	const chunk = 200
	for start := 0; start < len(uniq); start += chunk {
		part := uniq[start:min(start+chunk, len(uniq))]
		args := make([]any, len(part))
		ph := make([]string, len(part))
		for i, id := range part {
			args[i] = id
			ph[i] = "?"
		}
		rows, err := s.db.QueryContext(ctx, `SELECT tag_key, person_tmdb, name, thumb, updated_at FROM plexguid_person_map WHERE person_tmdb IN (`+strings.Join(ph, ",")+`) ORDER BY updated_at DESC`, args...)
		if err != nil {
			return out
		}
		for rows.Next() {
			var (
				m   PersonMapping
				upd int64
			)
			if rows.Scan(&m.TagKey, &m.PersonTMDB, &m.Name, &m.Thumb, &upd) != nil || !IsPersonTagKey(m.TagKey) {
				continue
			}
			if _, exists := out[m.PersonTMDB]; !exists {
				out[m.PersonTMDB] = m
			}
		}
		rows.Close()
	}
	return out
}
