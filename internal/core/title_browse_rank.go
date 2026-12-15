package core

// TitleBrowseRank is a trusted, parameterized SELECT over one stored title
// scope. Its columns are rating_key, sort_value and sort_title. The catalogue
// combines these narrow rows before fetching the page's title payloads.
type TitleBrowseRank struct {
	SQL  string
	Args []any
	// Membership omits all sort expressions, so counts can share a cache
	// across sorts. CacheArgs normalizes clock bounds for minute-keyed reads.
	MembershipSQL  string
	MembershipArgs []any
	CacheArgs      []any
	CollectionID   int64
	// PluginLibrary is the library that owns the keys, including keys
	// surfaced in a collection. Distinct owners have disjoint keys.
	PluginLibrary LibraryID
}

// TitleIndexOrderSQL packs the parent, disc, index and title tuple into one
// value so native roots and plugin rows can share the same ordered union.
func TitleIndexOrderSQL(postgres bool, parentTitle, parentKey, disc, index, title string) string {
	fixed := func(value string) string {
		if postgres {
			return "lpad(CAST((" + value + ") AS TEXT),20,'0')"
		}
		return "printf('%020d',(" + value + "))"
	}
	separator := "char(1)"
	if postgres {
		separator = "chr(1)"
	}
	return "(" + parentTitle + " || " + separator + " || " + fixed(parentKey) + " || " + fixed(disc) + " || " + fixed(index) + " || " + title + ")"
}
