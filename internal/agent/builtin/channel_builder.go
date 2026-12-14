package builtin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/agent/tools"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/livetv"
	"github.com/braedonsaunders/ether/internal/onair"
)

type channelCommercials interface {
	ImportChannelCommercials(context.Context, string, []string) (onair.Reel, error)
}

// resolveChannelItems turns model-selected keys back into canonical catalogue
// items. The model never gets to supply identity-adjacent metadata, and a key
// that disappeared or resolves to a different title fails visibly instead of
// leaving a broad filter or stale draft to fill the channel with other films.
func resolveChannelItems(ctx context.Context, catalog CatalogService, selected []livetv.Item, scope string) ([]livetv.Item, string, error) {
	items := make([]livetv.Item, 0, len(selected))
	for _, item := range selected {
		title, err := catalog.Get(ctx, item.Key)
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			return nil, "", err
		}
		if err != nil || title == nil {
			label := strings.TrimSpace(item.Title)
			if label == "" {
				label = fmt.Sprintf("catalogue key %d", item.Key)
			}
			return nil, fmt.Sprintf("%s could not use %q because its catalogue key no longer resolves; the draft was left unchanged", scope, label), nil
		}
		if supplied := strings.TrimSpace(item.Title); supplied != "" && !strings.EqualFold(supplied, strings.TrimSpace(title.Title)) {
			return nil, fmt.Sprintf("%s could not use %q because catalogue key %d resolves to %q; the draft was left unchanged", scope, supplied, item.Key, title.Title), nil
		}
		if title.Type == core.TypeShow {
			episodes, ok := catalog.(interface {
				Grandchildren(context.Context, core.RatingKey) ([]core.Title, error)
			})
			if !ok {
				return nil, fmt.Sprintf("Choose episodes from %q to add them to the channel.", title.Title), nil
			}
			resolved, err := livetv.ShowProgrammes(ctx, episodes, title.Key, 10000-len(items))
			if err != nil {
				return nil, "", err
			}
			if len(resolved) == 0 {
				return nil, fmt.Sprintf("%q has no episodes available to add.", title.Title), nil
			}
			items = append(items, resolved...)
			continue
		}
		if title.Runtime < time.Second {
			return nil, fmt.Sprintf("%s could not use %q because its running time is unavailable; the draft was left unchanged", scope, title.Title), nil
		}
		if len(items) == 10000 {
			return nil, "", tools.Userf("channel exceeds 10000 programmes")
		}
		items = append(items, livetv.ItemFromTitle(*title))
	}
	return items, "", nil
}

// Explicit selections take priority over selectors kept in the saved draft.
func normalizeChannelSelection(c *livetv.Channel, base, input livetv.Channel, patch map[string]json.RawMessage) {
	switch {
	case len(input.Items) > 0:
		c.Collection, c.Filter, c.Sources = 0, nil, nil
	case len(input.Sources) > 0:
		c.Items, c.Collection, c.Filter = nil, 0, nil
	case input.Collection != 0:
		c.Items, c.Filter, c.Sources = nil, nil, nil
	case input.Filter != nil:
		c.Items, c.Collection, c.Sources = nil, 0, nil
	default:
		// An explicit clear of the last selector also clears its old snapshot.
		if len(c.Sources) == 0 && c.Collection == 0 && c.Filter == nil &&
			(len(base.Sources) > 0 || base.Collection != 0 || base.Filter != nil) {
			if patch["items"] == nil {
				c.Items = nil
			}
		}
	}
}

// Hydrate only lists that are inputs to expansion. Other source kinds carry
// preview Items that will be rebuilt from their selectors.
func resolveChannelSources(ctx context.Context, catalog CatalogService, sources []livetv.ProgramSource, scope string, depth int) (string, error) {
	if len(sources) == 0 {
		return "", nil
	}
	if depth > 8 || len(sources) > 100 {
		return "", tools.Userf("too many programming sources")
	}
	for i := range sources {
		src := &sources[i]
		switch src.Kind {
		case "mix":
			if issue, err := resolveChannelSources(ctx, catalog, src.Sources, scope, depth+1); issue != "" || err != nil {
				return issue, err
			}
			continue
		case "", "items", "collection", "filter":
			if src.Collection != 0 || src.Filter != nil {
				continue
			}
		case "movies":
			if src.Filter != nil && src.Pool > 0 {
				continue
			}
		default:
			continue
		}
		items, issue, err := resolveChannelItems(ctx, catalog, src.Items, scope)
		if issue != "" || err != nil {
			return issue, err
		}
		src.Items = items
	}
	return "", nil
}

