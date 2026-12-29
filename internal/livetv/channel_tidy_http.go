package livetv

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"iter"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/go-chi/chi/v5"
)

type tidyWriterTiming struct{}

type tidyRow struct {
	ID       string `json:"id"`
	Number   string `json:"number"`
	Name     string `json:"name"`
	Group    string `json:"group"`
	SourceID string `json:"sourceId"`
	Logo     string `json:"logo,omitempty"`
	NextName string `json:"nextName"`
	NextLogo string `json:"nextLogo,omitempty"`
	Hidden   bool   `json:"hidden,omitempty"`
}
type tidyResult struct {
	Notice   string    `json:"notice,omitempty"`
	Revision string    `json:"revision"`
	Total    int       `json:"total"`
	Rows     []tidyRow `json:"rows"`
	Changed  int       `json:"changed"`
}

func (s *Service) tidyRoutes(r chi.Router) {
	r.Get("/tidy", func(w http.ResponseWriter, r *http.Request) {
		p, err := readTidyPolicy(r.Context(), s.o.DB)
		p.Busy = p.Busy || p.MembershipChange != ""
		p.MembershipChange = ""
		ownerResult(w, p, err)
	})
	handle := func(save bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var req tidyRequest
			if !ownerBody(w, r, &req) {
				return
			}
			result, err := s.tidyChannels(r.Context(), req, save)
			if errors.Is(err, ErrChannelChanged) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusConflict)
				json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "channel_changed", "message": "Channels changed. Preview again."}})
				return
			}
			ownerResult(w, result, err)
		}
	}
	r.Post("/tidy/preview", handle(false))
	r.Post("/tidy/apply", handle(true))
}

func tidyGeneration(ctx context.Context, q store.Querier) (int64, error) {
	var gen int64
	err := q.QueryRowContext(ctx, `SELECT generation FROM livetv_channel_epoch WHERE id=1`).Scan(&gen)
	return gen, err
}

func (s *Service) tidyChannels(ctx context.Context, req tidyRequest, save bool) (tidyResult, error) {
	return s.runTidy(ctx, req, save, false)
}

