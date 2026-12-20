package catalog

import "github.com/braedonsaunders/ether/internal/store"

// RuleRatingMigration indexes the browsable titles by the columns a
// collection's content rating rule reads (enforcement rating, then the
// displayed rating's rank), so a rule build reads the titles at the levels
// it accepts instead of every title. On a database with titles it is built
// online after the server listens, on both backends.
const RuleRatingMigration = "catalog_rule_rating"

func init() {
	const on = ` ON catalog_titles(enforcement_rating,content_rating_rank,key) WHERE type IN ('movie','show') AND browsable=1 AND adult=0`
	store.RegisterAfter(RuleRatingMigration, "catalog")
	store.Register(RuleRatingMigration, 1, `CREATE INDEX catalog_titles_rule_rating`+on+`;`)
	store.RegisterSQLiteDeferredIndexes(RuleRatingMigration, []store.SQLiteIndex{
		{Name: "catalog_titles_rule_rating_online", DDL: `CREATE INDEX IF NOT EXISTS catalog_titles_rule_rating_online` + on},
	})
}
