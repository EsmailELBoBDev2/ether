package plex

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontends/plex/model"
	"github.com/go-chi/chi/v5"
)

const (
	dvrSeries = 2
	dvrOnce   = 4
	dvrIDBase = 1 << 51 // Distinct from rolling tune IDs and exact in JavaScript.
)

type dvrSubscriptionFields struct {
	Parameters  string          `plex:"parameters,omitempty"`
	SectionID   int             `plex:"targetLibrarySectionID,omitempty"`
	Selected    *bool           `plex:"selected,omitempty"`
	AiringsType string          `plex:"airingsType,omitempty"`
	Video       *model.Metadata `plex:"Video,object"`
	Setting     []model.Setting `plex:"Setting,omitempty"`
}

type dvrSubscription struct {
	Key   string `plex:"key,omitempty"`
	Type  int    `plex:"type"`
	Title string `plex:"title"`
	dvrSubscriptionFields
}

type dvrTemplate struct {
	Subscriptions []dvrSubscription `plex:"MediaSubscription"`
}

type dvrGrab struct {
	Key            string         `plex:"key"`
	ID             string         `plex:"id"`
	SubscriptionID int64          `plex:"mediaSubscriptionID"`
	Status         string         `plex:"status"`
	Metadata       model.Metadata `plex:"Metadata,object"`
}

type dvrResponse struct {
	Size          int               `plex:"size"`
	Templates     []dvrTemplate     `plex:"SubscriptionTemplate,omitempty"`
	Subscriptions []dvrSubscription `plex:"MediaSubscription,omitempty"`
	Grabs         []dvrGrab         `plex:"MediaGrabOperation,omitempty"`
	Setting       []model.Setting   `plex:"Setting,omitempty"`
}

func (s *Server) requireDVR(w http.ResponseWriter, r *http.Request) (frontend.LiveDVR, *frontend.Viewer, bool) {
	rec, enabled := s.svc().liveTV.(frontend.LiveDVR)
	u := FromContext(r.Context()).User
	w.Header().Set("Cache-Control", "private, no-store")
	if !enabled {
		writeHTTPError(w, http.StatusForbidden)
		return nil, nil, false
	}
	if err := rec.LiveRecordAccess(r.Context(), u); err != nil {
		s.writeDVRError(w, r, err)
		return nil, nil, false
	}
	return rec, u, true
}

func (s *Server) writeDVRError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, frontend.ErrLiveRecordingOff), errors.Is(err, frontend.ErrLiveRecordingNotAllowed), errors.Is(err, frontend.ErrForbidden):
		writeHTTPError(w, http.StatusForbidden)
	case errors.Is(err, frontend.ErrLiveRecordingElsewhere), errors.Is(err, frontend.ErrLiveRecordingBusy):
		writeHTTPError(w, http.StatusConflict)
	case errors.Is(err, errLiveBadRequest):
		writeHTTPError(w, http.StatusBadRequest)
	default:
		s.writeErr(w, r, err)
	}
}

func dvrSubscriptionKey(id string) string {
	sum := sha256.Sum256([]byte(id))
	return strconv.FormatInt(dvrIDBase|int64(binary.BigEndian.Uint64(sum[:8])&(dvrIDBase-1)), 10)
}

func isDVRSubscriptionKey(key string) bool {
	n, err := strconv.ParseInt(key, 10, 64)
	return err == nil && n >= dvrIDBase && n < dvrIDBase*2
}