func (s *Service) runTidy(ctx context.Context, req tidyRequest, save, resume bool) (result tidyResult, err error) {
	if err := req.validate(); err != nil {
		return result, err
	}
	refresh := req.membershipChange != ""
	if save && !resume && !refresh && req.Revision == "" {
		return result, ErrChannelChanged
	}
	// The activation check must not replay our own in-flight request.
	// Other nodes are fenced by the generation in every transaction.
	if save {
		if !s.tidyWriting.TryLock() {
			return result, ErrChannelChanged
		}
		defer s.tidyWriting.Unlock()
	}
	gen, err := tidyGeneration(ctx, s.o.DB)
	if err != nil {
		return result, err
	}
	policy, err := readTidyPolicy(ctx, s.o.DB)
	if err != nil {
		return result, err
	}
	pending := policy.Pending
	policy.Pending = nil
	policy.Busy = false
	policy.Notice = ""
	intent := req
	intent.Revision, intent.Limit, intent.Offset = "", 0, 0
	if resume && pending == nil {
		return result, nil
	}
	var token string
	if save && pending != nil {
		if pending.Phase != "apply" || !reflect.DeepEqual(intent, pending.Request) {
			return result, ErrChannelChanged
		}
		resume = true
		token = randomID()
		if err = s.claimTidy(ctx, token, pending); err != nil {
			return result, err
		}
		defer s.releaseTidy(ctx, token)
	}
	if refresh {
		if !resume && req.membershipChange != policy.MembershipChange {
			return result, ErrChannelChanged
		}
		if req.membershipChange == policy.MembershipChange {
			policy.MembershipChange = ""
		}
	} else {
		policy.change(req)
	}
	selected := tidyScope{All: req.All, Groups: req.Groups}
	if resume && req.All && !req.Restore {
		selected = tidyScope{Groups: pending.Reviewed}
	}
	owners, err := s.tidyOwners(ctx, selected)
	if err != nil {
		return result, err
	}
	for _, g := range req.Groups {
		if g.OwnerGroupID != "" && owners[g.OwnerGroupID] == nil {
			if !resume && !refresh {
				return result, core.ErrNotFound
			}
			policy.change(tidyRequest{Groups: []tidyGroup{g}, Restore: true})
			policy.Notice = "groupRemoved"
			result.Notice = policy.Notice
		}
	}
	if len(policy.ownerRules()) == 0 {
		policy.MembershipChange = ""
	}
	match := compileTidyScope(selected, owners)
	// An all-group undo with no other rule only needs the stable order
	// and IDs. Reuse these across presentation-only commits. Read current
	// names, flags and logos from the database in the normal page loop.
	startGeneration := gen
	lastRule := req.Restore && len(req.ChannelIDs) == 0 && !policy.Clean.All && len(policy.Clean.Groups) == 0
	var list []ChannelSummary
	if req.All && lastRule {
		s.lineupMu.Lock()
		if s.lineupIDsRev == gen {
			list = s.lineupIndex
		}
		s.lineupMu.Unlock()
	}
	if list == nil {
		list, err = s.channelSummaries(ctx)
		if err != nil {
			return result, err
		}
	}
	// All means all groups reviewed in this generation. Channels added
	// to those groups follow the rule, newly discovered groups do not.
	if req.All && !req.Restore {
		scope := &policy.Clean
		if resume {
			*scope = selected
		} else {
			*scope = tidyScope{}
			seen := make(map[tidyGroup]bool)
			for i := range list {
				c := &list[i]
				key := tidyGroup{SourceID: c.SourceID, Group: c.Group}
				if c.Kind == "iptv" && c.SourceID != "" && c.MergedInto == "" && !seen[key] {
					scope.Groups = append(scope.Groups, key)
					seen[key] = true
				}
			}
		}
	}
	var idx *channelLogoIndex
	if !lastRule {
		idx = s.reviewLogoIndex(ctx)
	}
	var indexRevision string
	if idx != nil {
		indexRevision = idx.revision
	}
	// A review applies to one choice and one snapshot, across all pages. Only
	// per-row exclusions may change between review and save.
	scope := req
	scope.Offset, scope.Limit, scope.Exclude, scope.Revision = 0, 0, nil, ""
	result.Revision = ChannelRevision([]any{gen, scope, indexRevision})
	if req.Revision != "" && req.Revision != result.Revision {
		return result, ErrChannelChanged
	}
	plan, err := s.compileTidy(ctx, policy, idx, s.o.Now())
	if err != nil {
		return result, err
	}
	ids, except := map[string]bool{}, map[string]bool{}
	for _, id := range req.ChannelIDs {
		ids[id] = true
	}
	for _, id := range req.Exclude {
		except[id] = true
	}
	if req.Limit == 0 {
		req.Limit = channelPageDefault
	}
	result.Rows = []tidyRow{}
	// A preview counts every match but only parses the provider groups
	// represented on this page. Keep indexes, not another channel snapshot.
	streamUndo := lastRule && save && len(except) == 0 && !resume
	var frozen map[string]tidyChild
	if resume {
		frozen, err = s.tidyChildren(ctx)
		if err != nil {
			return result, err
		}
	}
	var page, excludedRows []int
	groups := map[tidyGroup]bool{}
	eligible := func(i int) bool {
		c := &list[i]
		if resume {
			_, ok := frozen[c.ID]
			return ok
		}
		if c.Kind != "iptv" || c.MergedInto != "" || c.SourceID == "" {
			return false
		}
		target := targetFromSummary(*c)
		// Membership may have changed since apply. Include orphaned
		// decorations, preserving any rule that still covers this row.
		orphan := false
		if t := c.Tidy; t != nil && (req.Restore || refresh) && !req.All && len(ids) == 0 {
			orphan = (t.Heading || t.CleanLogo || t.CleanName) && !plan.clean.matches(target)
		}
		return orphan || ids[c.ID] || match.matches(target)
	}
	for i := range list {
		if !eligible(i) {
			continue
		}
		c := &list[i]
		result.Total++
		if streamUndo || !save && (result.Total <= req.Offset || len(page) >= req.Limit) {
			continue
		}
		if save && except[c.ID] {
			excludedRows = append(excludedRows, i)
		} else {
			page = append(page, i)
		}
		groups[tidyGroup{SourceID: c.SourceID, Group: c.Group}] = true
	}
	if !resume && !refresh && (result.Total == 0 || len(ids) > 0 && len(ids) != result.Total) {
		return result, core.ErrNotFound
	}
	peer := func(i int) tidyPeer {
		c := &list[i]
		raw := c.ProviderName
		if raw == "" {
			raw = c.Name
		}
		return tidyPeer{target: targetFromSummary(*c), name: c.Name, raw: raw, eligible: c.Kind == "iptv" && c.SourceID != "" && c.MergedInto == "", fixed: c.ownerLabel || c.Tidy != nil && c.Tidy.KeepOriginal}
	}
	// Review must preserve channel order. On apply, process complete groups
	// together so collision tables do not stay resident for the entire list.
	var peers map[tidyGroup][]int
	groupAt := func(i int) tidyGroup {
		return tidyGroup{SourceID: list[i].SourceID, Group: list[i].Group}
	}
	if save && len(page)+len(excludedRows) > 2048 && len(groups) > 1 &&
		(plan.clean.all || len(plan.clean.providers)+len(plan.clean.owners) > 0) {
		peers = make(map[tidyGroup][]int, len(groups))
		for i := range list {
			key := groupAt(i)
			if groups[key] {
				peers[key] = append(peers[key], i)
			}
		}
		byGroup := func(a, b int) int {
			x, y := groupAt(a), groupAt(b)
			if x.SourceID != y.SourceID {
				return strings.Compare(x.SourceID, y.SourceID)
			}
			return strings.Compare(x.Group, y.Group)
		}
		slices.SortStableFunc(page, byGroup)
		slices.SortStableFunc(excludedRows, byGroup)
	} else {
		plan.prepareGroupPage(len(list), groups, peer)
	}
	q := s.o.DB
	current, err := tidyGeneration(ctx, q)
	if err != nil {
		return result, err
	}
	if current != gen {
		return result, ErrChannelChanged
	}

	// Keep reads, label parsing and artwork work outside the writer. Each
	// committed chunk hands the writer back to playback and history. An
	// intervening edit invalidates the remaining work, including on a peer.
	if save && !resume {
		token = randomID()
		defer s.releaseTidy(ctx, token)
		job := tidyIntent{Request: intent, Generation: gen, MembershipChange: req.membershipChange}
		if req.All && !req.Restore {
			job.Reviewed = policy.Clean.Groups
		}
		if err = s.prepareTidy(ctx, token, job, list, eligible); err != nil {
			return result, err
		}
	}
	committed := false
	defer func() {
		if committed {
			s.lineupMu.Lock()
			if s.lineupIDsRev == startGeneration {
				s.lineupIDsRev = gen
			}
			s.lineupMu.Unlock()
			s.bumpLineup()
		}
	}()
	timing, _ := ctx.Value(tidyWriterTiming{}).(func(bool))
	write := func(patches []channelPatchEntry, remove []string, finish bool) error {
		// Playback and history take the next available writer turn.
		ctx := store.WithSQLiteBackgroundWriter(ctx)
		tx, err := s.beginOwnerGroupWrite(ctx)
		if err != nil {
			return err
		}
		if timing != nil {
			timing(true)
			defer timing(false)
		}
		defer tx.Rollback()
		before, err := tidyGeneration(ctx, tx)
		if err != nil {
			return err
		}
		if before != gen {
			return ErrChannelChanged
		}
		if err := s.markTidy(ctx, tx, token, patches, remove, finish, policy); err != nil {
			return err
		}
		dialect := store.DialectOf(s.o.DB)
		if len(remove) > 0 {
			// All rows in a simple restore have the same operation. Bind
			// the path once, avoiding a CASE expression for every row.
			expr, path := "json_remove(data, ?)", "$.tidy"
			if dialect == store.Postgres {
				expr, path = "(data::jsonb - CAST(? AS text))::text", "tidy"
			}
			if err := patchChannels(ctx, tx, expr, path, remove); err != nil {
				return err
			}
		} else if err := patchChannelEntries(ctx, tx, dialect, patches); err != nil {
			return err
		}
		next, err := tidyGeneration(ctx, tx)
		if err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		gen = next
		committed = true
		result.Changed += len(patches) + len(remove)
		return nil
	}
	batch := make([]Channel, 0, 128)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		var logos map[string]string
		var needLogos bool
		for _, c := range batch {
			if !lastRule && (c.Logo == "" || tidyFlags(c).CleanLogo) && c.GuideID != "" {
				needLogos = true
			}
		}
		if needLogos {
			logos = guideChannelLogos(ctx, q, batch)
			if logos == nil {
				return core.ErrNotAvailable
			}
		}
		patches := make([]channelPatchEntry, 0, len(batch))
		for _, c := range batch {
			flags := tidyFlags(c)
			// An unchecked channel must remain untouched by the continuing rule.
			excluded := except[c.ID]
			if resume && !match.matches(targetFromChannel(c)) && !ids[c.ID] {
				if child := frozen[c.ID]; child.touched && excluded {
					flags.KeepOriginal = child.keepOriginal
				}
			} else if excluded || ids[c.ID] {
				flags.KeepOriginal = req.Restore != excluded
			}
			next, err := plan.decorate(c, flags, logos[c.ID])
			if err != nil {
				return err
			}
			if !save {
				row := tidyRow{ID: c.ID, Number: c.Number, Name: c.Name, SourceID: c.SourceID, Group: c.Group, NextName: next.Name, Hidden: tidyFlags(next).Heading}
				if c.Logo != "" {
					row.Logo = "/ether/api/livetv/channels/" + url.PathEscape(c.ID) + "/logo"
				}
				if next.Logo == c.Logo {
					row.NextLogo = row.Logo
				} else if next.Logo != "" {
					row.NextLogo = s.tidyLogoPath(c.ID, next.Logo)
				}
				result.Rows = append(result.Rows, row)
				continue
			}
			if c.Name == next.Name && c.ProviderName == next.ProviderName && c.Logo == next.Logo && c.LogoMatched == next.LogoMatched && reflect.DeepEqual(c.Tidy, next.Tidy) {
				continue
			}
			patch, err := tidyPatch(next)
			if err != nil {
				return err
			}
			patches = append(patches, patch)
		}
		for chunk := range slices.Chunk(patches, 32) {
			if err := write(chunk, nil, false); err != nil {
				return err
			}
		}
		batch = batch[:0]
		return nil
	}
	for phase, positions := range [][]int{excludedRows, page} {
		parts := slices.Chunk(positions, cap(batch))
		if streamUndo && phase == 1 {
			parts = tidyUndoPositions(len(list), cap(batch), eligible)
		}
		for part := range parts {
			if peers != nil {
				// At most one collision table per group touching this page.
				// Keep a spanning group for the following page.
				var last tidyGroup
				for _, pos := range part {
					key := groupAt(pos)
					if key == last {
						continue
					}
					last = key
					if _, ok := plan.groups[key]; ok {
						continue
					}
					members := peers[key]
					groupPlan := *plan
					groupPlan.prepareGroupPage(len(members), nil, func(i int) tidyPeer { return peer(members[i]) })
					if plan.groups == nil {
						plan.groups = make(map[tidyGroup]*labelGroup)
					}
					plan.groups[key] = groupPlan.groups[key]
				}
			}
			keys := make([]string, len(part))
			for j, i := range part {
				keys[j] = list[i].ID
			}
			if streamUndo {
				// Newer rows store the provider name unchanged. Removing only
				// their decoration needs no stream, archive or guide payload.
				simple, remaining, err := s.tidyUndoPage(ctx, keys)
				if err != nil {
					return result, err
				}
				for chunk := range slices.Chunk(simple, 32) {
					if err := write(nil, chunk, false); err != nil {
						return result, err
					}
				}
				keys = remaining
				if len(keys) == 0 {
					continue
				}
			}
			full, err := s.readChannelsByIDs(ctx, keys, make(map[string]Channel, len(keys)))
			if err != nil {
				return result, err
			}
			for _, id := range keys {
				c, ok := full[id]
				if !ok {
					return result, ErrChannelChanged
				}
				batch = append(batch, c)
			}
			if err := flush(); err != nil {
				return result, err
			}
			if peers != nil {
				key := groupAt(part[len(part)-1])
				group := plan.groups[key]
				clear(plan.groups)
				plan.groups[key] = group
			}
		}
	}
	if save {
		if err := write(nil, nil, true); err != nil {
			return result, err
		}
	}
	return result, nil
}

