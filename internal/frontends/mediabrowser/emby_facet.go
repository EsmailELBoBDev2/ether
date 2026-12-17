package mediabrowser

import (
	"context"
	"encoding/base64"
	"strconv"
	"strings"
)

// Emby item links use one compact namespace for named facets. Storing the
// name in the reference lets a detail lookup probe the vocabulary by name.
const embyNamedFacetKind = "facet-named"

const embyFacetFallbackPrefix = "facet-"

func embyFacetFallback(kind, name string) string {
	return embyFacetFallbackPrefix + base64.RawURLEncoding.EncodeToString([]byte(kind+":"+name))
}

func isEmbyFacetRef(id string) bool {
	if strings.HasPrefix(id, embyFacetFallbackPrefix) {
		return true
	}
	n, err := strconv.ParseInt(id, 10, 32)
	return err == nil && n > 0
}

func (i *instance) embyFacetNumber(ctx context.Context, kind, name string) (int32, error) {
	ref := kind + ":" + name
	numbers, err := i.host.IDs.LookupCompactBatch(ctx, "emby", embyNamedFacetKind, []string{ref})
	return numbers[ref], err
}

func (i *instance) embyFacetRef(ctx context.Context, id string) (kind, name string, err error) {
	if i.protocol != "emby" {
		return "", "", strconv.ErrSyntax
	}
	var ref string
	if encoded, ok := strings.CutPrefix(id, embyFacetFallbackPrefix); ok {
		data, err := base64.RawURLEncoding.DecodeString(encoded)
		if err != nil {
			return "", "", err
		}
		ref = string(data)
	} else {
		n, err := strconv.ParseInt(id, 10, 32)
		if err != nil || n <= 0 {
			return "", "", strconv.ErrSyntax
		}
		ref, err = i.host.IDs.Resolve(ctx, "emby", embyNamedFacetKind, int32(n))
		if err != nil {
			return "", "", err
		}
	}
	kind, name, ok := strings.Cut(ref, ":")
	if !ok || name == "" || (kind != "genre" && kind != "musicgenre" && kind != "studio" && kind != "tag") {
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
	batch, err := i.host.IDs.LookupCompactBatch(ctx, "emby", embyNamedFacetKind, refs)
	if err == nil {
		for ref, id := range batch {
			result[strings.TrimPrefix(ref, kind+":")] = id
		}
	}
	return result
}
