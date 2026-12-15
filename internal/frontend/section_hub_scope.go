package frontend

import "context"

type sectionHubScopeKey struct{}

// WithSectionHubLibrary supplies the library whose membership the viewer
// revision must cover. The same scope is restored on detached refreshes.
func WithSectionHubLibrary(ctx context.Context, id LibraryID) context.Context {
	return context.WithValue(ctx, sectionHubScopeKey{}, id)
}

func SectionHubLibrary(ctx context.Context) LibraryID {
	id, _ := ctx.Value(sectionHubScopeKey{}).(LibraryID)
	return id
}
