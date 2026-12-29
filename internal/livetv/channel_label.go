package livetv

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// channelLabel is read from the provider's original text, never from an
// automatically shortened name. Zero times mean that the timing is unknown.
type channelLabel struct {
	Clean, Region, Quality                      string
	EventTitle                                  string
	Start, End                                  time.Time
	Empty, Radio, Continuous, TimeOnly, Heading bool
}

const maxChannelLabelBytes = 2048

var (
	labelRegion  = regexp.MustCompile(`^(?:\[([A-Z]{2,3})\]|【([A-Z]{2,3})】|\(([A-Z]{2,3})\)|\|([A-Z]{2,3})\||([A-Z]{2,3})\s*(?:[|│•◉●★✪⚽]|::?|\s[-–—]\s|-VIP:))\s*`)
	labelRadio   = regexp.MustCompile(`(?i)(?:^|[\s|•])(?:radio|إذاعة)(?:\s|$)|\d\s*(?:fm|إف إم)(?:\s|$)`)
	labelLoop    = regexp.MustCompile(`(?:^|\D)24\s*[hH]?\s*/\s*(?:7|24)(?:\D|$)`)
	labelTag     = regexp.MustCompile(`(?i)^(?:4K|8K|FHD|UHD|HD|VIP|24\s*h?\s*/\s*(?:7|24))\s*[|│•:–—-]\s*`)
	labelTail    = regexp.MustCompile(`(?:\s+[|│•]?\s*|[|│•])(?:\[([\pL\pN-]+)\]|\(([\pL\pN-]+)\)|([\pL\pN]+))$`)
	labelHeading = regexp.MustCompile(`^(?:#{3,}|[-–—]{3,}|[=*]{3,})\s*[^#*=]+?\s*(?:#{3,}|[-–—]{3,}|[=*]{3,})$`)
)

const labelMarks = " \t◉●★✪⚽☆♦◆➤✦✴️"

func labelBody(raw string) (name, region string) {
	name = strings.Trim(raw, labelMarks)
	for i := 0; i < 8; i++ {
		if m := labelRegion.FindStringSubmatch(name); m != nil {
			code := strings.Join(m[1:], "")
			if isDuplicateRegionCode(strings.ToLower(code)) {
				region = code
				name = strings.Trim(name[len(m[0]):], labelMarks)
				continue
			}
		}
		if m := labelTag.FindString(name); m != "" {
			name = strings.Trim(name[len(m):], labelMarks)
			continue
		}
		break
	}
	return name, region
}

func readChannelLabel(raw string, now time.Time, zone *time.Location) channelLabel {
	return readGroupLabel(raw, now, zone, nil)
}

func readGroupLabel(raw string, now time.Time, zone *time.Location, group *labelGroup) channelLabel {
	l := channelLabel{Clean: raw}
	if len(raw) > maxChannelLabelBytes || !utf8.ValidString(raw) {
		return l
	}
	if isHeadingLabel(raw) {
		if group != nil {
			group.total++
		}
		l.Heading = true
		return l
	}
	name, region := labelBody(raw)
	if group != nil {
		group.observeBody(name)
	}
	l.Region = region
	l.Radio = labelRadio.MatchString(name)
	l.Continuous = labelLoop.MatchString(raw)
	body := name
	for i := 0; ; i++ {
		m := labelTail.FindStringSubmatch(body)
		if m == nil {
			break
		}
		token := strings.ToLower(norm.NFKC.String(m[1] + m[2] + m[3]))
		_, marker, bare := classifyQualityToken(token)
		marker = marker || token == "dvb-t2" || token == "dvb-s2"
		if bare || (!marker && token != "vip") {
			break
		}
		if i == 8 {
			return l
		}
		if marker {
			l.Quality = strings.ToUpper(token)
		}
		body = strings.Trim(body[:len(body)-len(m[0])], labelMarks)
	}
	if l.Quality == "" {
		body = name
	}
	if !l.Radio && !l.Continuous && readEventSlot(&l, name, body) && (l.Empty || l.EventTitle != "" || eventRepeat.MatchString(body) || eventClockHint.MatchString(body)) {
		return l
	}
	if body != "" {
		l.Clean = body
	}
	return l
}

// Only count known tag shapes. A common first word can be a station brand.
type labelGroup struct {
	total, leadingHD, trailingVIP, markedVIP, lines1080 int
	names                                               map[string]int
}

func (g *labelGroup) observe(raw string) {
	if len(raw) > maxChannelLabelBytes {
		return
	}
	body, _ := labelBody(raw)
	g.observeBody(body)
}
func (g *labelGroup) observeBody(body string) {
	g.total++
	if strings.HasPrefix(body, "HD ") {
		g.leadingHD++
	}
	if strings.HasSuffix(body, " VIP") {
		g.trailingVIP++
		if strings.HasSuffix(body, " HD VIP") || strings.HasSuffix(body, " FHD VIP") || strings.HasSuffix(body, " UHD VIP") {
			g.markedVIP++
		}
	}
	if strings.HasSuffix(body, " 1080") || strings.HasSuffix(body, " 1080p") {
		g.lines1080++
	}
}
func (g *labelGroup) proposed(l channelLabel) string {
	name := l.Clean
	if g == nil || g.total < 2 || l.Heading || l.Empty || l.EventTitle != "" {
		return name
	}
	if g.leadingHD*2 > g.total {
		name = strings.TrimPrefix(name, "HD ")
	}
	// A repeated quality + VIP stack independently confirms the tag.
	if g.trailingVIP*2 > g.total || (g.markedVIP >= 3 && g.trailingVIP*10 >= g.total) {
		name = strings.TrimSuffix(name, " VIP")
	}
	if g.lines1080 >= 2 {
		name = strings.TrimSuffix(name, " 1080")
	}
	if strings.TrimSpace(name) == "" {
		return l.Clean
	}
	return name
}
func (g *labelGroup) count(name string) {
	if g.names == nil {
		g.names = map[string]int{}
	}
	g.names[strings.ToLower(name)]++
}
func (g *labelGroup) clean(l channelLabel, raw string) string {
	candidate := g.proposed(l)
	if g != nil && g.names[strings.ToLower(candidate)] > 1 {
		return raw
	}
	return candidate
}

func isHeadingLabel(raw string) bool {
	return len(raw) <= maxChannelLabelBytes && labelHeading.MatchString(strings.TrimSpace(raw))
}

// A frozen group needs the ambiguous spellings only. Keeping its complete
// frequency table would retain every original playlist string after edits.
func (g *labelGroup) freeze() {
	var collisions map[string]int
	for name, count := range g.names {
		if count > 1 {
			if collisions == nil {
				collisions = map[string]int{}
			}
			collisions[name] = count
		}
	}
	g.names = collisions
}
