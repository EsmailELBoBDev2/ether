package stream

import (
	"testing"

	"github.com/braedonsaunders/ether/internal/nzb"
)

func TestThroughNumberedArchive(t *testing.T) {
	doc := nzb.NZB{Meta: map[string][]string{nzb.MetaEpisode: {"2:5:70,through"}}}
	h, ok := doc.EpisodeHint()
	if !ok || memberMatchesHint(h, "05. Начало.mkv") || !memberMatchesHint(h, "70. Конец.mkv") || !memberMatchesHint(h, "S02E05.mkv") {
		t.Fatalf("wrong episode in archive for %v", h)
	}
}
