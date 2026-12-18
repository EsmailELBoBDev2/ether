package plex

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend/kit/responseexpiry"

	"github.com/braedonsaunders/ether/internal/frontend"
)

const publishedHubRevisionParam = "etherRowRevision"

type publishedHubPresentation struct {
	Hub        frontend.Hub
	Key        string
	Section    int
	Plain      bool
	Included   bool
	NoPromoted bool
}

type publishedHubCut struct {
	items      []frontend.Title
	total      int
	generation string
	ready      bool
}

// Stage an immutable generation while continuing to display and link the
// newest committed cut. An unchanged membership needs no writer work.
func (s *Server) publishHubMembership(ctx context.Context, pr *Request, hs hubSpec, hc hubCtx, items []frontend.Title, preview int) publishedHubCut {
	keys := make([]frontend.RatingKey, 0, len(items))
	seen := make(map[frontend.RatingKey]bool, len(items))
	members := make([]frontend.Title, 0, len(items))
	for _, item := range items {
		if item.Key != 0 && !seen[item.Key] {
			seen[item.Key] = true
			keys = append(keys, item.Key)
			members = append(members, item)
		}
	}
	if preview <= 0 {
		preview = math.MaxInt
	}
	cut := publishedHubCut{items: members[:min(preview, len(members))], total: len(members)}
	scope, ok := s.shelfAuthorizationScope(ctx, pr)
	if !ok || ctx.Err() != nil {
		return cut
	}
	wire, err := json.Marshal(keys)
	if err != nil {
		return cut
	}
	// The authorization scope carries the policy epoch. Order-sensitive keys
	// capture all other inputs that affect membership.
	identity := fmt.Appendf(wire, "|%s|%s|%d|%d", scope, hs.ID, hc.section, hc.related)
	generation := fmt.Sprintf("%x", sha256.Sum256(identity))
	cacheKey := scope + "|" + hs.ID + "|" + generation
	hs.Items, hs.Backfill, hs.PublishedItems, hs.More = members, nil, nil, false
	hs.publishedParent = hc.related
	hs.membershipChecked, hs.publishedMembership = true, true
	db := s.runtimeDB()
	if db == nil {
		cut.ready = s.storeEmittedHub(ctx, cacheKey, hs, hc, false)
		return cut
	}

	var stored, storedKeys string
	err = db.QueryRowContext(ctx, `
SELECT generation,keys_json FROM plex_shelf_generations
 WHERE scope=? AND hub_id=? AND hub_id<>'' AND hub_section=? AND hub_parent=?
 ORDER BY CASE WHEN generation=? THEN 0 ELSE 1 END, hub_published_at DESC, generation DESC LIMIT 1`,
		scope, hs.ID, hc.section, hc.related, generation).Scan(&stored, &storedKeys)
	if err == nil && stored == generation {
		s.storeEmittedHub(ctx, cacheKey, hs, hc, true)
		cut.generation, cut.ready = generation, true
		return cut
	}
	// Expire a response that used the previous cut as soon as the writer
	// confirms this generation. The deadline also covers a dropped batch.
	responseexpiry.Note(ctx, s.now().Add(time.Second))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return cut
	}
	s.storeEmittedHub(ctx, cacheKey, hs, hc, false)
	responseexpiry.From(ctx).Depend(responseexpiry.Checks{func(context.Context) bool {
		s.emittedHubMu.Lock()
		defer s.emittedHubMu.Unlock()
		return !s.emittedHubs[cacheKey].persisted
	}})
	row := hs.Hub
	row.Items = nil
	presentation := publishedHubPresentation{Hub: row, Key: hs.key, Plain: hs.plain, Included: hs.included, NoPromoted: hs.noPromoted}
	if hs.renderSec != nil {
		presentation.Section = hs.renderSec.ID
	}
	data, err := json.Marshal(presentation)
	if err != nil {
		return cut
	}
	now := s.now()
	s.stageShelf(ctx, shelfWrite{
		generation: generation, scope: scope, path: shelfPath(hubItemsKey(hs.Hub, hc)),
		keys: keys, expires: now.Add(shelfRetention).Unix(), hubID: hs.ID, hubSection: hc.section,
		hubParent: hc.related, hubPresentation: string(data), hubPublishedAt: now.UnixNano(),
	})
	if stored != "" {
		var previous []frontend.RatingKey
		if json.Unmarshal([]byte(storedKeys), &previous) == nil {
			if selected, ok := s.publishedHubTitles(ctx, pr, previous[:min(preview, len(previous))]); ok {
				return publishedHubCut{items: selected, total: len(previous), generation: stored, ready: true}
			}
		}
	}
	return cut
}

