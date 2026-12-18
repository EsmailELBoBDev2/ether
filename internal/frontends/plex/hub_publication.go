package plex

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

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

// Publish immutable ordinals through the same queue as other shelf
// generations. The local cache also covers requests before the queue commits.
func (s *Server) publishHubMembership(ctx context.Context, pr *Request, hs hubSpec, hc hubCtx, items []frontend.Title) ([]frontend.Title, string) {
	scope, ok := s.shelfAuthorizationScope(ctx, pr)
	if !ok || ctx.Err() != nil {
		return items, ""
	}
	rev, _, err := s.homeRevision(ctx, pr.User)
	if err != nil {
		return items, ""
	}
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
	hs.Items, hs.Backfill, hs.PublishedItems, hs.More = nil, nil, nil, false
	presentation := publishedHubPresentation{Hub: hs.Hub, Key: hs.key, Plain: hs.plain, Included: hs.included, NoPromoted: hs.noPromoted}
	if hs.renderSec != nil {
		presentation.Section = hs.renderSec.ID
	}
	data, err := json.Marshal(presentation)
	if err != nil {
		return items, ""
	}
	wire, err := json.Marshal(keys)
	if err != nil {
		return items, ""
	}
	identity := fmt.Appendf(wire, "|%s|%s|%d|%d|%+v|%s", scope, hs.ID, hc.section, hc.related, rev, data)
	generation := fmt.Sprintf("%x", sha256.Sum256(identity))
	now := s.now()
	hs.Items = members
	hs.publishedParent = hc.related
	hs.membershipChecked, hs.publishedMembership = true, true
	cached := s.storeEmittedHub(ctx, scope+"|"+hs.ID+"|"+generation, hs, hc)
	if s.runtimeDB() != nil {
		s.stageShelf(ctx, shelfWrite{
			generation: generation, scope: scope, path: shelfPath(hubItemsKey(hs.Hub, hc)),
			keys: keys, expires: now.Add(shelfRetention).Unix(), hubID: hs.ID, hubSection: hc.section,
			hubParent: hc.related, hubPresentation: string(data), hubPublishedAt: now.UnixNano(),
		})
	} else if !cached {
		return items, ""
	}
	return members, strconv.FormatInt(now.UnixMilli(), 10) + "." + generation
}

func hubRevisionGeneration(revision string) (string, time.Time) {
	stamp, generation, found := strings.Cut(revision, ".")
	if !found {
		return revision, time.Time{}
	}
	millis, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil {
		return revision, time.Time{}
	}
	return generation, time.UnixMilli(millis)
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
	generation, _ := hubRevisionGeneration(revision)
	parent, _ := frontend.ParseRatingKey(metadataID)
	db := s.runtimeDB()
	if generation != "" || db == nil {
		entry := s.localPublishedHub(scope, id, generation, parent, sections)
		if entry.spec.publishedMembership && s.now().Before(entry.expires) {
			return s.pageLocalPublishedHub(ctx, pr, entry, parent, sections, paging)
		}
	}
	if db == nil {
		return hubSpec{}, false, nil
	}
	query := `SELECT generation, hub_section, hub_parent, hub_presentation, member_count
 FROM plex_shelf_generations WHERE scope=? AND hub_id=? AND hub_id<>'' AND expires_at>=?`
	args := []any{scope, id, s.now().Unix()}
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
		if revision == "" {
			entry := s.localPublishedHub(scope, id, "", parent, sections)
			if entry.spec.publishedMembership {
				return s.pageLocalPublishedHub(ctx, pr, entry, parent, sections, paging)
			}
		}
		return hubSpec{}, false, nil
	}
	if err != nil {
		return hubSpec{}, false, err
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
		// A peer can receive a new link while the publisher's coalesced
		// write is still pending. Retry that revision instead of switching
		// the page to a different generation during the publication window.
		_, at := hubRevisionGeneration(revision)
		age := s.now().Sub(at)
		if s.runtimeDB() != nil && !at.IsZero() && age > -2*shelfWriteTimeout && age < 2*shelfWriteTimeout {
			timer := time.NewTimer(2 * shelfCoalesce)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-ctx.Done():
				return hubSpec{}, false, ctx.Err()
			}
			if hs, ok, err := s.readPublishedHub(ctx, pr, id, revision, metadataID, sections, paging); ok || err != nil {
				return hs, ok, err
			}
			return hubSpec{}, false, frontend.ErrNotAvailable
		}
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