func validateChannelDraft(c livetv.Channel, links []string) error {
	if c.Kind != "virtual" || strings.TrimSpace(c.Name) == "" || len(c.Name) > 120 || strings.TrimSpace(c.Number) == "" || len(c.Number) > 32 {
		if strings.TrimSpace(c.Name) == "" || len(c.Name) > 120 {
			return tools.Userf("channel.name must contain 1–120 characters")
		}
		if strings.TrimSpace(c.Number) == "" || len(c.Number) > 32 {
			return tools.Userf("channel.number must contain 1–32 characters (a string, for example \"101\")")
		}
		return tools.Userf("channel.kind must be virtual")
	}
	if len(c.Items) > 10000 || len(c.Blocks) > 48 || len(c.Sources) > 32 || len(links) > 30 {
		return tools.Userf("channel proposal exceeds limits")
	}
	for i, b := range c.Blocks {
		for _, other := range c.Blocks[:i] {
			shared := len(b.Days) == 0 || len(other.Days) == 0
			for _, x := range b.Days {
				for _, y := range other.Days {
					shared = shared || x == y
				}
			}
			if shared && b.Start < other.End && other.Start < b.End {
				return tools.Userf("time blocks overlap")
			}
		}
		if b.Start < 0 || b.End > b.Start+1440 || b.End > 1440 || b.End <= b.Start || len(b.Items) > 10000 || len(b.Sources) > 32 {
			return tools.Userf("invalid time block")
		}
		for _, day := range b.Days {
			if day < 0 || day > 6 {
				return tools.Userf("invalid weekday")
			}
		}
	}
	for _, raw := range links {
		u, e := url.Parse(raw)
		if e != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
			return tools.Userf("commercials require HTTPS YouTube or Vimeo links")
		}
		h := strings.ToLower(u.Hostname())
		if h != "youtu.be" && h != "youtube.com" && h != "www.youtube.com" && h != "vimeo.com" && h != "www.vimeo.com" {
			return tools.Userf("commercials require YouTube or Vimeo links")
		}
	}
	return nil
}