// Older links include the time the publisher offered the generation. They
// still resolve by content hash after the rollout.
func hubRevisionGeneration(revision string) string {
	_, generation, found := strings.Cut(revision, ".")
	if found {
		return generation
	}
	return revision
}

func (s *Server) localPublishedHub(scope, id, generation string, parent frontend.RatingKey, sections []int) emittedHub {
	now := s.now()
	section := 0
	if len(sections) == 1 {
		section = sections[0]
	}
	s.emittedHubMu.Lock()
	defer s.emittedHubMu.Unlock()
	if generation != "" {
		return s.emittedHubs[scope+"|"+id+"|"+generation]
	}
	var entry emittedHub
	for key, current := range s.emittedHubs {
		if !current.spec.publishedMembership || !strings.HasPrefix(key, scope+"|") ||
			current.spec.ID != id || !now.Before(current.expires) || (parent != 0 && current.related != parent) ||
			(current.section != 0 && len(sections) > 0 && !containsInt(sections, current.section)) {
			continue
		}
		sameSection := current.section == section
		entrySameSection := entry.section == section
		if entry.serial == 0 || sameSection && !entrySameSection || sameSection == entrySameSection && current.serial > entry.serial {
			entry = current
		}
	}
	return entry
}

func (s *Server) authorizePublishedHub(ctx context.Context, pr *Request, section int, parent, requestedParent frontend.RatingKey, hub frontend.Hub, sections []int) bool {
	return (section == 0 || (len(sections) == 0 || containsInt(sections, section)) && s.canSeeSectionCtx(ctx, pr.User, section)) &&
		(requestedParent == 0 || parent == requestedParent) &&
		(parent == 0 || s.relatedSourceVisible(ctx, pr, parent)) &&
		(section != 0 || s.hubInSections(ctx, hub, sections))
}

func (s *Server) readPublishedHub(ctx context.Context, pr *Request, id, revision, metadataID string, sections []int, paging bool) (hubSpec, bool, error) {
	scope, valid := s.shelfAuthorizationScope(ctx, pr)
	if !valid {
		return hubSpec{}, false, frontend.ErrNotAvailable
	}
	generation := hubRevisionGeneration(revision)
	parent, _ := frontend.ParseRatingKey(metadataID)
	db := s.runtimeDB()
	if db == nil {
		entry := s.localPublishedHub(scope, id, generation, parent, sections)
		if entry.spec.publishedMembership && s.now().Before(entry.expires) {
			return s.pageLocalPublishedHub(ctx, pr, entry, parent, sections, paging)
		}
		return hubSpec{}, false, nil
	}
	query := `SELECT generation, hub_section, hub_parent, hub_presentation, member_count
 FROM plex_shelf_generations WHERE scope=? AND hub_id=? AND hub_id<>''`
	args := []any{scope, id}
	if generation != "" {
		query += " AND generation=?"
		args = append(args, generation)
	} else {
		if parent != 0 {
			query += " AND hub_parent=?"
			args = append(args, parent)
		}
		if len(sections) > 0 {
			query += " AND (hub_section=0 OR hub_section IN (" + strings.TrimSuffix(strings.Repeat("?,", len(sections)), ",") + "))"
			for _, section := range sections {
				args = append(args, section)
			}
		}
		preferred := 0
		if len(sections) == 1 {
			preferred = sections[0]
		}
		query += " ORDER BY CASE WHEN hub_section=? THEN 0 ELSE 1 END, hub_published_at DESC, generation DESC LIMIT 1"
		args = append(args, preferred)
	}
	var section, total int
	var related frontend.RatingKey
	var data string
	err := db.QueryRowContext(ctx, query, args...).Scan(&generation, &section, &related, &data, &total)
	if errors.Is(err, sql.ErrNoRows) {
		return hubSpec{}, false, nil
	}
	if err != nil {
		return hubSpec{}, false, err
	}
	entry := s.localPublishedHub(scope, id, generation, parent, sections)
	if entry.persisted && s.now().Before(entry.expires) {
		return s.pageLocalPublishedHub(ctx, pr, entry, parent, sections, paging)
	}
	var presentation publishedHubPresentation
	if err := json.Unmarshal([]byte(data), &presentation); err != nil {
		return hubSpec{}, false, err
	}
	if !s.authorizePublishedHub(ctx, pr, section, related, parent, presentation.Hub, sections) {
		return hubSpec{}, false, frontend.ErrNotFound
	}
	hs := hubSpec{
		Hub: presentation.Hub, key: presentation.Key, plain: presentation.Plain, included: presentation.Included,
		noPromoted: presentation.NoPromoted, membershipChecked: true, publishedMembership: true, publishedParent: related,
	}
	renderSection := presentation.Section
	if renderSection == 0 {
		renderSection = section
	}
	if renderSection != 0 {
		sec, ok := s.sectionByIDCtx(ctx, renderSection)
		if !ok || !s.canSeeSectionCtx(ctx, pr.User, sec.ID) {
			return hubSpec{}, false, frontend.ErrNotFound
		}
		hs.renderSec = &sec
		ctx = s.withSectionVisibilityScope(ctx, sec, pr.User)
	}
	start, end := 0, total
	if paging {
		start, end = pr.window(total)
		hs.listingTotal = &total
	}
	keys, err := s.shelfPageKeys(ctx, generation, shelfGeneration{}, start, end)
	if errors.Is(err, frontend.ErrNotAvailable) {
		// A superseded generation can be pruned between the header and the
		// ordinal read. Let the caller resolve the current publication.
		return hubSpec{}, false, nil
	}
	if err != nil {
		return hubSpec{}, false, err
	}
	items, ok := s.publishedHubTitles(ctx, pr, keys)
	if !ok {
		return hubSpec{}, false, frontend.ErrNotAvailable
	}
	hs.Items = items
	return hs, true, nil
}

