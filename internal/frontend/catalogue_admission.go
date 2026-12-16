package frontend

import (
	"context"
	"net/http"
)

type catalogueViewerAdmissionKey struct{}

// WithCatalogueViewerAdmission installs the listener's admission policy.
// Protocol middleware calls it after authenticating the viewer.
func WithCatalogueViewerAdmission(ctx context.Context, acquire func(context.Context, int64) (func(), error)) context.Context {
	return context.WithValue(ctx, catalogueViewerAdmissionKey{}, acquire)
}

func ServeCatalogueViewer(w http.ResponseWriter, r *http.Request, viewerID int64, next http.Handler) {
	if acquire, ok := r.Context().Value(catalogueViewerAdmissionKey{}).(func(context.Context, int64) (func(), error)); ok {
		release, err := acquire(r.Context(), viewerID)
		if err != nil {
			w.Header().Set("Retry-After", "1")
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		defer release()
	}
	next.ServeHTTP(w, r)
}
