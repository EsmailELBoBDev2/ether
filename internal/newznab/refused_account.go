package newznab

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/events"
	"github.com/braedonsaunders/ether/internal/logredact"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("newznab_refused_accounts", 1, `
CREATE TABLE newznab_refused_accounts (
  indexer_id TEXT PRIMARY KEY,
  endpoint TEXT NOT NULL,
  since_ns BIGINT NOT NULL,
  retry_at_ns BIGINT NOT NULL,
  times INTEGER NOT NULL
);`)
}

const (
	// An indexer that turns the account away is asked again after a growing
	// pause. The first is short: some answer "wrong key" while their own
	// database is down.
	refusedPauseMin = 5 * time.Minute
	refusedPauseMax = 6 * time.Hour
	// refusedProbeTime is how long the one request sent after a pause holds
	// back the others. Its answer ends that earlier.
	refusedProbeTime = 2 * time.Minute
	// refusedReread is how often a node that rests looks whether another
	// node's request, or the owner's Test there, was accepted.
	refusedReread   = time.Minute
	maxRefusalWords = 200
)

func refusedPause(times int) time.Duration {
	return min(refusedPauseMax, refusedPauseMin<<min(max(times, 1)-1, 10))
}

// refusedAccount is the rest an indexer gets after it turned Ether's account
// away: a wrong key, a suspended or an unverified account. It belongs to the
// address and key that were refused, so a change of either ends it.
type refusedAccount struct {
	mu       sync.Mutex
	account  cooldownAccount
	loadedAt time.Time
	refusedState
}

type refusedState struct {
	times  int // refusals in a row, 0 when the account is accepted
	since  time.Time
	at     time.Time // the latest refusal
	until  time.Time
	stored int64 // retry_at_ns this node last read or wrote
	probe  bool  // until belongs to a request under way, not to a refusal
}

func (r *refusedAccount) clear() { r.refusedState = refusedState{} }

// accountRestError is Ether's own refusal to ask such an indexer.
type accountRestError struct {
	name  string
	until time.Time
}

func (e *accountRestError) Error() string {
	return fmt.Sprintf("indexer %q refused Ether's account and is asked again later", e.name)
}
func (e *accountRestError) Unwrap() error { return core.ErrSourceAuth }

// accountRefused reports that ae turns the account away, not one request.
func (c *Client) accountRefused(ae *APIError, resp *http.Response) bool {
	switch ae.DocumentCode {
	case 100, 101, 102:
		return true
	case 0:
		return resp.StatusCode == http.StatusUnauthorized && resp.Request != nil && c.ownAddress(resp.Request.URL.String())
	}
	return false
}

func (c *Client) ownAddress(rawURL string) bool {
	own := hostKey(c.Config().URL)
	return own != "" && hostKey(rawURL) == own
}

// loadRefusedAccount reads the rest a run before this one left, so that no
// Play has to.
func (c *Client) loadRefusedAccount() {
	if c.db == nil || c.Config().UsesBackend() {
		return
	}
	c.refused.mu.Lock()
	defer c.refused.mu.Unlock()
	c.loadRefusedLocked(context.Background())
}

// loadRefusedLocked reads the stored rest once, and then now and again while
// it lasts.
func (c *Client) loadRefusedLocked(ctx context.Context) {
	r, account, now := &c.refused, c.cooldownAccount(), c.now()
	if r.account != account {
		if r.account.id != "" {
			r.loadedAt = now // the change dropped what was stored
		}
		r.account = account
		r.clear()
	}
	if c.db == nil || !r.loadedAt.IsZero() && (r.times == 0 || now.Sub(r.loadedAt) < refusedReread) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var endpoint string
	var since, retryAt int64
	var times int
	err := c.db.QueryRowContext(ctx, `SELECT endpoint, since_ns, retry_at_ns, times FROM newznab_refused_accounts WHERE indexer_id=?`, account.id).
		Scan(&endpoint, &since, &retryAt, &times)
	switch {
	case errors.Is(err, sql.ErrNoRows), err == nil && endpoint != account.endpoint:
		r.clear()
	case err != nil:
		return // what this node knows still holds
	case retryAt != r.stored || r.times == 0:
		r.times, r.since, r.stored, r.probe = times, time.Unix(0, since), retryAt, false
		r.until = time.Unix(0, retryAt)
		if limit := now.Add(refusedPauseMax); r.until.After(limit) {
			r.until = limit // the clock was set back
		}
	}
	r.loadedAt = now
}

