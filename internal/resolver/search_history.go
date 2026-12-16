package resolver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/logredact"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/klauspost/compress/zstd"
)

// Every candidate of a recorded search is kept beside its history row, with
// what became of it. The history trace itself stays compact (at most
// maxTraceCandidates) for its existing readers.
func init() {
	store.Register("resolver", 26, `
ALTER TABLE resolver_history ADD COLUMN show_key INTEGER NOT NULL DEFAULT 0;
ALTER TABLE resolver_history ADD COLUMN background INTEGER NOT NULL DEFAULT 0;
CREATE INDEX resolver_history_show ON resolver_history(show_key, resolved_at);
CREATE INDEX resolver_history_kind ON resolver_history(background, id);
CREATE TABLE resolver_history_candidates (
  history_id INTEGER PRIMARY KEY REFERENCES resolver_history(id) ON DELETE CASCADE,
  stored INTEGER NOT NULL,
  dropped INTEGER NOT NULL DEFAULT 0,
  data BLOB NOT NULL
);`)
}

const (
	// historySearchLimit bounds the candidates stored for one search and
	// historySearchBytes their encoded size before compression. A larger
	// search keeps its first rows and records how many it holds.
	historySearchLimit = 20000
	historySearchBytes = 32 << 20
	// backgroundHistoryMax bounds background searches (one row per title).
	backgroundHistoryMax = 5000
	historyReasonLimit   = 240
	// historySearchUnit candidates weigh one unit in the bookkeeping queue.
	historySearchUnit = 256
	searchBlobVersion = 1
)

// What became of one candidate. Only observed decisions are named; a row
// whose fate was not recorded is "not_tried" or "not_picked".
const (
	DispositionPicked           = "picked"
	DispositionRejectedPolicy   = "rejected_policy"
	DispositionKnownBad         = "known_bad"
	DispositionFailedGrab       = "failed_grab"
	DispositionFailedHealth     = "failed_health"
	DispositionLowerRanked      = "lower_ranked"
	DispositionDuplicate        = "duplicate"
	DispositionSkippedBudget    = "skipped_budget"
	DispositionExcludedFailover = "excluded_failover"
	DispositionNotPicked        = "not_picked"
	DispositionNotTried         = "not_tried"
)

// SearchCandidate is one stored row of a search. Link is a Usenet NZB link
// with the indexer's credentials removed; other links are never stored.
type SearchCandidate struct {
	ReleaseID     string        `json:"releaseId"`
	Name          string        `json:"name"`
	Indexer       string        `json:"indexer,omitempty"`
	IndexerID     string        `json:"indexerId,omitempty"`
	PackID        string        `json:"packId,omitempty"`
	Protocol      string        `json:"protocol,omitempty"`
	InfoHash      string        `json:"infoHash,omitempty"`
	Link          string        `json:"link,omitempty"`
	Size          int64         `json:"size,omitempty"`
	Height        int           `json:"height,omitempty"`
	Score         float64       `json:"score,omitempty"`
	CustomFormats []FormatMatch `json:"customFormats,omitempty"`
	Rank          int           `json:"rank,omitempty"`
	Disposition   string        `json:"disposition"`
	Code          string        `json:"code,omitempty"`
	Reason        string        `json:"reason,omitempty"`
	// DuplicateOf is the 1-based row this source's copy was merged into.
	DuplicateOf   int   `json:"duplicateOf,omitempty"`
	Pinned        bool  `json:"pinned,omitempty"`
	Attempted     bool  `json:"attempted,omitempty"`
	HealthChecked bool  `json:"healthChecked,omitempty"`
	Healthy       bool  `json:"healthy,omitempty"`
	FetchMillis   int64 `json:"fetchMs,omitempty"`
	HealthMillis  int64 `json:"healthMs,omitempty"`
}

// candidateSource keeps the source facts a stored search needs. It copies
// headers only; the stored row is built later on the history worker.
type candidateSource struct {
	protocol, infoHash, link string
	fallbacks                []core.Release
}

func sourceOf(rel core.Release) candidateSource {
	return candidateSource{protocol: rel.Protocol, infoHash: rel.InfoHash, link: rel.NZBURL, fallbacks: rel.Fallbacks}
}