// Resolve the exact local airing when the client submits the template hints.
// For direct Plex GUID lookups, find the next visible airing of that episode
// or show in the guide. All guide reads retain the signed-in viewer's policy.
func (s *Server) dvrAiring(r *http.Request, q url.Values) (frontend.LiveTVProgramme, error) {
	live := s.svc().liveTV
	ctx, u := r.Context(), FromContext(r.Context()).User
	guid := cmp.Or(q.Get("guid"), q.Get("hints[guid]"), q.Get("hints[grandparentGuid]"))
	id := strings.TrimPrefix(q.Get("hints[ratingKey]"), "ether://livetv/")
	if unescaped, err := url.PathUnescape(id); err == nil {
		id = unescaped
	}
	if id == "" && strings.HasPrefix(guid, "ether://livetv/") {
		id = strings.TrimPrefix(guid, "ether://livetv/")
	}
	now := s.now()
	horizon := now.Add(6 * 24 * time.Hour)
	match := func(p frontend.LiveTVProgramme) bool {
		return p.End.After(now) && p.Start.Before(horizon)
	}
	if cut := strings.LastIndexByte(id, '-'); cut > 0 {
		if ms, err := strconv.ParseInt(id[cut+1:], 10, 64); err == nil {
			start := time.UnixMilli(ms)
			if start.Before(now.Add(-12*time.Hour)) || !start.Before(horizon) {
				return frontend.LiveTVProgramme{}, frontend.ErrNotFound
			}
			rows, err := live.GuideForChannels(ctx, u, start, start.Add(time.Second), []string{id[:cut]})
			if err != nil {
				return frontend.LiveTVProgramme{}, err
			}
			for _, p := range rows {
				if p.ID == id && match(p) {
					return p, nil
				}
			}
			return frontend.LiveTVProgramme{}, frontend.ErrNotFound
		}
	}
	if !strings.HasPrefix(guid, "plex://") {
		return frontend.LiveTVProgramme{}, frontend.ErrNotFound
	}
	channel := cmp.Or(q.Get("channelIdentifier"), q.Get("prefs[lineupChannel]"))
	airingTime, _ := strconv.ParseInt(cmp.Or(q.Get("beginsAt"), q.Get("params[airingTimes]")), 10, 64)
	for from := now; from.Before(horizon); from = from.Add(24 * time.Hour) {
		until := from.Add(24 * time.Hour)
		var channels []string
		if channel != "" && channel != "-1" {
			channels = []string{channel}
		}
		rows, err := live.GuideForChannels(ctx, u, from, until, channels)
		if err != nil {
			return frontend.LiveTVProgramme{}, err
		}
		var found frontend.LiveTVProgramme
		for _, p := range rows {
			if match(p) && (p.Item.GUID == guid || p.Item.ShowGUID == guid) &&
				(airingTime == 0 || p.Start.Unix() == airingTime) && (found.ID == "" || p.Start.Before(found.Start)) {
				found = p
			}
		}
		if found.ID != "" {
			return found, nil
		}
	}
	return frontend.LiveTVProgramme{}, frontend.ErrNotFound
}

func dvrSetting(id, label, kind, value, def, values string, advanced, hidden bool) model.Setting {
	return model.Setting{ID: id, Label: label, Type: kind, Value: value, Default: def, EnumValues: values, Advanced: advanced, Hidden: hidden}
}

func dvrMinutes(d *time.Duration) string {
	if d == nil {
		return "0"
	}
	return strconv.Itoa(int(d.Minutes()))
}

func dvrPaddingSettings(labels dvrLabels, opts frontend.LiveRecordingOptions) []model.Setting {
	return []model.Setting{
		dvrSetting("startOffsetMinutes", labels.before, "int", dvrMinutes(opts.PrePad), "0", "", true, false),
		dvrSetting("endOffsetMinutes", labels.after, "int", dvrMinutes(opts.PostPad), "0", "", true, false),
	}
}

