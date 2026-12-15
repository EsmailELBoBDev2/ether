package core

// TitleBrowseRank is a trusted, parameterized SELECT over one stored title
// scope. Its columns are rating_key, sort_value and sort_title. The catalogue
// combines these narrow rows before fetching the page's title payloads.
type TitleBrowseRank struct {
	SQL  string
	Args []any
	// PluginLibrary is the library that owns the keys, including keys
	// surfaced in a collection. Distinct owners have disjoint keys.
	PluginLibrary LibraryID
}