// noteTraceRanks records the order validation is offered candidates in.
func noteTraceRanks(tr *Trace, cands []candidate) {
	if tr == nil {
		return
	}
	for i, c := range cands {
		if c.trace >= 0 && c.trace < len(tr.Candidates) {
			tr.Candidates[c.trace].rank = i + 1
		}
	}
}

func knownBadReason(reason string) bool {
	return reason == "marked bad" || strings.HasPrefix(reason, "marked bad: ") ||
		reason == "Blocked for this title by the owner" ||
		reason == "source recently failed health check; retrying later" ||
		reason == "source cannot serve this title"
}

func disposition(tr Trace, c CandidateTrace, winnerRank int) string {
	failed := c.Rejected || c.HealthChecked && !c.Healthy || c.Outcome.State == core.AttemptFailed
	switch {
	case tr.Winner != "" && c.ReleaseID == tr.Winner:
		return DispositionPicked
	case c.Reason == "excluded (already tried)":
		return DispositionExcludedFailover
	case c.Outcome.Code == "more_candidates":
		return DispositionSkippedBudget
	case c.Attempted && failed && c.Outcome.Stage == "grab":
		return DispositionFailedGrab
	case c.Attempted && failed:
		return DispositionFailedHealth
	case c.Rejected && knownBadReason(c.Reason):
		return DispositionKnownBad
	case c.Rejected:
		return DispositionRejectedPolicy
	case tr.Winner != "" && winnerRank > 0 && c.rank > winnerRank:
		return DispositionLowerRanked
	case tr.Winner != "" || c.Attempted:
		return DispositionNotPicked
	case tr.Outcome.Code == "more_candidates" || tr.Outcome.Code == "timeout":
		return DispositionSkippedBudget
	}
	return DispositionNotTried
}

// historyReason keeps a short, redacted reason: no URLs or credentials and
// nothing from a response body.
func historyReason(s string) string {
	s = logredact.Source(s)
	if i := strings.IndexAny(s, "<{"); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if len(s) > historyReasonLimit {
		s = historyField(s[:historyReasonLimit])
		for len(s) > 0 && s[len(s)-1]&0xC0 == 0x80 {
			s = s[:len(s)-1]
		}
	}
	return s
}

// searchCandidates builds the stored rows on the history worker. Copies the
// fleet merge folded into a row follow it, marked as its duplicates.
func (s *Service) searchCandidates(tr Trace, all []CandidateTrace) []SearchCandidate {
	winnerRank := 0
	for _, c := range all {
		if tr.Winner != "" && c.ReleaseID == tr.Winner {
			winnerRank = c.rank
			break
		}
	}
	out := make([]SearchCandidate, 0, len(all))
	links := linkIssuers{s: s}
	for _, c := range all {
		row := SearchCandidate{
			ReleaseID: historyField(c.ReleaseID), Name: historyField(c.Name), Indexer: historyField(c.Indexer),
			IndexerID: historyField(c.IndexerID), PackID: historyField(c.PackID), Size: c.Size, Height: c.Height,
			Score: c.Score, CustomFormats: c.CustomFormats, Rank: c.rank, Disposition: disposition(tr, c, winnerRank),
			Code: c.Outcome.Code, Reason: historyReason(c.Reason), Pinned: c.Pinned, Attempted: c.Attempted,
			HealthChecked: c.HealthChecked, Healthy: c.Healthy,
			FetchMillis: c.FetchDuration.Milliseconds(), HealthMillis: c.HealthDuration.Milliseconds(),
		}
		links.facts(&row, c.src.protocol, c.src.infoHash, core.Release{IndexerID: c.IndexerID, Indexer: c.Indexer, NZBURL: c.src.link})
		out = append(out, row)
		parent := len(out)
		for _, dup := range c.src.fallbacks {
			row := SearchCandidate{ReleaseID: historyField(dup.ID), Name: historyField(dup.Name), Indexer: historyField(dup.Indexer),
				IndexerID: historyField(dup.IndexerID), Size: dup.Size, Height: dup.Info.Height,
				Disposition: DispositionDuplicate, DuplicateOf: parent, Reason: "same release from another source"}
			if dup.Target != nil {
				row.PackID = historyField(dup.Target.PackID)
			}
			links.facts(&row, dup.Protocol, dup.InfoHash, dup)
			out = append(out, row)
		}
	}
	return out
}

