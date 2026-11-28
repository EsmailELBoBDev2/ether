package playback

import "github.com/braedonsaunders/ether/internal/core"

// sessionFitsSelection checks source identity, owner policy and offline limits.
func (m *Manager) sessionFitsSelection(s *session, caps core.ClientCaps, prefer string, exact bool) bool {
	if s == nil || s.closed || s.exact != exact {
		return false
	}
	g := s.current()
	if g == nil || m.releaseBlockedLocally(g.releaseID()) {
		return false
	}
	if caps.QualityRuleMaxHeight > 0 && g.res != nil {
		g.mu.Lock()
		exceeds := exceedsRuleHeight(caps.QualityRuleMaxHeight, g.res.Release, g.info)
		g.mu.Unlock()
		if exceeds {
			return false
		}
	}
	if m.sessionNeedsVideoTranscode(s, g, caps) {
		return false
	}
	if prefer != "" && g.releaseID() != prefer {
		// Reuse a session opened for the same configured slot, including a
		// lower tier when that slot's preferred height was unavailable.
		if exact || (!g.res.MatchesVersion(prefer) && !(core.IsExplicitVersionSlotSelector(prefer) && s.prefer == prefer)) {
			return false
		}
	}
	if caps.Download && g.res != nil {
		info := g.infoSnapshot()
		if exceedsRuleHeight(caps.MaxHeight, g.res.Release, info) || !rememberedInfoCodecCurrent(info, caps) {
			return false
		}
		dur := info.Duration
		if dur <= 0 && s.title != nil {
			dur = s.title.Runtime
		}
		if !sourceFitsBitrate(g.res.Release.Size, dur, info.BitrateKbps, caps.MaxBitrateKbps) {
			return false
		}
	}
	return true
}

// Use measured dimensions when available and the release tier otherwise.
func exceedsRuleHeight(limit int, release core.Release, info core.MediaInfo) bool {
	if limit <= 0 {
		return false
	}
	if video := info.Video(); !info.Estimated && video != nil && video.Height > 0 {
		return warmResolutionHeight(video.Width, video.Height) > limit
	}
	return release.Info.Height > limit
}

// promotePreparedLocked moves a deferred preparation onto id and returns any
// sessions it supersedes on this client surface. Caller holds m.mu.
func (m *Manager) promotePreparedLocked(id, variantID identity, prep *session, replaceOtherTitles bool) []string {
	if prep == nil || prep.closed || m.sessions[prep.id] != prep {
		return nil
	}
	if variantID != id && m.byIdent[variantID] == prep {
		delete(m.byIdent, variantID)
	}
	var replaced []string
	if old := m.byIdent[id]; old != nil && old != prep {
		replaced = append(replaced, old.id)
	}
	// A session's ident never changes once created: it is read without
	// locks across playback. The promoted session answers for id through
	// byIdent, and detach removes that alias with it.
	m.byIdent[id] = prep
	prep.alias, prep.hasAlias = id, true
	prep.mu.Lock()
	prep.preparedOnly = false
	prep.mu.Unlock()
	if !replaceOtherTitles {
		return replaced
	}
	for _, o := range m.sessions {
		if o != prep && o.ident.userID == id.userID && o.ident.clientID == id.clientID && o.ident.surface == id.surface && o.ident.key != id.key {
			replaced = append(replaced, o.id)
		}
	}
	return replaced
}

func (m *Manager) stopReplaced(replaced []string) {
	seen := make(map[string]struct{}, len(replaced))
	for _, old := range replaced {
		if old == "" {
			continue
		}
		if _, dup := seen[old]; dup {
			continue
		}
		seen[old] = struct{}{}
		m.Stop(old)
	}
}
