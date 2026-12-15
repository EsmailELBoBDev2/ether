package ratings

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"github.com/braedonsaunders/ether/internal/store"
)

const freeDailyLookups = 1000

func init() {
	store.Register("ratings", 2, `CREATE TABLE ratings_lookup_budget (
		provider TEXT NOT NULL,
		key_hash TEXT NOT NULL,
		day_end BIGINT NOT NULL,
		used INTEGER NOT NULL,
		PRIMARY KEY(provider, key_hash)
	);`)
}

// Reserve just before sending a request, including requests that fail. The
// database keeps the daily count shared across workers, restarts and leaders.
// An explicit title recheck can still use a paid key beyond the free allowance.
func (s *Service) reserveLookup(ctx context.Context, provider, apiKey string, recheck bool) error {
	end := nextQuotaDay(s.o.Now())
	hash := sha256.Sum256([]byte(apiKey))
	result, err := s.db.ExecContext(ctx, `INSERT INTO ratings_lookup_budget(provider, key_hash, day_end, used)
		VALUES(?,?,?,1)
		ON CONFLICT(provider, key_hash) DO UPDATE SET
			used=CASE WHEN ratings_lookup_budget.day_end < excluded.day_end THEN 1 ELSE ratings_lookup_budget.used+1 END,
			day_end=CASE WHEN ratings_lookup_budget.day_end < excluded.day_end THEN excluded.day_end ELSE ratings_lookup_budget.day_end END
		WHERE ratings_lookup_budget.day_end < excluded.day_end OR ratings_lookup_budget.used < ? OR ?`,
		provider, hex.EncodeToString(hash[:]), end.Unix(), freeDailyLookups, recheck)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return &ProviderError{Provider: provider, Code: ProviderDailyLimit, RetryAt: end}
	}
	return nil
}
