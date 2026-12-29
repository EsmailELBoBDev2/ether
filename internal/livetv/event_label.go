// SPDX-License-Identifier: GPL-3.0-only
// Portions copyright (C) 2026 Kakasanti (drondeseries) and Sports & Live Events contributors
// v0.11.0 src/plugin.ts at 151d3b8.
// Modified by Ether on 2026-12-28 for native Go placeholder detection.
// See LICENSE and THIRD_PARTY_NOTICES.md.

package livetv

import (
	"regexp"
	"strings"
)

var (
	eventSlotPrefix = regexp.MustCompile(`^(?:([A-Z]{2,3})\s+)??(?i:(ppv(?:\s+event)?|event|evento|sports?|nfl|مباشر)\s*#?\p{Nd}{1,5})(?:\s*[:|│•–—-]\s*|$)`)
	eventNumber     = regexp.MustCompile(`^\p{Nd}{1,5}$`)
	eventBlank      = regexp.MustCompile(`(?i)^(?:no (?:event|game|match|live event|events? scheduled)|(?:currently )?offline|standby|coming soon|to be announced|tba|tbd|blank(?: channel)?|off air|open|empty|kein spiel|pause|nicht belegt|demnächst|à venir|aucun match|hors antenne|libre|sin evento|próximamente|en pausa|nessun evento|a breve|pausa|vuoto|inget evenemang|paus|ledig|kommer snart|لا يوجد حدث|قريباً|متوقف|فارغ)!*$`)
	eventVersus     = regexp.MustCompile(`(?i)\s+(?:@|at|v|vs\.?|×|ضد|[-–—])\s+`)
	eventRepeat     = regexp.MustCompile(`(?i)(?:^|[ |•(])(?:replay|repeat|rebroadcast|wiederholung)(?:$|[ )|•])`)
	eventAway       = regexp.MustCompile(`\s+@\s+`)
	eventDateHint   = regexp.MustCompile(`(?i)(?:^|[ ,|•])(?:\d{4}-\d{1,2}-\d{1,2}|\d{1,2}/\d{1,2}|\d{1,2} (?:jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)|tomorrow|mañana)(?:$|[ ,|•])`)
	eventIncomplete = regexp.MustCompile(`(?i)(?:^|\s)(?:@|v|vs\.?|×|ضد)$`)
)

func emptyEventText(s string) bool {
	return s == "" || eventNumber.MatchString(s) || eventBlank.MatchString(strings.Join(strings.Fields(s), " "))
}

// Recognising a slot is separate from applying a selected group's policy.
// A regular numbered sports station can have a quality marker too.
func readEventSlot(l *channelLabel, name, body string) bool {
	if emptyEventText(name) || emptyEventText(body) {
		l.Empty = true
		return true
	}
	m := eventSlotPrefix.FindStringSubmatch(body)
	if m != nil && m[1] != "" {
		if !isDuplicateRegionCode(strings.ToLower(m[1])) {
			return false
		}
		l.Region = m[1]
	}
	if m != nil {
		body = body[len(m[0]):]
		if emptyEventText(body) {
			l.Empty = body != "" || strings.HasPrefix(strings.ToLower(m[2]), "ppv") || strings.HasPrefix(strings.ToLower(m[2]), "event") || strings.ContainsAny(m[0], ":|│•–—-")
			return true
		}
	}
	if eventRepeat.MatchString(body) {
		return true
	}
	title, date, clock := splitEventTime(body)
	if m == nil && clock == "" {
		return false
	}
	sides := eventVersus.Split(title, 2)
	match := len(sides) == 2 && sides[0] != "" && sides[1] != ""
	if !match && (m == nil || !strings.HasPrefix(strings.ToLower(m[2]), "ppv") && !strings.HasPrefix(strings.ToLower(m[2]), "event")) {
		return m != nil
	}
	if emptyEventText(title) || eventIncomplete.MatchString(title) || eventDateHint.MatchString(title) || eventClockHint.MatchString(title) {
		return true
	}
	l.EventTitle = eventAway.ReplaceAllString(title, " at ")
	if clock != "" {
		l.TimeOnly = date == ""
	}
	return true
}