func (s *Server) pageLocalPublishedHub(ctx context.Context, pr *Request, entry emittedHub, parent frontend.RatingKey, sections []int, paging bool) (hubSpec, bool, error) {
	hs := entry.spec
	if !s.authorizePublishedHub(ctx, pr, entry.section, entry.related, parent, hs.Hub, sections) {
		return hubSpec{}, false, frontend.ErrNotFound
	}
	if paging {
		total := len(hs.Items)
		start, end := pr.window(total)
		hs.Items, hs.listingTotal = hs.Items[start:end], &total
	}
	hs.Items = slices.Clone(hs.Items)
	return hs, true, nil
}

func (s *Server) publishedHubTitles(ctx context.Context, pr *Request, keys []frontend.RatingKey) ([]frontend.Title, bool) {
	var catalogue, kinds []frontend.RatingKey
	for _, key := range keys {
		if s.isExpKindKey(key) {
			kinds = append(kinds, key)
		} else {
			catalogue = append(catalogue, key)
		}
	}
	items, ok := s.shelfTitles(ctx, pr, shelfGeneration{}, catalogue)
	if !ok {
		return nil, false
	}
	if len(kinds) == 0 {
		return items, true
	}
	byKey := s.kindItemsBatch(frontend.WithNoContainerExpand(ctx), pr, kinds)
	if len(byKey) != len(kinds) {
		return nil, false
	}
	out := make([]frontend.Title, 0, len(keys))
	for _, key := range keys {
		if title, ok := byKey[key]; ok {
			out = append(out, title)
		} else {
			out = append(out, items[0])
			items = items[1:]
		}
	}
	return out, true
}

func (s *Server) resolvePublishedHub(ctx context.Context, pr *Request, id, revision, metadataID string, sections []int, paging bool) (hubSpec, bool, error) {
	if hs, ok, err := s.readPublishedHub(ctx, pr, id, revision, metadataID, sections, paging); ok || err != nil {
		return hs, ok, err
	}
	if revision != "" {
		if hs, ok, err := s.readPublishedHub(ctx, pr, id, "", metadataID, sections, paging); ok || err != nil {
			return hs, ok, err
		}
	}
	// Promoted rows also expose a library-suffixed identifier. Its key may
	// still have been published under the producer ID for the same section.
	if base, library, scoped := strings.Cut(id, "@"); scoped {
		if lib, err := strconv.ParseInt(library, 10, 64); err == nil {
			if sec, ok := s.sectionForLibraryCtx(ctx, frontend.LibraryID(lib)); ok &&
				(len(sections) == 0 || containsInt(sections, sec.ID)) {
				sections = []int{sec.ID}
				if hs, ok, err := s.readPublishedHub(ctx, pr, base, "", metadataID, sections, paging); ok || err != nil {
					return hs, ok, err
				}
			}
		}
	}
	// A legacy direct link may precede the first publication of a row.
	return s.publishColdHub(ctx, pr, id, sections, metadataID, paging)
}