func dvrSettings(labels dvrLabels, opts frontend.LiveRecordingOptions, kind int, md *model.Metadata) []model.Setting {
	rows := dvrPaddingSettings(labels, opts)
	rows = append(rows, dvrSetting("oneShot", "", "bool", strconv.FormatBool(kind == dvrOnce), "false", "", false, true),
		dvrSetting("recordPartials", "", "bool", "true", "true", "", false, true),
		dvrSetting("minVideoQuality", "", "int", "0", "0", "", false, true),
		dvrSetting("replaceLowerQuality", "", "bool", "false", "false", "", false, true),
		dvrSetting("comskipEnabled", "", "int", "-1", "-1", "", false, true),
		dvrSetting("comskipMethod", "", "int", "0", "0", "", false, true),
		dvrSetting("autoDeletionItemPolicyWatchedLibrary", "", "int", "0", "0", "", false, true))
	if kind == dvrOnce {
		return rows
	}
	newOnly, keep, channel, slot := "false", "0", "-1", "-1"
	channels, times := "-1:"+labels.any, "-1:"+labels.any
	if opts.NewOnly != nil {
		newOnly = strconv.FormatBool(*opts.NewOnly)
	}
	if opts.KeepLatest != nil {
		keep = strconv.Itoa(*opts.KeepLatest)
	}
	if opts.ChannelID != nil && *opts.ChannelID != "" {
		channel = *opts.ChannelID
		channels += "|" + channel + ":" + channel
	}
	if opts.SlotMinute != nil && *opts.SlotMinute >= 0 {
		slot = strconv.Itoa(*opts.SlotMinute)
		times += "|" + slot + ":" + time.Date(2000, 1, 1, *opts.SlotMinute/60, *opts.SlotMinute%60, 0, 0, time.Local).Format("3%3A04 PM")
	}
	if md != nil && len(md.Media) > 0 {
		for _, attr := range md.Media[0].Extra {
			switch attr.Name {
			case "channelIdentifier":
				if id, ok := attr.Value.(string); ok && id != channel {
					channels += "|" + id + ":" + id
				}
			case "beginsAt":
				if at, ok := attr.Value.(int64); ok {
					times += "|" + strconv.FormatInt(at, 10) + ":" + time.Unix(at, 0).In(time.Local).Format("3%3A04 PM")
				}
			}
		}
	}
	keepChoices := fmt.Sprintf("0:%s|5:%s|3:%s|1:%s|-3:%s|-7:%s|-30:%s", labels.allEpisodes,
		fmt.Sprintf(labels.latest, 5), fmt.Sprintf(labels.latest, 3), labels.latestOne,
		fmt.Sprintf(labels.pastDays, 3), fmt.Sprintf(labels.pastDays, 7), fmt.Sprintf(labels.pastDays, 30))
	return append(rows,
		dvrSetting("onlyNewAirings", labels.newOnly, "bool", newOnly, "false", "", false, false),
		dvrSetting("lineupChannel", labels.channel, "text", channel, "-1", channels, true, false),
		dvrSetting("startTimeslot", labels.airingTime, "int", slot, "-1", times, true, false),
		dvrSetting("autoDeletionItemPolicyUnwatchedLibrary", labels.keep, "int", keep, "0", keepChoices, true, false),
	)
}

func parseDVRSettings(q url.Values) (frontend.LiveRecordingOptions, error) {
	var opts frontend.LiveRecordingOptions
	pref := func(id string) string { return cmp.Or(q.Get("prefs["+id+"]"), q.Get(id)) }
	for _, p := range []struct {
		id    string
		field **time.Duration
	}{{"startOffsetMinutes", &opts.PrePad}, {"endOffsetMinutes", &opts.PostPad}} {
		if raw := pref(p.id); raw != "" {
			minutes, err := strconv.Atoi(raw)
			if err != nil || minutes < 0 || minutes > 180 {
				return opts, errLiveBadRequest
			}
			d := time.Duration(minutes) * time.Minute
			*p.field = &d
		}
	}
	if raw := cmp.Or(pref("onlyNewAirings"), pref("newnessPolicy")); raw != "" {
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return opts, errLiveBadRequest
		}
		opts.NewOnly = &b
	}
	if raw := pref("autoDeletionItemPolicyUnwatchedLibrary"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < -1000 || n > 1000 {
			return opts, errLiveBadRequest
		}
		opts.KeepLatest = &n
	}
	if raw := pref("lineupChannel"); raw != "" {
		if raw == "-1" {
			raw = ""
		}
		opts.ChannelID = &raw
	}
	if raw := pref("startTimeslot"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < -1 {
			return opts, errLiveBadRequest
		}
		if n >= 24*60 {
			t := time.Unix(n, 0).In(time.Local)
			n = int64(t.Hour()*60 + t.Minute())
		}
		minute := int(n)
		opts.SlotMinute = &minute
	}
	return opts, nil
}