func channelBuilderTools(d Deps) []tools.Tool {
	itemSchema := map[string]any{"type": "object", "additionalProperties": false, "required": []string{"key"}, "properties": map[string]any{
		"key":   map[string]any{"type": "integer", "minimum": 1, "description": "Exact Ether key returned by catalog_search; never a TMDB/IMDb id or result position"},
		"title": pString("Exact returned title (used to detect a mismatched key)", 200),
	}}
	filterSchema := map[string]any{"type": "object", "additionalProperties": true, "description": "Catalogue rules, e.g. {type:movie,genres:[Comedy],yearFrom:1980,yearTo:1989}"}
	blockSchema := map[string]any{"type": "object", "additionalProperties": true, "properties": map[string]any{
		"name": pString("Daypart name", 120), "start": pInt("Start minute after midnight", 0, 1439), "end": pInt("End minute after midnight", 1, 1440),
		"days":       map[string]any{"type": "array", "maxItems": 7, "items": pInt("Weekday, Sunday=0", 0, 6)},
		"items":      map[string]any{"type": "array", "maxItems": 200, "description": "Exact catalogue selections; when non-empty these replace collection/filter/sources in this block", "items": itemSchema},
		"collection": map[string]any{"type": "integer", "minimum": 1}, "filter": filterSchema,
	}}
	return []tools.Tool{tool(tools.Tool{Name: "livetv_channel_apply", OpenWorld: true, Title: "Apply channel", Description: `Propose creating or updating a virtual channel. Returns a reviewable before/after and never writes until owner approval. Submit channel programming fields (unrelated access and stream settings are preserved): id (empty for new), name, number, kind=virtual, enabled, items [{key,title}], collection, filter, sources, blocks [{name,start,end,days,items,mode,collection,filter,sources}], mode (order,shuffle,random,marathon,newest), timezone, look. Catalogue and collection keys must be JSON numbers, not strings. Copy each exact Ether key from catalog_search; never use a TMDB/IMDb id or a result position. A supplied programming source replaces the previous source. If several are supplied together, exact items take priority, then weighted sources, then a collection, then a filter. Set marathonKey to zero to clear the chosen series. Filters use {type:"movie"|"show",genres:["Comedy"],yearFrom:1980,yearTo:1989,minVotes:100,minRating:6}. Prefer bounded collection/filter sources only when they express the requested set; enumerate exact search results for a finite named set that the filter cannot express. Ether resolves explicit keys and supplies canonical titles and runtimes. No theme or branding: omit style and channel.look; do not call look_draft. Optional style is a complete validated 9-role On Air look from look_draft (covering ident, upnext, tonight, break, back, offair, welcome, lowerthird, bug); complete all 9 roles before calling livetv_channel_apply. It is saved only on Apply. commercialLinks holds at most 30 HTTPS YouTube/Vimeo video links, downloaded only on Apply, each limited to 120 seconds. Use web_search to find links from search terms first. Preserve all unrelated fields on updates.`, InputSchema: schema(map[string]any{"editorChannel": map[string]any{"type": "object", "additionalProperties": true, "description": "Host-provided unsaved channel; never set this yourself"}, "expectedRevision": pString("Opaque revision for approval replay; omit on first proposal", 64), "channel": map[string]any{"type": "object", "description": "Channel programming. For a new channel provide name and number. Optional fields may be omitted; no theme means omit look and style.", "additionalProperties": true, "properties": map[string]any{
		"id":   pString("Existing channel id; omit for a new channel", 128),
		"name": pString("Channel name", 120), "number": pString("Channel number as a string, e.g. 101", 32),
		"kind": pEnum("Channel kind", "virtual"), "enabled": pBool("Whether the channel is enabled"),
		"mode":       pEnum("Programming order", "order", "shuffle", "random", "marathon", "newest"),
		"items":      map[string]any{"type": "array", "maxItems": 200, "description": "Exact catalogue selections; when non-empty these replace collection/filter/sources", "items": itemSchema},
		"collection": map[string]any{"type": "integer", "description": "Existing numeric collection key"},
		"filter":     filterSchema,
		"blocks":     map[string]any{"type": "array", "maxItems": 48, "items": blockSchema},
	}}, "style": map[string]any{"type": "object", "additionalProperties": true}, "commercialLinks": map[string]any{"type": "array", "maxItems": 30, "items": pString("YouTube or Vimeo video URL", 2048)}}, "channel"), Execute: func(ctx context.Context, _ tools.Principal, in map[string]any) (tools.Result, error) {
		w, ok := d.LiveTV.(channelLookWriter)
		if !ok {
			return tools.Result{}, tools.Userf("Live TV is unavailable")
		}
		b, e := json.Marshal(in)
		if e != nil || len(b) > 256<<10 {
			return tools.Result{}, tools.Userf("channel proposal too large")
		}
		var input struct {
			Channel  livetv.Channel  `json:"channel"`
			RawStyle json.RawMessage `json:"style"`
			Links    []string        `json:"commercialLinks"`
		}
		if e = json.Unmarshal(b, &input); e != nil {
			return tools.Result{}, tools.Userf("invalid channel proposal: %v", e)
		}
		var stylePtr *onair.Look
		if rawStyle := bytes.TrimSpace(input.RawStyle); len(rawStyle) > 0 && string(rawStyle) != "null" {
			parsed, err := onair.ParseLookDraft(rawStyle)
			if err != nil {
				return tools.Result{}, tools.Userf("invalid style: %v", err)
			}
			stylePtr = &parsed
		}
		c := input.Channel
		var editor *livetv.Channel
		if raw, ok := in["editorChannel"]; ok {
			b, err := json.Marshal(raw)
			var draft livetv.Channel
			if err != nil || json.Unmarshal(b, &draft) != nil || draft.Kind != "virtual" {
				return tools.Result{}, tools.Userf("invalid editor draft")
			}
			editor = &draft
		}
		var before *livetv.Channel
		var original []byte
		if editor != nil {
			before = editor
		} else if c.ID != "" {
			v, err := w.Channel(ctx, c.ID)
			if err != nil {
				return tools.Result{}, err
			}
			if v.Kind != "virtual" {
				return tools.Result{}, tools.Userf("only virtual channels can be programmed")
			}
			before = &v
			original, _ = json.Marshal(v)
			fingerprint := fmt.Sprintf("%x", sha256.Sum256(original))
			if expected, ok := in["expectedRevision"].(string); ok && expected != fingerprint {
				return tools.Result{}, tools.Userf("channel changed; review a fresh proposal")
			}
			in["expectedRevision"] = fingerprint
		}
		// Overlay only programming/branding fields; access, stream and owner
		// settings always come from the saved channel, never model output.
		base := livetv.Channel{Kind: "virtual", Enabled: true}
		if before != nil {
			base = *before
		}
		rawBase, _ := json.Marshal(base)
		merged := map[string]json.RawMessage{}
		_ = json.Unmarshal(rawBase, &merged)
		patchBytes, _ := json.Marshal(in["channel"])
		patch := map[string]json.RawMessage{}
		_ = json.Unmarshal(patchBytes, &patch)
		for _, key := range []string{"name", "number", "enabled", "items", "collection", "filter", "sources", "blocks", "mode", "marathonKey", "align", "fit", "timezone", "shuffle", "look", "fallback", "offAir", "pins", "filler", "repeatDays", "watched", "seed", "epoch"} {
			if v, ok := patch[key]; ok {
				merged[key] = v
			}
		}
		mergedBytes, _ := json.Marshal(merged)
		c = livetv.Channel{}
		if e = json.Unmarshal(mergedBytes, &c); e != nil {
			return tools.Result{}, tools.Userf("invalid channel proposal: %v", e)
		}
		normalizeChannelSelection(&c, base, input.Channel, patch)
		if _, explicit := patch["items"]; explicit && len(c.Items) > 0 {
			items, issue, err := resolveChannelItems(ctx, d.Catalog, c.Items, "channel")
			if err != nil {
				return tools.Result{}, err
			}
			if issue != "" {
				return tools.Result{Data: map[string]any{"status": "not_proposed", "message": issue}}, nil
			}
			c.Items = items
		}

		resolve := func(items *[]livetv.Item, sources []livetv.ProgramSource, scope string) (tools.Result, error) {
			var issue string
			var err error
			if len(*items) > 0 {
				*items, issue, err = resolveChannelItems(ctx, d.Catalog, *items, scope)
			} else {
				issue, err = resolveChannelSources(ctx, d.Catalog, sources, scope, 0)
			}
			if issue != "" {
				return tools.Result{Data: map[string]any{"status": "not_proposed", "message": issue}}, nil
			}
			return tools.Result{}, err
		}
		if len(input.Sources) > 0 && len(c.Sources) > 0 {
			if rejected, err := resolve(&c.Items, c.Sources, "channel"); rejected.Data != nil || err != nil {
				return rejected, err
			}
		}
		if _, explicit := patch["blocks"]; explicit {
			for i := range c.Blocks {
				b := &c.Blocks[i]
				if len(b.Items) > 0 {
					b.Collection, b.Filter, b.Sources = 0, nil, nil
				} else if len(b.Sources) > 0 {
					b.Collection, b.Filter = 0, nil
				} else if b.Collection != 0 {
					b.Filter = nil
				}
				if rejected, err := resolve(&b.Items, b.Sources, fmt.Sprintf("block %q", b.Name)); rejected.Data != nil || err != nil {
					return rejected, err
				}
			}
		}
		if _, explicit := patch["pins"]; explicit {
			for i := range c.Pins {
				pin := &c.Pins[i]
				scope := fmt.Sprintf("pinned slot %q", pin.Name)
				if len(pin.Sources) > 0 {
					if issue, err := resolveChannelSources(ctx, d.Catalog, pin.Sources, scope, 0); err != nil {
						return tools.Result{}, err
					} else if issue != "" {
						return tools.Result{Data: map[string]any{"status": "not_proposed", "message": issue}}, nil
					}
				} else if rejected, err := resolve(&pin.Items, nil, scope); rejected.Data != nil || err != nil {
					return rejected, err
				}
			}
		}
		if e = validateChannelDraft(c, input.Links); e != nil {
			return tools.Result{}, e
		}
		if checker, ok := d.LiveTV.(interface {
			DraftChannel(context.Context, livetv.Channel) (livetv.Channel, error)
		}); ok {
			if _, err := checker.DraftChannel(ctx, c); err != nil {
				return tools.Result{}, err
			}
		}
		if stylePtr != nil {
			if d.OnAir == nil {
				return tools.Result{}, tools.Userf("On Air is unavailable")
			}
			l, err := d.OnAir.Draft(ctx, *stylePtr)
			if err != nil {
				return tools.Result{}, err
			}
			if missing := onair.MissingRoles(l); len(missing) > 0 {
				return tools.Result{}, tools.Userf("style is missing required roles (%s); complete all 9 roles with look_draft before calling livetv_channel_apply", strings.Join(missing, ", "))
			}
			stylePtr = &l
			in["style"] = l
		}
		commercials, ok := d.OnAir.(channelCommercials)
		if len(input.Links) > 0 && !ok {
			return tools.Result{}, tools.Userf("commercial imports unavailable")
		}
		programming := func(items []livetv.Item, sources []livetv.ProgramSource, collection core.RatingKey, filter *core.Filter) string {
			names := []string{}
			for _, it := range items[:min(12, len(items))] {
				names = append(names, it.Title)
			}
			for _, src := range sources {
				names = append(names, src.Name)
			}
			if collection != 0 {
				names = append(names, fmt.Sprintf("Collection %d", collection))
			}
			if filter != nil {
				names = append(names, fmt.Sprintf("%s %s · %d–%d · rating %.1f+", filter.Type, strings.Join(filter.Genres, ", "), filter.YearFrom, filter.YearTo, filter.MinRating))
			}
			return fmt.Sprintf("%d titles; %s", len(items), strings.Join(names, ", "))
		}
		describe := func(v livetv.Channel) string {
			blocks := []string{}
			for _, b := range v.Blocks {
				blocks = append(blocks, fmt.Sprintf("%s %02d:%02d–%02d:%02d (%s)", b.Name, b.Start/60, b.Start%60, b.End/60, b.End%60, b.Mode)+" "+programming(b.Items, b.Sources, b.Collection, b.Filter))
			}
			return fmt.Sprintf("%s · %s · %s\n%s", v.Number, v.Name, v.Mode, programming(v.Items, v.Sources, v.Collection, v.Filter)+"\n"+strings.Join(blocks, "\n"))
		}
		old := "New channel"
		if before != nil {
			old = describe(*before)
		}
		details := []tools.ProposalDetail{{Label: "Before", Value: old}, {Label: "After", Value: describe(c)}, {Label: "Commercial clips", Value: fmt.Sprint(len(input.Links))}}
		breaks := "Off"
		if c.Look != nil && c.Look.Breaks != "" {
			breaks = c.Look.Breaks
		}
		if len(input.Links) > 0 {
			breaks = "Between programmes"
		}
		details = append(details, tools.ProposalDetail{Label: "Commercials", Value: breaks})
		if stylePtr != nil {
			details = append(details, tools.ProposalDetail{Label: "Branding", Value: stylePtr.Name})
		}
		for _, link := range input.Links {
			details = append(details, tools.ProposalDetail{Label: "Commercial", Value: link})
		}

		result := propose("Apply channel", fmt.Sprintf("Apply programming and branding for %q", c.Name), details, in, func(ctx context.Context) (tools.Result, error) {
			if before != nil && editor == nil {
				current, err := w.Channel(ctx, c.ID)
				if err != nil {
					return tools.Result{}, err
				}
				now, _ := json.Marshal(current)
				if string(now) != string(original) {
					return tools.Result{}, tools.Userf("channel changed; review a fresh proposal")
				}
			}
			if stylePtr != nil {
				style := *stylePtr
				style.ID = ""
				style.ChannelIDs = nil
				l, err := d.OnAir.SaveLook(ctx, style)
				if err != nil {
					return tools.Result{}, err
				}
				if c.Look == nil {
					c.Look = &livetv.ChannelLook{Ident: true, UpNext: true, OffAir: true}
				}
				c.Look.LookID = l.ID
			}
			if len(input.Links) > 0 {
				reel, err := commercials.ImportChannelCommercials(ctx, c.Name, input.Links)
				if err != nil {
					return tools.Result{}, err
				}
				if c.Look == nil {
					c.Look = &livetv.ChannelLook{}
				}
				c.Look.ReelID = reel.ID
				c.Look.BreakContent = "reel"
				c.Look.Breaks = "between"
				c.Look.BreakSeconds = 120
				c.Look.Placement = "insert"
			}
			if editor != nil {
				return tools.Result{Data: map[string]any{"channel": c}}, nil
			}
			saved, err := w.SaveChannel(ctx, c)
			return tools.Result{Data: map[string]any{"channel": saved}}, err
		})
		result.Data = map[string]any{"channel": c, "style": stylePtr, "before": before, "status": "proposed"}
		return result, nil
	}})}
}
