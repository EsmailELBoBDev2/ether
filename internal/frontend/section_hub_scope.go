package frontend

import "context"

type sectionHubScopeKey struct{}

type SectionHubScope struct {
	Library      LibraryID
	Media        MediaType
	GateRevision string
}

// WithSectionHubScope supplies the library and media whose revisions a
// section response uses. Detached refreshes restore the same scope.
func WithSectionHubScope(ctx context.Context, scope SectionHubScope) context.Context {
	return context.WithValue(ctx, sectionHubScopeKey{}, scope)
}

func SectionHubScopeFrom(ctx context.Context) SectionHubScope {
	scope, _ := ctx.Value(sectionHubScopeKey{}).(SectionHubScope)
	return scope
}
