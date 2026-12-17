package mediabrowser

import (
	"context"
	"strconv"
	"strings"
)

// Emby item links use one compact namespace for named facets. Storing the
// name in the reference lets a detail lookup probe the vocabulary by name.
const embyNamedFacetKind = "facet-named"

func (i *instance) embyFacetNumber(ctx context.Context, kind, name string) (int32, error) {
	return i.host.IDs.Compact(ctx, "emby", embyNamedFacetKind, kind+":"+name)
}

func (i *instance) embyFacetRef(ctx context.Context, id string) (kind, name string, err error) {
	n, err := strconv.ParseInt(id, 10, 32)
	if err != nil || n <= 0 || i.protocol != "emby" {
		return "", "", strconv.ErrSyntax
	}
	ref, err := i.host.IDs.Resolve(ctx, "emby", embyNamedFacetKind, int32(n))
	if err != nil {
		return "", "", err
	}
	kind, name, ok := strings.Cut(ref, ":")
	if !ok || name == "" || (kind != "genre" && kind != "musicgenre" && kind != "studio") {
		return "", "", strconv.ErrSyntax
	}
	return kind, name, nil
}

// embyFacetNumbers maps the returned vocabulary page in one batch. The
// catalogue publisher has already allocated IDs for stored catalogue facts.
func (i *instance) embyFacetNumbers(ctx context.Context, kind string, keys []string) map[string]int32 {
	result := make(map[string]int32, len(keys))
	refs := make([]string, len(keys))
	for n, key := range keys {
		refs[n] = kind + ":" + key
	}
	const batchSize = 250 // CompactBatch's input size, independent of the client page limit.
	for start := 0; start < len(refs); start += batchSize {
		batch, err := i.host.IDs.CompactBatch(ctx, "emby", embyNamedFacetKind, refs[start:min(start+batchSize, len(refs))])
		if err != nil {
			continue
		}
		for ref, id := range batch {
			result[strings.TrimPrefix(ref, kind+":")] = id
		}
	}
	return result
}