func (s *Server) handleDVRTemplate(w http.ResponseWriter, r *http.Request) {
	rec, u, ok := s.requireDVR(w, r)
	if !ok {
		return
	}
	p, err := s.dvrAiring(r, r.URL.Query())
	if err != nil {
		s.writeDVRError(w, r, err)
		return
	}
	opts, err := rec.LiveDVRDefaults(r.Context(), u, nil)
	if err != nil {
		s.writeDVRError(w, r, err)
		return
	}
	movie := p.Item.MediaType == "movie"
	section, err := rec.LiveDVRLibrary(r.Context(), u, movie, true)
	if err != nil {
		s.writeDVRError(w, r, err)
		return
	}
	c, err := s.svc().liveTV.ChannelForViewer(r.Context(), u, p.ChannelID)
	if err != nil {
		s.writeDVRError(w, r, err)
		return
	}
	md := s.liveProgrammeMetadata(c, p, !p.Start.After(s.now()), s.liveGuideLogo(r, c))
	labels := recordingLabels(r)
	makeTemplate := func(kind int, title string, selected bool) dvrSubscription {
		params := url.Values{
			"hints[guid]": {md.GUID}, "hints[ratingKey]": {p.ID}, "hints[title]": {md.Title},
			"hints[type]": {"4"}, "params[mediaProviderID]": {"1"},
			"params[airingTimes]": {strconv.FormatInt(p.Start.Unix(), 10)}, "params[airingChannels]": {p.ChannelID},
		}
		libraryType := "2"
		if movie {
			libraryType, params["hints[type]"] = "1", []string{"1"}
		} else if kind == dvrSeries && md.GrandparentGUID != "" {
			params.Set("hints[guid]", md.GrandparentGUID)
			params.Set("hints[type]", "2")
		}
		params.Set("params[libraryType]", libraryType)
		return dvrSubscription{Type: kind, Title: title, dvrSubscriptionFields: dvrSubscriptionFields{
			SectionID: int(section), Parameters: params.Encode(), Selected: &selected,
			AiringsType: labels.allAirings, Video: &md, Setting: dvrSettings(labels, opts, kind, &md),
		}}
	}
	title := labels.episode
	if movie {
		title = labels.movie
	}
	rows := []dvrSubscription{makeTemplate(dvrOnce, title, true)}
	if !movie {
		rows = append(rows, makeTemplate(dvrSeries, labels.allEpisodes, false))
	}
	s.write(w, r, &dvrResponse{Size: 1, Templates: []dvrTemplate{{Subscriptions: rows}}})
}

func (s *Server) requestDVRSettings(w http.ResponseWriter, r *http.Request) (frontend.LiveRecordingOptions, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		writeHTTPError(w, http.StatusBadRequest)
		return frontend.LiveRecordingOptions{}, false
	}
	opts, err := parseDVRSettings(r.Form)
	if err != nil {
		s.writeDVRError(w, r, err)
		return opts, false
	}
	return opts, true
}

func (s *Server) handleDVRCreate(w http.ResponseWriter, r *http.Request) {
	rec, u, ok := s.requireDVR(w, r)
	if !ok {
		return
	}
	opts, ok := s.requestDVRSettings(w, r)
	if !ok {
		return
	}
	kind, _ := strconv.Atoi(r.Form.Get("type"))
	if kind != dvrSeries && kind != dvrOnce {
		writeHTTPError(w, http.StatusBadRequest)
		return
	}
	p, err := s.dvrAiring(r, r.Form)
	if err != nil {
		s.writeDVRError(w, r, err)
		return
	}
	movie := p.Item.MediaType == "movie"
	if movie && kind == dvrSeries {
		writeHTTPError(w, http.StatusBadRequest)
		return
	}
	section, err := rec.LiveDVRLibrary(r.Context(), u, movie, true)
	if err != nil {
		s.writeDVRError(w, r, err)
		return
	}
	if id := r.Form.Get("targetLibrarySectionID"); id != "" && id != strconv.FormatInt(int64(section), 10) {
		writeHTTPError(w, http.StatusBadRequest)
		return
	}
	job, rule, created, err := rec.CreateLiveSubscription(r.Context(), u, p.ID, kind == dvrSeries, opts)
	if err != nil {
		s.writeDVRError(w, r, err)
		return
	}
	if !created {
		writeHTTPError(w, http.StatusConflict)
		return
	}
	sub := s.dvrSubscriptionFor(recordingLabels(r), job, rule, int(section))
	s.write(w, r, &dvrResponse{Size: 1, Subscriptions: []dvrSubscription{sub}})
}