// Reuse one selection page when the last group rule is removed. Exclusions
// and owner edits are read from the current rows inside each page.
func tidyUndoPositions(count, size int, eligible func(int) bool) iter.Seq[[]int] {
	return func(yield func([]int) bool) {
		page := make([]int, 0, size)
		for i := range count {
			if !eligible(i) {
				continue
			}
			page = append(page, i)
			if len(page) == size {
				if !yield(page) {
					return
				}
				page = page[:0]
			}
		}
		if len(page) > 0 {
			yield(page)
		}
	}
}

// Read just the optional extension. Old automatic names, changed logos
// and explicit exceptions need the ordinary restore logic. A concurrent
// mutation is rejected by the same generation fence as a full page.
func (s *Service) tidyUndoPage(ctx context.Context, ids []string) ([]string, []string, error) {
	dialect := store.DialectOf(s.o.DB)
	col := store.JSONText(dialect, "data", "tidy")
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	rows, err := s.o.DB.QueryContext(ctx, "SELECT id,"+col+" FROM livetv_channels WHERE id IN ("+marks+")", args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var count int
	simple := make([]string, 0, len(ids))
	var remaining []string
	for rows.Next() {
		var id string
		var data []byte
		if err := rows.Scan(&id, &data); err != nil {
			return nil, nil, err
		}
		count++
		if len(data) == 0 {
			continue
		}
		var t ChannelTidy
		if err := json.Unmarshal(data, &t); err != nil {
			return nil, nil, err
		}
		if t.CleanLogo || t.KeepOriginal || t.CleanName && t.DisplayName == "" {
			remaining = append(remaining, id)
		} else {
			simple = append(simple, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if count != len(ids) {
		return nil, nil, ErrChannelChanged
	}
	return simple, remaining, nil
}

// SQLite's json_patch recursively merges objects, while PostgreSQL replaces
// nested objects. Explicit clears give both backends identical behaviour.
func tidyPatch(c Channel) (channelPatchEntry, error) {
	c = storedTidyChannel(c)
	// A null removes missing keys in SQLite. Keep the common clean-name
	// patch small on disk rather than adding every false flag to every row.
	on := func(value bool) any {
		if value {
			return true
		}
		return nil
	}
	text := func(value string) any {
		if value != "" {
			return value
		}
		return nil
	}
	var flags any
	if t := c.Tidy; t != nil {
		flags = map[string]any{
			"displayName": text(t.DisplayName), "heading": on(t.Heading), "cleanName": on(t.CleanName),
			"cleanLogo": on(t.CleanLogo), "keepOriginal": on(t.KeepOriginal),
		}
	}
	data, err := json.Marshal(map[string]any{"name": c.Name, "providerName": text(c.ProviderName), "logo": text(c.Logo), "logoMatched": on(c.LogoMatched), "tidy": flags})
	return channelPatchEntry{id: c.ID, payload: string(data)}, err
}

// A short-lived, channel-bound reference lets the existing owner logo proxy
// serve a proposed logo without disclosing the index URL or fetching it again.
func (s *Service) tidyLogoPath(id, logo string) string {
	if s.o.Sealer == nil {
		return ""
	}
	expiry := s.o.Now().Add(15 * time.Minute).Unix()
	raw, _ := json.Marshal(tidyLogo{URL: logo, Until: expiry})
	token, err := s.o.Sealer.SealField(string(raw), "livetv_tidy_logo", id)
	if err != nil {
		return ""
	}
	return "/ether/api/livetv/tidy/logo/" + url.PathEscape(id) + "?image=" + base64.RawURLEncoding.EncodeToString([]byte(token))
}

type tidyLogo struct {
	URL   string
	Until int64
}

func (s *Service) openTidyLogo(id, token string) string {
	if s.o.Sealer == nil || len(token) > 16384 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return ""
	}
	plain, legacy, err := s.o.Sealer.OpenField(string(raw), "livetv_tidy_logo", id)
	if legacy || err != nil {
		return ""
	}
	var logo tidyLogo
	if json.Unmarshal([]byte(plain), &logo) != nil || logo.Until <= s.o.Now().Unix() || !validHTTP(logo.URL) {
		return ""
	}
	return logo.URL
}
