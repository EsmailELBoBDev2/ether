package app

import (
	"testing"

	"github.com/braedonsaunders/ether/internal/catalog"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestNetworkRuleFacetsFollowSavedRulesAndTitleChanges(t *testing.T) {
	ctx := t.Context()
	db := store.OpenTest(t)
	c, err := catalog.New(db, nil, config.Catalog{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	harbor, other := core.ShowKey(1), core.ShowKey(2)
	for i, studio := range []string{"Harbor TV", "Summit Channel"} {
		key := core.ShowKey(int64(i + 1))
		exec(`INSERT INTO catalog_titles(key,type,title,sort_title,browsable,detail,released_ts,content_rating_rank,rating,language)
		 VALUES(?,'show','Fixture','Fixture',1,1,100,1,5,'en')`, key)
		exec("INSERT INTO catalog_studios(key,studio) VALUES(?,?)", key, studio)
	}
	exec("INSERT INTO catalog_keywords(key,keyword) VALUES(?,'Underwater')", other)
	exec("INSERT INTO catalog_genres(key,genre) VALUES(?,'Animation'),(?,'ANIMATION'),(?,'Animation')", other, other, harbor)
	exec("INSERT INTO catalog_keywords(key,keyword) VALUES(?,'Unreferenced')", harbor)
	const groups = `[{"action":"show","mediaType":"show","match":"all","rules":[{"field":"keyword","op":"is","value":"  Underwater  "}]}]`
	const tabs = `[{"key":"spoken","filters":{"rules":[{"field":"language","op":"is","value":"fr"}]}}]`
	exec(`INSERT INTO libraries(id,key,name,source,media_type,rules,tabs,visibility_default,created_at,updated_at)
	 VALUES(1234,'fixture','Fixture','custom','show',?,?,'hide',1,1)`, groups, tabs)
	count := func(query string, want int, args ...any) {
		t.Helper()
		var got int
		if err := db.QueryRowContext(ctx, query, args...).Scan(&got); err != nil || got != want {
			t.Fatalf("count = %d, want %d, err=%v", got, want, err)
		}
	}
	const keywordCount = "SELECT COALESCE(SUM(titles),0) FROM network_index_keyword_counts WHERE keyword=?"
	const keywordGenreCount = "SELECT COALESCE(SUM(titles),0) FROM network_index_keyword_genre_counts WHERE keyword='underwater' AND studio=? AND genre='animation'"
	count(keywordGenreCount, 1, "summit channel")
	count(keywordGenreCount, 0, "harbor tv")
	const keywordLinks = "SELECT COUNT(*) FROM network_index_keyword_members WHERE keyword=?"
	const allKeywordLinks = "SELECT COUNT(*) FROM network_index_keyword_links WHERE keyword=?"
	// A bulk INSERT goes through the SQLite statement batch or the
	// PostgreSQL transition-table trigger. The unattached key has no links.
	exec(`INSERT INTO catalog_keywords(key,keyword) SELECT key,'batch' FROM catalog_titles WHERE key IN (?,?)`, harbor, other)
	exec(`INSERT INTO catalog_keywords(key,keyword) VALUES(?,'batch')`, core.ShowKey(99))
	count(allKeywordLinks, 2, "batch")
	count(keywordLinks, 0, "batch")
	exec("DELETE FROM catalog_keywords WHERE keyword='batch'")
	count(allKeywordLinks, 0, "batch")
	count(keywordCount, 1, "underwater")
	count(keywordCount, 0, "unreferenced")
	count(keywordLinks, 0, "unreferenced")
	count(allKeywordLinks, 1, "unreferenced")
	rule := func(field, op, value string) core.Filter {
		return core.Filter{Type: core.TypeShow, LocalOnly: true, MaxContentRating: "TV-Y", ExtraFallback: "hide",
			ExtraRules: []core.LibraryExclusion{{Action: "show", MediaType: "show", Match: "all",
				Rules: []core.CollectionRule{{Field: field, Op: op, Value: []byte(value)}}}}}
	}
	keyword := rule("keyword", "is", `"underwater"`)
	score := rule("rating", "gte", "6")
	language := rule("language", "is", `"fr"`)
	check := func(filter core.Filter, name, alias string, want core.RatingKey) {
		t.Helper()
		proofs, err := c.HomeNetworkPresence(ctx, []core.Filter{filter}, []string{alias})
		if err != nil || proofs[alias] != want {
			t.Fatalf("presence = %v, want %v, err=%v", proofs, want, err)
		}
		titles, err := c.HomeNetworkFacet(ctx, filter, name, 10)
		if err != nil || (want == 0 && len(titles) != 0) || (want != 0 && (len(titles) != 1 || titles[0].Key != want)) {
			t.Fatalf("titles = %v, want %v, err=%v", titles, want, err)
		}
	}
	check(keyword, "Harbor TV", "harbor tv", 0)
	check(score, "Harbor TV", "harbor tv", 0)
	check(language, "Harbor TV", "harbor tv", 0)
	draft := rule("keyword", "is", `"unreferenced"`)
	check(draft, "Harbor TV", "harbor tv", harbor)
	check(draft, "Summit Channel", "summit channel", 0)
	exec("UPDATE catalog_titles SET released_ts=4102444800 WHERE key=?", harbor)
	check(draft, "Harbor TV", "harbor tv", 0)
	exec("UPDATE catalog_titles SET released_ts=100 WHERE key=?", harbor)
	check(draft, "Harbor TV", "harbor tv", harbor)

	exec("UPDATE catalog_titles SET rating=8, language='fr' WHERE key=?", harbor)
	exec("UPDATE catalog_studios SET studio='Harbor TV' WHERE key=?", other)
	check(score, "Harbor TV", "harbor tv", harbor)
	check(language, "Harbor TV", "harbor tv", harbor)
	check(keyword, "Harbor TV", "harbor tv", other)
	savedGenre := keyword
	savedGenre.Genres = []string{"Animation"}
	count(keywordGenreCount, 0, "summit channel")
	count(keywordGenreCount, 1, "harbor tv")
	check(savedGenre, "Harbor TV", "harbor tv", other)
	exec("DELETE FROM catalog_genres WHERE key=? AND genre='ANIMATION'", other)
	count(keywordGenreCount, 1, "harbor tv")
	exec("UPDATE catalog_genres SET genre='Documentary' WHERE key=? AND genre='Animation'", other)
	count(keywordGenreCount, 0, "harbor tv")
	check(savedGenre, "Harbor TV", "harbor tv", 0)
	exec("INSERT INTO catalog_genres(key,genre) VALUES(?,'Animation'),(?,'ANIMATION')", other, other)
	count(keywordGenreCount, 1, "harbor tv")
	check(savedGenre, "Harbor TV", "harbor tv", other)
	exec("DELETE FROM catalog_genres WHERE key=?", other)
	count(keywordGenreCount, 0, "harbor tv")
	check(savedGenre, "Harbor TV", "harbor tv", 0)
	exec("INSERT INTO catalog_genres(key,genre) VALUES(?,'Animation')", other)
	savedScore := keyword
	savedScore.MinRating = 6
	check(savedScore, "Harbor TV", "harbor tv", 0)
	exec("UPDATE catalog_titles SET rating=8 WHERE key=?", other)
	check(savedScore, "Harbor TV", "harbor tv", other)
	exec("UPDATE catalog_titles SET content_rating_rank=4 WHERE key=?", other)
	check(keyword, "Harbor TV", "harbor tv", 0)
	check(savedScore, "Harbor TV", "harbor tv", 0)
	exec("UPDATE catalog_keywords SET keyword='Above Water' WHERE key=? AND keyword='Underwater'", other)
	count(keywordCount, 0, "underwater")
	count(keywordGenreCount, 0, "harbor tv")
	exec("UPDATE libraries SET rules='[]', tabs='' WHERE id=1234")
	count("SELECT COUNT(*) FROM network_index_keywords", 0)
	count("SELECT COUNT(*) FROM network_index_keyword_members", 0)
	count("SELECT COUNT(*) FROM network_index_rule_fields", 0)
	count("SELECT COUNT(*) FROM network_index_rule_facts", 0)
	check(draft, "Harbor TV", "harbor tv", harbor)

	if store.DialectOf(db) == store.SQLite {
		// Raw SQL writes leave the catalogue's optional fold shadow empty.
		// The projections must still agree with the rule compiler.
		exec("INSERT INTO catalog_keywords(key,keyword) VALUES(?,'ÑoÑo-kw'),(?,'ñoño-kw')", harbor, harbor)
		unicodeRule := rule("keyword", "is", `"ñoño-kw"`)
		check(unicodeRule, "Harbor TV", "harbor tv", harbor)
		count(keywordCount, 0, "ñoño-kw")
		count(keywordLinks, 0, "ñoño-kw")
		count(allKeywordLinks, 1, "ñoño-kw")
		const unicodeGroups = `[{"action":"show","mediaType":"show","match":"all","rules":[{"field":"keyword","op":"is","value":"\u00a0ÑOÑO-KW\u00a0"}]}]`
		exec("UPDATE libraries SET rules=? WHERE id=1234", unicodeGroups)
		count(keywordCount, 1, "ñoño-kw")
		count(keywordLinks, 1, "ñoño-kw")
		exec("DELETE FROM catalog_keywords WHERE key=? AND keyword='ÑoÑo-kw'", harbor)
		count(keywordCount, 1, "ñoño-kw")
		check(unicodeRule, "Harbor TV", "harbor tv", harbor)
		exec("UPDATE catalog_keywords SET keyword='Above Water' WHERE key=? AND keyword='ñoño-kw'", harbor)
		count(keywordCount, 0, "ñoño-kw")
		count(allKeywordLinks, 0, "ñoño-kw")
		check(unicodeRule, "Harbor TV", "harbor tv", 0)
	}
}