func (s *Server) dvrSubscriptionFor(labels dvrLabels, job frontend.LiveRecording, rule frontend.LiveRecordingRule, section int) dvrSubscription {
	if rule.ID != "" {
		md := &model.Metadata{RatingKey: rule.ProgrammeID, Title: rule.Title, GUID: rule.ShowGUID, Type: "show"}
		if rule.ProgrammeID != "" {
			md.Key = liveProviderPath + "/metadata/" + url.PathEscape(rule.ProgrammeID)
		}
		return dvrSubscription{Key: dvrSubscriptionKey(rule.ID), Type: dvrSeries, Title: rule.Title, dvrSubscriptionFields: dvrSubscriptionFields{
			SectionID: section, Video: md, Setting: dvrSettings(labels, rule.Options, dvrSeries, md),
		}}
	}
	md := s.dvrJobMetadata(job)
	return dvrSubscription{Key: dvrSubscriptionKey(job.ID), Type: dvrOnce, Title: job.Title, dvrSubscriptionFields: dvrSubscriptionFields{
		SectionID: section, Video: &md, Setting: dvrSettings(labels, job.Options, dvrOnce, &md),
	}}
}

func (s *Server) dvrJobMetadata(job frontend.LiveRecording) model.Metadata {
	p := job.Programme
	p.ID, p.ChannelID, p.Start, p.End = job.ProgrammeID, job.ChannelID, job.Start, job.End
	p.Item.Title = cmp.Or(p.Item.Title, job.Title)
	return s.liveProgrammeMetadata(frontend.LiveTVChannel{ID: p.ChannelID}, p, false, "")
}

func (s *Server) dvrEntries(r *http.Request, rec frontend.LiveDVR, u *frontend.Viewer) ([]frontend.LiveRecording, []frontend.LiveRecordingRule, error) {
	now := s.now()
	return rec.LiveRecordings(r.Context(), u, now.Add(-24*time.Hour), now.Add(6*24*time.Hour))
}

func (s *Server) dvrLibraryID(r *http.Request, rec frontend.LiveDVR, u *frontend.Viewer, movie bool) int {
	// Vela and console rules can exist before the first recorded file. The
	// Record dialog and creation path obtain an actual section before use.
	id, _ := rec.LiveDVRLibrary(r.Context(), u, movie, false)
	return int(id)
}

func (s *Server) dvrList(w http.ResponseWriter, r *http.Request) []dvrSubscription {
	rec, ok := s.svc().liveTV.(frontend.LiveDVR)
	if !ok {
		return nil
	}
	u := FromContext(r.Context()).User
	if err := rec.LiveRecordAccess(r.Context(), u); err != nil {
		return nil
	}
	jobs, rules, err := s.dvrEntries(r, rec, u)
	if err != nil {
		return nil
	}
	w.Header().Set("Cache-Control", "private, no-store")
	tv := s.dvrLibraryID(r, rec, u, false)
	movie := s.dvrLibraryID(r, rec, u, true)
	labels := recordingLabels(r)
	rows := make([]dvrSubscription, 0, len(rules)+len(jobs))
	for _, rule := range rules {
		rows = append(rows, s.dvrSubscriptionFor(labels, frontend.LiveRecording{}, rule, tv))
	}
	for _, job := range jobs {
		if job.RuleID == "" {
			section := tv
			if job.Programme.Item.MediaType == "movie" {
				section = movie
			}
			rows = append(rows, s.dvrSubscriptionFor(labels, job, frontend.LiveRecordingRule{}, section))
		}
	}
	return rows
}

func (s *Server) handleDVRSubscription(w http.ResponseWriter, r *http.Request) {
	rec, u, ok := s.requireDVR(w, r)
	if !ok {
		return
	}
	key := chi.URLParam(r, "subscription")
	jobs, rules, err := s.dvrEntries(r, rec, u)
	if err != nil {
		s.writeDVRError(w, r, err)
		return
	}
	var job frontend.LiveRecording
	var rule frontend.LiveRecordingRule
	for _, candidate := range rules {
		if dvrSubscriptionKey(candidate.ID) == key {
			rule = candidate
			break
		}
	}
	if rule.ID == "" {
		for _, candidate := range jobs {
			if candidate.RuleID == "" && dvrSubscriptionKey(candidate.ID) == key {
				job = candidate
				break
			}
		}
	}
	if job.ID == "" && rule.ID == "" {
		writeHTTPError(w, http.StatusNotFound)
		return
	}
	switch r.Method {
	case http.MethodDelete:
		if rule.ID != "" {
			err = rec.DeleteLiveRecordingRule(r.Context(), u, rule.ID)
		} else {
			err = rec.CancelLiveRecording(r.Context(), u, job.ID)
		}
	case http.MethodPut:
		opts, ok := s.requestDVRSettings(w, r)
		if !ok {
			return
		}
		err = rec.UpdateLiveSubscription(r.Context(), u, cmp.Or(rule.ID, job.ID), rule.ID != "", opts)
		if err == nil {
			// Read the persisted settings for the response.
			get := r.Clone(r.Context())
			get.Method = http.MethodGet
			s.handleDVRSubscription(w, get)
			return
		}
	default:
		section := s.dvrLibraryID(r, rec, u, job.Programme.Item.MediaType == "movie")
		sub := s.dvrSubscriptionFor(recordingLabels(r), job, rule, section)
		s.write(w, r, &dvrResponse{Size: 1, Subscriptions: []dvrSubscription{sub}})
		return
	}
	if err != nil {
		s.writeDVRError(w, r, err)
		return
	}
	s.writeEmpty(w, r)
}

