package livetv

import (
	"context"
	"database/sql/driver"
	"encoding/json"

	"github.com/braedonsaunders/ether/internal/frontend/kit/ids"
	"github.com/braedonsaunders/ether/internal/store"
	"modernc.org/sqlite"
)

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("ether_channel_guid", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		id, _ := args[0].(string)
		guid, _ := ids.StringGUID(ids.Channel, id)
		return guid, nil
	})
	const index = "CREATE INDEX livetv_channel_guid ON livetv_channels(ether_channel_guid(id));"
	prefix, _ := ids.StringGUID(ids.Channel, "channel")
	store.Register("livetv_channel_guid", 1, index)
	store.RegisterDialect("livetv_channel_guid", 1, store.Postgres, `
		CREATE FUNCTION ether_channel_guid(text) RETURNS text LANGUAGE sql IMMUTABLE STRICT AS $$
			SELECT '`+prefix[:16]+`' || substr(encode(sha256(convert_to($1,'UTF8')), 'hex'), 1, 16)
		$$;
	`+index)
	store.RegisterAfter("livetv_channel_guid", "livetv")
}

// ChannelsByGUID reads at most two enabled channel rows per normalized GUID.
// A two-row result lets callers reject ambiguous channel identities.
func (s *Service) ChannelsByGUID(ctx context.Context, guid string) ([]Channel, error) {
	enabled := "json_extract(data,'$.enabled')=1"
	if store.DialectOf(s.o.DB) == store.Postgres {
		enabled = "(data::jsonb->>'enabled')='true'"
	}
	rows, err := s.o.DB.QueryContext(ctx, `SELECT data FROM livetv_channels WHERE ether_channel_guid(id)=? AND `+enabled+` LIMIT 2`, guid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var channels []Channel
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var channel Channel
		if err := json.Unmarshal(raw, &channel); err != nil {
			return nil, err
		}
		channels = append(channels, channel)
	}
	return channels, rows.Err()
}