// accountRest refuses a request to an indexer that turned Ether's account
// away. After the pause the first request with send set goes out as the one
// probe, and all others wait for its answer. Keep work never is that probe,
// nor a request for capabilities, which many indexers answer without a key.
func (c *Client) accountRest(ctx context.Context, send bool) error {
	if core.IndexerPurpose(ctx) == core.IndexerPurposeTest || c.Config().UsesBackend() {
		return nil
	}
	r := &c.refused
	r.mu.Lock()
	defer r.mu.Unlock()
	c.loadRefusedLocked(ctx)
	if r.times == 0 {
		return nil
	}
	now := c.now()
	_, _, caps := capsRequest(ctx)
	if now.Before(r.until) || caps || keepFlight(ctx) {
		return &searchGapError{until: later(r.until, now), err: &accountRestError{name: c.Name(), until: r.until}}
	}
	if !send {
		return nil
	}
	until := now.Add(refusedProbeTime)
	if c.db != nil {
		claimCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		res, err := c.db.ExecContext(store.WithoutSQLiteWriterWait(claimCtx), `UPDATE newznab_refused_accounts SET retry_at_ns=?
WHERE indexer_id=? AND endpoint=? AND (retry_at_ns<=? OR retry_at_ns=?)`, until.UnixNano(), r.account.id, r.account.endpoint, now.UnixNano(), r.stored)
		if err == nil {
			if n, rowErr := res.RowsAffected(); rowErr == nil && n == 0 {
				// Another node's request is under way, or was answered.
				r.loadedAt = time.Time{}
				if c.loadRefusedLocked(ctx); r.times == 0 {
					return nil
				} else if now.Before(r.until) {
					return &searchGapError{until: r.until, err: &accountRestError{name: c.Name(), until: r.until}}
				}
			} else {
				r.stored = until.UnixNano()
			}
		}
	}
	r.until, r.probe = until, true
	return nil
}

// noteAccountRefused starts or lengthens the rest.
func (c *Client) noteAccountRefused(ctx context.Context, ae *APIError) {
	_, _, caps := capsRequest(ctx)
	if caps || core.IndexerPurpose(ctx) == core.IndexerPurposeTest || c.requestCooldownAccount(ctx) != c.cooldownAccount() {
		return
	}
	r := &c.refused
	r.mu.Lock()
	if r.times == 0 {
		r.loadedAt = time.Time{} // another node may have been refused already
	}
	c.loadRefusedLocked(context.WithoutCancel(ctx))
	now := c.now()
	if r.times > 0 && !r.probe && now.Before(r.until) {
		r.mu.Unlock()
		return // sent before the rest began
	}
	if r.times == 0 {
		r.since = now
	}
	r.times++
	r.at, r.probe = now, false
	r.until = now.Add(refusedPause(r.times))
	r.stored, r.loadedAt = r.until.UnixNano(), now
	account, since, until, times := r.account, r.since, r.until, r.times
	r.mu.Unlock()
	if c.db != nil {
		c.queueUsageJob(func(ctx context.Context) error {
			_, err := c.db.ExecContext(ctx, `INSERT INTO newznab_refused_accounts(indexer_id, endpoint, since_ns, retry_at_ns, times) VALUES (?,?,?,?,?)
ON CONFLICT(indexer_id) DO UPDATE SET endpoint=excluded.endpoint, since_ns=excluded.since_ns, retry_at_ns=excluded.retry_at_ns, times=excluded.times`,
				account.id, account.endpoint, since.UnixNano(), until.UnixNano(), times)
			return err
		})
	}
	c.log.Warn("indexer refused Ether's account", "indexer", logredact.IndexerRef(c.indexerID()), "code", ae.Code, "times", times, "retry_at", until)
	c.publishDomainEvent(events.EventIndexerAccountRefused, events.IndexerAccountRefusedPayload{
		IndexerID: c.indexerID(), IndexerName: c.Name(), Code: ae.Code, Message: c.refusalWords(ae.Description), Since: since.UTC(), RetryAt: until.UTC(),
	})
}

