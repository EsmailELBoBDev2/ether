package nzb

import (
	"bufio"
	"compress/gzip"
	"encoding/xml"
	"io"
	"strconv"
	"strings"
	"time"
)

// ObserveOpeningSegments consumes only a bounded prefix of a raw or gzipped
// NZB. The ordinary parser still validates the full descriptor and selects
// its files. In particular, XML order is only a hint about the playable file.
func ObserveOpeningSegments(input io.Reader, observe func(string, time.Time)) {
	r := bufio.NewReader(input)
	var body io.Reader = r
	if magic, _ := r.Peek(2); len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		z, err := gzip.NewReader(r)
		if err != nil {
			return
		}
		defer z.Close()
		body = z
	}
	dec := xml.NewDecoder(io.LimitReader(body, 256<<10))
	dec.Strict, dec.Entity, dec.CharsetReader = false, xml.HTMLEntity, charsetReader
	var path []string
	var posted time.Time
	var media bool
	for remaining := 2; remaining > 0; {
		token, err := dec.Token()
		if err != nil {
			return
		}
		switch t := token.(type) {
		case xml.StartElement:
			path = append(path, t.Name.Local)
			if len(path) == 1 && path[0] != "nzb" {
				return
			}
			if len(path) == 2 && path[1] == "file" {
				posted, media = time.Time{}, true
				for _, a := range t.Attr {
					switch a.Name.Local {
					case "date":
						if sec, err := strconv.ParseInt(a.Value, 10, 64); err == nil && sec > 0 {
							posted = time.Unix(sec, 0).UTC()
						}
					case "subject":
						info := Classify(NameFromSubject(a.Value))
						media = !info.Sample && !info.Extra &&
							(info.Kind == KindVideo || info.Kind == KindRAR || info.Kind == KindISO || info.Kind == KindUnknown)
					}
				}
			}
			if len(path) == 4 && path[1] == "file" && path[2] == "segments" && path[3] == "segment" && media {
				var id string
				if err := dec.DecodeElement(&id, &t); err != nil {
					return
				}
				path = path[:len(path)-1]
				id = strings.Trim(strings.TrimSpace(id), "<>")
				if id != "" {
					observe(id, posted)
					remaining--
				}
			}
		case xml.EndElement:
			path = path[:len(path)-1]
		}
	}
}
