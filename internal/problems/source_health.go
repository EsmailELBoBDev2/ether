package problems

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/logredact"
)

const sourceHealthTTL = 15 * time.Minute
const sourceHealthLimit = 256

// ObservePluginSource keeps the latest failure for each plugin in memory.
// A successful publication clears the observation. Requests never persist it.
func (s *Service) ObservePluginSource(id, name string, err error) {
	if s == nil || id == "" {
		return
	}
	recordID := "home-source:" + id
	var message string
	if err != nil {
		message = logredact.String(err.Error())
		if s.opts.Redactor != nil {
			if redact := s.opts.Redactor(); redact != nil {
				message = redact(message)
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		delete(s.sourceHealth, recordID)
		return
	}
	if s.mutes[key(TypePluginHealth, id)] {
		return
	}
	if s.sourceHealth == nil {
		s.sourceHealth = make(map[string]record)
	}
	now := s.now().Truncate(time.Millisecond)
	r, exists := s.sourceHealth[recordID]
	if !exists || now.Sub(r.LastSeen) >= sourceHealthTTL {
		if !exists && len(s.sourceHealth) >= sourceHealthLimit {
			var oldest string
			var at time.Time
			for key, observed := range s.sourceHealth {
				if oldest == "" || observed.LastSeen.Before(at) {
					oldest, at = key, observed.LastSeen
				}
			}
			delete(s.sourceHealth, oldest)
		}
		r = record{ID: recordID, Type: TypePluginHealth, Severity: Warning, Status: StatusOpen, FirstSeen: now}
	}
	r.Subject = Subject{Kind: "plugin", ID: id, Name: cmp.Or(name, id)}
	r.LastSeen = now
	r.Occurrences++
	r.Facts = map[string]string{factRawError: clip(message, 1000)}
	s.sourceHealth[recordID] = r
}

func (s *Service) sourceProblems() []*record {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*record
	for id, r := range s.sourceHealth {
		if now.Sub(r.LastSeen) >= sourceHealthTTL {
			delete(s.sourceHealth, id)
		} else if !s.mutes[key(r.Type, r.Subject.ID)] {
			out = append(out, &r)
		}
	}
	return out
}

func filterSourceProblems(records []*record, q Query, facets bool) []*record {
	typ, area, severity := strings.TrimSpace(q.Type), strings.TrimSpace(q.Area), strings.TrimSpace(q.Severity)
	if q.Status != "" && q.Status != StatusOpen || typ != "" && typ != TypePluginHealth {
		return nil
	}
	if !facets && (area != "" && area != "plugins" || severity != "" && severity != Warning) {
		return nil
	}
	if _, ok := ParseRef(q.Q); ok {
		return nil
	}
	query := strings.ToLower(strings.TrimSpace(q.Q))
	return slices.DeleteFunc(slices.Clone(records), func(r *record) bool {
		return query != "" && !strings.Contains(strings.ToLower(problemHeadline(r).english), query) &&
			!strings.Contains(strings.ToLower(r.Subject.Name), query) && !strings.Contains(r.Type, query)
	})
}
