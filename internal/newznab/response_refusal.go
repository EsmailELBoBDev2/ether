package newznab

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
)

// readThrottleError bounds what we read from a throttled response. If the
// document cannot be read, the transport status still establishes a pause.
func readThrottleError(resp *http.Response) error {
	reader, err := decodeBody(resp)
	if err != nil {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(reader, 4096))
	if err != nil {
		return nil
	}
	_, err = parseFeed(body, "")
	return err
}

// responseRefusal classifies a provider document alongside its transport
// status. An independent, explicit account directive takes precedence over
// release wording. A transport throttle alone does not override a release
// refusal, even when the response includes Retry-After.
func (c *Client) responseRefusal(ctx context.Context, resp *http.Response, retry string, parseErr error) error {
	now := c.now()
	throttled := rateLimitedHTTP(resp, now)
	var doc *APIError
	if errors.As(parseErr, &doc) {
		ae := *doc
		ae.HTTPStatus = resp.StatusCode
		desc := strings.ToLower(ae.Description)
		accountQuota := strings.Contains(desc, "api limit") || strings.Contains(desc, "indexer grab limit") ||
			strings.Contains(desc, "account-wide") || strings.Contains(desc, "account grab limit")
		if refusal := ClassifyGrabRefusal(&ae, now); refusal != nil && !accountQuota {
			refusal.HTTPStatus, refusal.DocumentCode = ae.HTTPStatus, ae.DocumentCode
			refusal.setRetryAfter(retry, now)
			return refusal
		}
		if ae.Budget || throttled {
			return c.recordRateLimit(ctx, retry, &ae)
		}
		return &ae
	}
	if throttled {
		return c.recordRateLimit(ctx, retry, &APIError{
			Code: resp.StatusCode, HTTPStatus: resp.StatusCode, Description: "too many requests", Budget: true,
		})
	}
	if resp.StatusCode != http.StatusOK {
		return &APIError{Code: resp.StatusCode, HTTPStatus: resp.StatusCode, Description: resp.Status,
			Budget: quotaDescription(resp.Status) || strings.Contains(strings.ToLower(resp.Status), "too many requests")}
	}
	return parseErr
}
