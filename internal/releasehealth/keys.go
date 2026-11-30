package releasehealth

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func shortKey(prefix, value string) string {
	sum := sha256.Sum256([]byte(value))
	return prefix + ":" + hex.EncodeToString(sum[:16])
}

func postDate(r core.Release) time.Time {
	if !r.UsenetDate.IsZero() {
		return r.UsenetDate
	}
	return r.PubDate
}

func searchKeys(r core.Release, adjacent bool) []string {
	var keys []string
	date := postDate(r)
	poster := strings.ToLower(strings.TrimSpace(r.Poster))
	if r.Size > 0 && r.Size <= (1<<53)-1 && (poster != "" || !date.IsZero()) {
		var day int64
		if !date.IsZero() {
			seconds := date.Unix()
			day = seconds / 86400
			if seconds%86400 < 0 {
				day--
			}
		}
		keys = append(keys, shortKey("wd1", strconv.FormatInt(r.Size, 10)+"|"+poster+"|"+strconv.FormatInt(day, 10)))
	}
	// The hub's name canonicalization has not been published. Preserve case
	// and punctuation until interoperability vectors are available.
	if name := strings.TrimSpace(r.Name); name != "" && !date.IsZero() {
		day := date.UTC()
		keys = append(keys, shortKey("nd1", name+"|"+day.Format(time.DateOnly)))
		if adjacent {
			for _, offset := range []int{-1, 1} {
				keys = append(keys, shortKey("nd1", name+"|"+day.AddDate(0, 0, offset).Format(time.DateOnly)))
			}
		}
	}
	return keys
}

// contentKey hashes the sorted, unique, decoded IDs in the event payload.
func contentKey(ids []string) string {
	h := sha1.New() // Wire protocol identity, not a security primitive.
	for _, id := range ids {
		_, _ = h.Write([]byte(id))
		_, _ = h.Write([]byte{'\n'})
	}
	return "nh1:" + hex.EncodeToString(h.Sum(nil))
}
