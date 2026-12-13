package stats

import (
	"context"
	"strconv"
	"time"
)

// ViewingReport describes plays that started during [Since, Until). Counters
// cover the whole window. Titles is a bounded breakdown.
type ViewingReport struct {
	Since         time.Time `json:"since"`
	Until         time.Time `json:"until"`
	Plays         int64     `json:"plays"`
	Completed     int64     `json:"completed"`
	UniqueViewers int       `json:"uniqueViewers"`
	WatchedMS     int64     `json:"watchedMs"`
	Bytes         int64     `json:"bytes"`
	Titles        []Bucket  `json:"titles"`
}

func reportPeriod(since, until time.Time, user int64) (string, []any) {
	where := ` FROM stats_plays WHERE started>=? AND started<? AND ` + successfulPlayFilter("")
	args := []any{since.Unix(), until.Unix()}
	if user != 0 {
		where += ` AND user_id=?`
		args = append(args, user)
	}
	return where, args
}

func (s *Service) Report(ctx context.Context, since, until time.Time, user int64) (ViewingReport, error) {
	out := ViewingReport{Since: since, Until: until}
	where, args := reportPeriod(since, until, user)
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*),CAST(COALESCE(SUM(completed),0) AS BIGINT),
		COUNT(DISTINCT user_id),CAST(COALESCE(SUM(watched_ms),0) AS BIGINT),CAST(COALESCE(SUM(bytes),0) AS BIGINT)`+where, args...).Scan(
		&out.Plays, &out.Completed, &out.UniqueViewers, &out.WatchedMS, &out.Bytes)
	if err != nil {
		return out, err
	}
	out.Titles, err = s.titleBuckets(ctx, where, args)
	return out, err
}

func (s *Service) titleBuckets(ctx context.Context, where string, args []any) ([]Bucket, error) {
	// Distinguish channels, known catalogue keys, and old rows with only a
	// title label. Use the latest nonempty name observed in the window.
	rows, err := s.db.QueryContext(ctx, `WITH period AS (
		SELECT channel_id, CASE WHEN channel_id='' AND rating_key>0 THEN rating_key ELSE 0 END AS title_key,
			CASE WHEN channel_id='' AND rating_key<=0 THEN title ELSE '' END AS fallback,
			CASE WHEN channel_id<>'' THEN COALESCE(NULLIF(channel_name,''),title) ELSE title END AS label,
			started,id,watched_ms,bytes`+where+`
	), ranked AS (
		SELECT *,ROW_NUMBER() OVER (PARTITION BY channel_id,title_key,fallback
			ORDER BY CASE WHEN label='' THEN 1 ELSE 0 END,started DESC,id DESC) AS position FROM period
	)
	SELECT MAX(CASE WHEN position=1 THEN label END),channel_id,title_key,COUNT(*),
		CAST(SUM(watched_ms) AS BIGINT),CAST(SUM(bytes) AS BIGINT)
	FROM ranked GROUP BY channel_id,title_key,fallback
	ORDER BY 4 DESC,5 DESC,1,2,3 LIMIT 366`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Bucket{}
	for rows.Next() {
		var b Bucket
		var key int64
		if err := rows.Scan(&b.Label, &b.ChannelID, &key, &b.Plays, &b.WatchedMS, &b.Bytes); err != nil {
			return nil, err
		}
		if key > 0 {
			b.Key = strconv.FormatInt(key, 10)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Service) viewerBuckets(ctx context.Context, where string, args []any) ([]Bucket, error) {
	rows, err := s.db.QueryContext(ctx, `WITH ranked AS (
		SELECT user_id,username,watched_ms,bytes,ROW_NUMBER() OVER (PARTITION BY user_id
			ORDER BY CASE WHEN username='' THEN 1 ELSE 0 END,started DESC,id DESC) AS position`+where+`
	)
	SELECT user_id,MAX(CASE WHEN position=1 THEN username END),COUNT(*),
		CAST(SUM(watched_ms) AS BIGINT),CAST(SUM(bytes) AS BIGINT)
	FROM ranked GROUP BY user_id ORDER BY 3 DESC,2,1 LIMIT 366`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Bucket{}
	for rows.Next() {
		var b Bucket
		var id int64
		if err := rows.Scan(&id, &b.Label, &b.Plays, &b.WatchedMS, &b.Bytes); err != nil {
			return nil, err
		}
		b.Key = strconv.FormatInt(id, 10)
		out = append(out, b)
	}
	return out, rows.Err()
}
