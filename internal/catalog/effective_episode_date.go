package catalog

// episodeDateSQL resolves dates for the selected episode coordinates. A NULL
// timestamp means unknown. The manual order retains both date presence and
// precision even when the stored Unix timestamp is zero or at midnight.
// The caller supplies aliases t (title), d (release lock) and p (provider air).
func (c *Catalog) episodeDateSQL(provider, rawDate, canonical string) (timestamp, precise string) {
	manual := provider + "='manual'"
	timestamp = `CASE
		WHEN d.key IS NOT NULL THEN CASE
			WHEN ` + manual + ` THEN NULLIF(t.released_ts,-62135596800)
			ELSE NULLIF(t.released_ts,0) END
		WHEN ` + manual + ` THEN CASE WHEN ` + rawDate + `<>'' THEN t.released_ts END
		WHEN ` + canonical + ` THEN COALESCE(NULLIF(p.air_ts,0),NULLIF(t.released_ts,0))
		ELSE ` + c.scheduleDateSQL(rawDate) + ` END`
	precise = `CASE
		WHEN d.key IS NOT NULL THEN 0
		WHEN ` + manual + ` THEN CASE WHEN LENGTH(` + rawDate + `)>10 THEN 1 ELSE 0 END
		WHEN ` + canonical + ` AND COALESCE(NULLIF(p.air_ts,0),t.released_ts)%86400<>0 THEN 1
		ELSE 0 END`
	return timestamp, precise
}

const episodeDateLockJoin = ` LEFT JOIN catalog_title_overrides d ON d.key=t.key AND d.field='releaseDate' `