// noteAccountUndecided ends the turn of a probe whose answer said nothing of
// the account, so that the next request may ask.
func (c *Client) noteAccountUndecided() {
	r := &c.refused
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.times > 0 && r.probe {
		r.until, r.probe = c.now(), false
	}
}

// noteAccountAccepted ends the rest: an answer that needs the key arrived to
// a request sent at began.
func (c *Client) noteAccountAccepted(began time.Time) {
	r := &c.refused
	r.mu.Lock()
	refused := r.times > 0 && r.account == c.cooldownAccount() && !began.Before(r.at)
	r.mu.Unlock()
	if refused {
		c.forgetRefusedAccount()
	}
}

// forgetRefusedAccount drops the rest and closes the owner's problem.
func (c *Client) forgetRefusedAccount() {
	r := &c.refused
	r.mu.Lock()
	known := r.times > 0
	id := r.account.id
	r.clear()
	r.loadedAt = c.now() // the row goes with the queued write
	r.mu.Unlock()
	if id == "" {
		id = c.cooldownAccount().id
	}
	accepted := func() {
		c.publishDomainEvent(events.EventIndexerAccountAccepted, events.IndexerAccountAcceptedPayload{IndexerID: c.indexerID(), IndexerName: c.Name()})
	}
	if known {
		accepted()
	}
	if c.db == nil {
		return
	}
	c.queueUsageJob(func(ctx context.Context) error {
		res, err := c.db.ExecContext(ctx, `DELETE FROM newznab_refused_accounts WHERE indexer_id=?`, id)
		if err != nil || known {
			return err
		}
		if n, rowErr := res.RowsAffected(); rowErr == nil && n > 0 {
			accepted()
		}
		return nil
	})
}

// restsRefused reports a known rest for the status pages.
func (c *Client) restsRefused(ctx context.Context) bool {
	if c.Config().UsesBackend() {
		return false
	}
	c.refused.mu.Lock()
	defer c.refused.mu.Unlock()
	c.loadRefusedLocked(ctx)
	return c.refused.times > 0
}

var (
	wordsLink  = regexp.MustCompile(`(?i)\b(?:https?://|www\.)\S+`)
	wordsEmail = regexp.MustCompile(`\S+@\S+\.\S+`)
)

// refusalWords is what the indexer said, without its address, the key or an
// e-mail address.
func (c *Client) refusalWords(s string) string {
	cfg := c.Config()
	s = strings.Join(strings.Fields(strings.ToValidUTF8(s, "")), " ")
	hide := func(secret, with string) {
		if len(secret) >= 4 {
			s = regexp.MustCompile("(?i)"+regexp.QuoteMeta(secret)).ReplaceAllLiteralString(s, with)
		}
	}
	hide(cfg.APIKey, "[key]")
	hide(url.QueryEscape(cfg.APIKey), "[key]")
	s = wordsLink.ReplaceAllLiteralString(s, "[link]")
	s = wordsEmail.ReplaceAllLiteralString(s, "[e-mail]")
	if u, err := url.Parse(cfg.URL); err == nil {
		hide(u.Host, "[address]")
		hide(u.Hostname(), "[address]")
		// The site's own name without "api.": some answer from there.
		if parts := strings.Split(u.Hostname(), "."); len(parts) > 2 {
			hide(strings.Join(parts[len(parts)-2:], "."), "[address]")
		}
	}
	s = logredact.String(s)
	if utf8.RuneCountInString(s) > maxRefusalWords {
		s = string([]rune(s)[:maxRefusalWords]) + "…"
	}
	return s
}