func (s *Server) dvrGrabFor(job frontend.LiveRecording) dvrGrab {
	sub, _ := strconv.ParseInt(dvrSubscriptionKey(cmp.Or(job.RuleID, job.ID)), 10, 64)
	status := job.Status
	if status == "recording" {
		status = "inprogress"
	}
	id := "dvr-" + job.ID
	return dvrGrab{Key: "/media/grabbers/operations/" + id, ID: id, SubscriptionID: sub, Status: status, Metadata: s.dvrJobMetadata(job)}
}

func (s *Server) handleDVRScheduled(w http.ResponseWriter, r *http.Request) {
	rec, u, ok := s.requireDVR(w, r)
	if !ok {
		return
	}
	jobs, _, err := s.dvrEntries(r, rec, u)
	if err != nil {
		s.writeDVRError(w, r, err)
		return
	}
	grabs := make([]dvrGrab, 0, len(jobs))
	for _, job := range jobs {
		if job.Status == "scheduled" || job.Status == "conflict" || job.Status == "recording" {
			grabs = append(grabs, s.dvrGrabFor(job))
		}
	}
	s.write(w, r, &dvrResponse{Size: len(grabs), Grabs: grabs})
}

func (s *Server) handleDVROperation(w http.ResponseWriter, r *http.Request) {
	rec, u, ok := s.requireDVR(w, r)
	if !ok {
		return
	}
	id := strings.TrimPrefix(chi.URLParam(r, "operation"), "dvr-")
	if r.Method == http.MethodDelete {
		if err := rec.CancelLiveRecording(r.Context(), u, id); err != nil {
			s.writeDVRError(w, r, err)
			return
		}
		s.writeEmpty(w, r)
		return
	}
	jobs, _, err := s.dvrEntries(r, rec, u)
	if err != nil {
		s.writeDVRError(w, r, err)
		return
	}
	for _, job := range jobs {
		if job.ID == id {
			s.write(w, r, &dvrResponse{Size: 1, Grabs: []dvrGrab{s.dvrGrabFor(job)}})
			return
		}
	}
	writeHTTPError(w, http.StatusNotFound)
}

func (s *Server) handleDVRProcess(w http.ResponseWriter, r *http.Request) {
	rec, u, ok := s.requireDVR(w, r)
	if !ok {
		return
	}
	if err := rec.ReplanLiveSubscriptions(r.Context(), u); err != nil {
		s.writeDVRError(w, r, err)
		return
	}
	s.writeEmpty(w, r)
}

func (s *Server) handleDVRPrefs(w http.ResponseWriter, r *http.Request) {
	if chi.URLParam(r, "dvr") != "1" {
		writeHTTPError(w, http.StatusNotFound)
		return
	}
	rec, u, ok := s.requireDVR(w, r)
	if !ok {
		return
	}
	var change *frontend.LiveRecordingOptions
	if r.Method == http.MethodPut {
		opts, ok := s.requestDVRSettings(w, r)
		if !ok {
			return
		}
		change = &opts
	}
	opts, err := rec.LiveDVRDefaults(r.Context(), u, change)
	if err != nil {
		s.writeDVRError(w, r, err)
		return
	}
	if change != nil {
		// PMS returns the updated DVR resource after a preference write.
		s.handleLiveDVRs(w, r)
		return
	}
	settings := dvrPaddingSettings(recordingLabels(r), opts)
	s.write(w, r, &dvrResponse{Size: len(settings), Setting: settings})
}
