package app

import (
	"context"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/experience"
	"github.com/braedonsaunders/ether/internal/frontend"
)

type surfaceViewerPolicy struct{ app *App }

func (s surfaceViewerPolicy) SetMaxRating(ctx context.Context, actor *frontend.Viewer, rating string) error {
	if actor == nil || s.app == nil || s.app.users == nil {
		return core.ErrUnauthorized
	}
	v, err := s.app.users.ActiveUser(ctx, actor.ID)
	if err != nil || !experience.MaySetViewerRating(actor, v) {
		return core.ErrUnauthorized
	}
	return s.app.users.SetViewerMaxRating(ctx, v.ID, rating)
}

func (s surfaceViewerPolicy) Allowed(u *core.User, t *core.Title) bool {
	if s.app == nil || s.app.safety == nil {
		return t != nil && !t.Adult
	}
	if t != nil && s.app.isPersonalLocalKey(t.Key) {
		return t.LibraryID > 0 && experience.SectionAllowed(u, int(t.LibraryID)) && s.app.safety.PolicyAllowed(u, t)
	}
	return s.app.safety.Allowed(u, t)
}

func (s surfaceViewerPolicy) AllowedInContext(ctx context.Context, u *core.User, t *core.Title) bool {
	if s.app == nil || s.app.safety == nil {
		return t != nil && !t.Adult
	}
	if t != nil && s.app.isPersonalLocalKey(t.Key) {
		return t.LibraryID > 0 && experience.SectionAllowed(u, int(t.LibraryID)) && s.app.safety.PolicyAllowed(u, t)
	}
	if s.app.catalog != nil {
		if scope, scoped := core.LibraryVisibilityScope(ctx); scoped &&
			len(scope.CatalogueSources) == 1 &&
			(core.IsArrCatalogueSource(scope.CatalogueSources[0]) || core.IsLocalCatalogueSource(scope.CatalogueSources[0])) {
			return s.app.catalog.VisibleForLibrary(scope, u, t) && s.app.safety.PolicyAllowed(u, t)
		}
		return s.app.catalog.VisibleForViewerContext(ctx, u, t) && s.app.safety.PolicyAllowed(u, t)
	}
	return s.app.safety.Allowed(u, t)
}

func (s surfaceViewerPolicy) DiscoveryAllowed(u *core.User, t *core.Title) bool {
	if s.app == nil || s.app.safety == nil {
		return t != nil && !t.Adult
	}
	if t != nil && s.app.isPersonalLocalKey(t.Key) {
		return t.LibraryID > 0 && experience.SectionAllowed(u, int(t.LibraryID)) && s.app.safety.PolicyAllowed(u, t)
	}
	return s.app.safety.DiscoveryAllowed(u, t)
}

func (s surfaceViewerPolicy) DiscoveryAllowedInLibrary(f core.Filter, u *core.User, t *core.Title) bool {
	if t != nil && s.app != nil && s.app.isPersonalLocalKey(t.Key) {
		return s.DiscoveryAllowed(u, t)
	}
	if s.app == nil || s.app.safety == nil || s.app.catalog == nil ||
		len(f.CatalogueSources) != 1 ||
		(!core.IsArrCatalogueSource(f.CatalogueSources[0]) && !core.IsLocalCatalogueSource(f.CatalogueSources[0])) {
		return s.DiscoveryAllowed(u, t)
	}
	return s.app.catalog.DiscoveryVisibleForLibrary(f, u, t) && s.app.safety.PolicyAllowed(u, t)
}

func (s surfaceViewerPolicy) TitleFacts(u *core.User) core.TitleFacts {
	if s.app == nil || s.app.safety == nil {
		return 0
	}
	return s.app.safety.TitleFacts(u)
}

func (s surfaceViewerPolicy) CanPlay(u *core.User, remote bool, now time.Time) bool {
	if s.app == nil || s.app.safety == nil {
		return u != nil
	}
	return s.app.safety.CanPlay(u, remote, now)
}

func (s surfaceViewerPolicy) ConfirmPlayback(ctx context.Context, u *core.User, remote bool, now time.Time) (*core.User, error) {
	if s.app == nil || s.app.safety == nil {
		return nil, core.ErrPolicyUnconfirmed
	}
	return s.app.safety.ConfirmPlayback(ctx, u, remote, now)
}

func (s surfaceViewerPolicy) DownloadTranscodingDisabled(u *core.User) bool {
	return s.app != nil && s.app.safety != nil && s.app.safety.DownloadTranscodingDisabled(u)
}

func (s surfaceViewerPolicy) DownloadAllowance(u *core.User) core.DownloadAllowance {
	if s.app == nil || s.app.safety == nil {
		return core.DownloadAllowance{}
	}
	return s.app.safety.DownloadAllowance(u)
}

func (s surfaceViewerPolicy) AdmitDownload(ctx context.Context, u *core.User, key core.RatingKey, estimatedBytes int64) core.DownloadLimitDecision {
	if s.app == nil || s.app.safety == nil {
		return core.DownloadLimitDecision{Allowed: true}
	}
	return s.app.safety.AdmitDownload(ctx, u, key, estimatedBytes)
}

func (s surfaceViewerPolicy) OfflineDownloadReceipt(ctx context.Context, u *core.User, receipt string) (core.OfflineDownloadBinding, error) {
	if s.app == nil || s.app.safety == nil {
		return core.OfflineDownloadBinding{}, core.ErrNotAvailable
	}
	return s.app.safety.OfflineDownloadReceipt(ctx, u, receipt)
}

func (s surfaceViewerPolicy) AdmitOfflineDownload(ctx context.Context, u *core.User, key core.RatingKey, receipt string, binding core.OfflineDownloadBinding, expectedETag string, bytes int64) (core.DownloadLimitDecision, error) {
	if s.app == nil || s.app.safety == nil {
		return core.DownloadLimitDecision{}, core.ErrNotAvailable
	}
	return s.app.safety.AdmitOfflineDownload(ctx, u, key, receipt, binding, expectedETag, bytes)
}

func (s surfaceViewerPolicy) RemainingDailyDownloads(ctx context.Context, u *core.User) (int, int, bool) {
	if s.app == nil || s.app.safety == nil {
		return 0, 0, false
	}
	return s.app.safety.RemainingDailyDownloads(ctx, u)
}
