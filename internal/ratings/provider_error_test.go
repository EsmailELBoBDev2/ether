package ratings

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

func TestProviderResponseRetry(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	nextDay := nextQuotaDay(now)
	for _, tc := range []struct {
		name, provider string
		status         int
		body           string
		header         http.Header
		code           ProviderErrorCode
		retry          time.Time
	}{
		{"OMDb quota on 401", "omdb", 401, `{"Response":"False","Error":"Request limit reached!"}`, nil, ProviderDailyLimit, nextDay},
		{"OMDb wrong key on 401", "omdb", 401, `{"Response":"False","Error":"Invalid API key!"}`, nil, ProviderKeyRejected, time.Time{}},
		{"MDBList daily quota", "mdblist", 429, `{"error":"Daily API limit exceeded!"}`, nil, ProviderDailyLimit, nextDay},
		{"MDBList quota headers", "mdblist", 429, "", http.Header{"X-Ratelimit-Remaining": {"0"}}, ProviderDailyLimit, nextDay},
		{"429 retry seconds", "mdblist", 429, "", http.Header{"Retry-After": {"60"}}, ProviderSlowDown, now.Add(time.Minute)},
		{"429 retry date", "mdblist", 429, "", http.Header{"Retry-After": {now.Add(time.Hour).Format(http.TimeFormat)}}, ProviderSlowDown, now.Add(time.Hour)},
		{"429 no headers", "omdb", 429, "", nil, ProviderSlowDown, now.Add(retryDelay)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := providerResponseError(tc.provider, &http.Response{StatusCode: tc.status, Header: tc.header}, []byte(tc.body), now)
			if got == nil || got.Code != tc.code || !got.RetryAt.Equal(tc.retry) {
				t.Fatalf("got %+v, want %s at %v", got, tc.code, tc.retry)
			}
		})
	}
}

func TestLookupBudgetIsSharedAndResets(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	options := Options{Now: func() time.Time { return now }}
	first, second := New(db, options), New(db, options)
	for i := 0; i < freeDailyLookups; i++ {
		if err := first.reserveLookup(ctx, "omdb", "key", false); err != nil {
			t.Fatalf("reservation %d: %v", i+1, err)
		}
	}
	var failure *ProviderError
	err = second.reserveLookup(ctx, "omdb", "key", false)
	if !errors.As(err, &failure) || failure.Code != ProviderDailyLimit || !failure.RetryAt.Equal(nextQuotaDay(now)) {
		t.Fatalf("expected daily limit from another service, got %v", err)
	}
	if err := second.reserveLookup(ctx, "omdb", "key", true); err != nil {
		t.Fatalf("explicit title recheck: %v", err)
	}
	if err := second.reserveLookup(ctx, "omdb", "other key", false); err != nil {
		t.Fatalf("other key: %v", err)
	}
	now = nextQuotaDay(now)
	if err := second.reserveLookup(ctx, "omdb", "key", false); err != nil {
		t.Fatalf("new day: %v", err)
	}
}