// linkIssuers knows which configured indexers can strip their own links.
type linkIssuers struct {
	s     *Service
	known map[string]bool
}

// facts stores a Usenet link only as a configured indexer that issued it
// strips it for caching, and only when no credential-shaped value remains.
// Links of unknown indexers, torrent, magnet and stream links and request
// headers are never stored.
func (l *linkIssuers) facts(row *SearchCandidate, protocol, infoHash string, rel core.Release) {
	row.Protocol, row.InfoHash = protocol, strings.ToLower(historyField(infoHash))
	rel.NZBURL = strings.TrimSpace(rel.NZBURL)
	stripper, ok := l.s.indexer.(interface {
		core.IndexerDirectory
		StripLinkAuth(core.Release) core.Release
	})
	if protocol != core.ProtocolUsenet || rel.NZBURL == "" || rel.IndexerID == "" || !ok {
		return
	}
	if l.known == nil {
		l.known = map[string]bool{}
		for _, ix := range stripper.EnabledIndexers() {
			l.known[ix.IndexerID] = ix.IndexerID != ""
		}
	}
	if !l.known[rel.IndexerID] {
		return
	}
	if link := strings.TrimSpace(stripper.StripLinkAuth(rel).NZBURL); logredact.String(link) == link && len(link) <= historyFieldLimit {
		row.Link = link
	}
}

var (
	searchEncoder = sync.OnceValues(func() (*zstd.Encoder, error) {
		return zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedDefault))
	})
	searchDecoder = sync.OnceValues(func() (*zstd.Decoder, error) {
		return zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(historySearchBytes))
	})
)

// encodeSearch returns the compressed rows and how many it holds.
func encodeSearch(rows []SearchCandidate) ([]byte, int, error) {
	rows = rows[:min(len(rows), historySearchLimit)]
	raw, err := json.Marshal(rows)
	for err == nil && len(raw) > historySearchBytes && len(rows) > 0 {
		rows = rows[:len(rows)*historySearchBytes/len(raw)*9/10]
		raw, err = json.Marshal(rows)
	}
	if err != nil {
		return nil, 0, err
	}
	enc, err := searchEncoder()
	if err != nil {
		return nil, 0, err
	}
	return enc.EncodeAll(raw, []byte{searchBlobVersion}), len(rows), nil
}

var errSearchBlob = errors.New("resolver: unreadable stored search")

func decodeSearch(blob []byte) ([]SearchCandidate, error) {
	if len(blob) == 0 || blob[0] != searchBlobVersion {
		return nil, errSearchBlob
	}
	dec, err := searchDecoder()
	if err != nil {
		return nil, err
	}
	raw, err := dec.DecodeAll(blob[1:], nil)
	if err != nil || len(raw) > historySearchBytes {
		return nil, errors.Join(errSearchBlob, err)
	}
	var rows []SearchCandidate
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, errors.Join(errSearchBlob, err)
	}
	return rows, nil
}

// redactSearch applies a caller's diagnostic redaction to stored rows.
func redactSearch(ctx context.Context, rows []SearchCandidate, redact func(context.Context, string) string) []SearchCandidate {
	raw, err := json.Marshal(rows)
	if err != nil {
		return nil
	}
	var clean []SearchCandidate
	if json.Unmarshal([]byte(redact(ctx, string(raw))), &clean) != nil {
		return nil
	}
	return clean
}

// loadSearch reads one stored search, or nil when the row has none (rows
// written before full search history, or a write that did not finish).
func loadSearch(ctx context.Context, db *sql.DB, id int64) ([]SearchCandidate, error) {
	var blob []byte
	err := db.QueryRowContext(ctx, `SELECT data FROM resolver_history_candidates WHERE history_id=?`, id).Scan(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeSearch(blob)
}
