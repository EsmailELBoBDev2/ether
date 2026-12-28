package stats

import (
	"fmt"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/pluginitems"
)

const activityMediaColumns = `COALESCE(i.level,parent.level,''),COALESCE(k.decl,''),COALESCE(app.name,'')`

// Join only the selected plays. Stored part keys share the item sequence
// space, while synthetic chapters and parts encode the parent sequence.
var activityMediaJoins = func() string {
	chapter, _ := core.PluginChapterKey(core.PluginKey(1), 0)
	part, _ := core.PluginPartKey(core.PluginKey(1), 0)
	chapterBase := int64(chapter) - core.PluginPartStride
	partBase := int64(part) - core.PluginPartStride
	const span = core.PluginPartMaxSeq * core.PluginPartStride
	const end = core.PluginKeyOffset + core.PluginKeyMaxSeq
	return fmt.Sprintf(`
		LEFT JOIN plugin_items i ON i.seq=CASE
			WHEN p.rating_key > %[1]d AND p.rating_key < %[2]d THEN p.rating_key-%[1]d
			WHEN p.rating_key >= %[3]d AND p.rating_key < %[4]d THEN (p.rating_key-%[5]d)/%[6]d
			WHEN p.rating_key >= %[7]d AND p.rating_key < %[8]d THEN (p.rating_key-%[9]d)/%[6]d
		END
		LEFT JOIN plugin_item_parts part ON i.seq IS NULL
			AND p.rating_key > %[1]d AND p.rating_key < %[2]d AND part.seq=p.rating_key-%[1]d
		LEFT JOIN plugin_items parent ON parent.item_ref=part.item_ref
		LEFT JOIN plugin_kinds k ON k.plugin_id=COALESCE(i.plugin_id,parent.plugin_id)
			AND k.kind_key=COALESCE(i.kind_key,parent.kind_key)
		LEFT JOIN plugins_installed app ON substr(p.client_protocol,1,7)='plugin:'
			AND app.id=substr(p.client_protocol,8)`, core.PluginKeyOffset, end,
		chapter, chapterBase+span, chapterBase, core.PluginPartStride, part, partBase+span, partBase)
}()

func (p *Play) setActivityMedia(level, decl string) {
	p.PluginItem = core.RatingKey(p.Key).IsPluginKey()
	p.MediaClass = pluginitems.ActivityMediaClass(level, decl)
}
