package frontend

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
)

// HomeSourceReporter reports optional source failures to the owner.
type HomeSourceReporter func(ctx context.Context, pluginID, name, stage string, err error)

type homeSourceReporterKey struct{}

func WithHomeSourceReporter(ctx context.Context, report HomeSourceReporter) context.Context {
	return context.WithValue(ctx, homeSourceReporterKey{}, report)
}

func HasHomeSourceReporter(ctx context.Context) bool {
	_, ok := ctx.Value(homeSourceReporterKey{}).(HomeSourceReporter)
	return ok
}

// OmitUnavailableHomeSource marks a page incomplete when an optional source
// failed. Storage, authorization and request failures still reach the caller.
func OmitUnavailableHomeSource(ctx context.Context, pluginID, name, stage string, err error) bool {
	if ctx.Err() != nil || !IsUnavailableHomeSource(err) {
		return false
	}
	ReportHomeWorkPending(ctx)
	slog.WarnContext(ctx, "Home source unavailable", "plugin", pluginID, "source", name, "stage", stage, "error_class", fmt.Sprintf("%T", err))
	if report, _ := ctx.Value(homeSourceReporterKey{}).(HomeSourceReporter); report != nil {
		report(ctx, pluginID, name, stage, err)
	}
	return true
}

func IsUnavailableHomeSource(err error) bool {
	var upstream *url.Error
	return errors.Is(err, ErrNotAvailable) || errors.Is(err, ErrPreparing) ||
		errors.Is(err, ErrSourceUnavailable) || errors.Is(err, ErrSourceGone) ||
		errors.Is(err, ErrNoSources) || errors.Is(err, ErrLiveGuideStale) ||
		errors.Is(err, ErrDebridAuth) || errors.Is(err, ErrJobsBusy) ||
		errors.Is(err, ErrRateLimited) || errors.As(err, &upstream)
}
