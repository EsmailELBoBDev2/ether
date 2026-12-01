package livetv

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/braedonsaunders/ether/internal/store"
)

func guideKeySet(db *sql.DB) string {
	if store.DialectOf(db) == store.Postgres {
		return `SELECT value->>0, value->>1 FROM json_array_elements(CAST(? AS json))`
	}
	return `SELECT json_extract(value, '$[0]'), json_extract(value, '$[1]') FROM json_each(?)`
}

type exportSourcesKey struct{}

// Load the source policy once for the lineup, including alternate streams.
func (s *Service) withExportSources(ctx context.Context, channels []Channel) (context.Context, error) {
	sources := make(map[string]authEntry)
	for _, c := range channels {
		sources[c.SourceID] = authEntry{}
		for _, stream := range c.StreamSources {
			sources[stream.AuthSourceID] = authEntry{}
		}
	}
	delete(sources, "")
	if len(sources) == 0 {
		return ctx, nil
	}
	ids := make([]string, 0, len(sources))
	for id := range sources {
		ids = append(ids, id)
	}
	payload, err := json.Marshal(ids)
	if err != nil {
		return ctx, err
	}
	set := `SELECT value FROM json_each(?)`
	if store.DialectOf(s.o.DB) == store.Postgres {
		set = `SELECT value FROM json_array_elements_text(CAST(? AS json))`
	}
	rows, err := s.o.DB.QueryContext(ctx, `SELECT id, data FROM livetv_sources WHERE id IN (`+set+`)`, string(payload))
	if err != nil {
		return ctx, err
	}
	defer rows.Close()
	now := s.o.Now()
	for rows.Next() {
		var id string
		var data []byte
		if err := rows.Scan(&id, &data); err != nil {
			return ctx, err
		}
		src, _, err := s.decodeSource(data)
		if err != nil {
			return ctx, err
		}
		sources[id] = authEntryFromSource(src, now)
	}
	return context.WithValue(ctx, exportSourcesKey{}, sources), rows.Err()
}
