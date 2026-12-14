package plex

import (
	"context"
	"fmt"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/reqmemo"
)

type spokenTrackSpan struct {
	start, end, total time.Duration
	last              bool
}

func (span spokenTrackSpan) trackOffset(bookOffset time.Duration) time.Duration {
	if bookOffset >= span.start && bookOffset < span.end {
		return bookOffset - span.start
	}
	return 0
}

type spokenTrackProgress struct {
	book frontend.RatingKey
	span spokenTrackSpan
}

type spokenBookTracks struct {
	book  *frontend.Title
	spans map[frontend.RatingKey]spokenTrackSpan
}

func (s *Server) spokenBookTrackSpans(ctx context.Context, pr *Request, key frontend.RatingKey) (spokenBookTracks, error) {
	return reqmemo.Do(ctx, fmt.Sprintf("plex:spoken-book:%d:%d", pr.User.ID, key), func() (spokenBookTracks, error) {
		ctx := frontend.WithNoContainerExpand(ctx)
		book, err := s.kindItem(ctx, pr, key)
		if err != nil || !s.isSpokenAlbum(ctx, book) {
			return spokenBookTracks{}, err
		}
		tracks, err := s.kindChildrenForParent(ctx, pr, book)
		if err != nil {
			return spokenBookTracks{}, err
		}
		result := spokenBookTracks{book: book, spans: make(map[frontend.RatingKey]spokenTrackSpan, len(tracks))}
		var cursor time.Duration
		for i, track := range tracks {
			if track.Runtime <= 0 || cursor > time.Duration(1<<63-1)-track.Runtime {
				// With a missing duration there is no reliable offset for the
				// following files. Their own state remains available.
				return spokenBookTracks{book: book}, nil
			}
			start, end := cursor, cursor+track.Runtime
			if track.AudioChapter != nil {
				start, end = track.AudioChapter.Start, track.AudioChapter.End
			}
			result.spans[track.Key] = spokenTrackSpan{start: start, end: end, last: i == len(tracks)-1}
			cursor = end
		}
		for k, span := range result.spans {
			span.total = cursor
			result.spans[k] = span
		}
		return result, nil
	})
}

func (s *Server) spokenPartState(ctx context.Context, pr *Request, t *frontend.Title) (spokenBookTracks, spokenTrackSpan, bool) {
	if pr == nil || pr.User == nil || t == nil || !spokenAudioClass(t.MediaClass) ||
		t.MediaRole != frontend.MediaRolePart && t.MediaRole != frontend.MediaRoleTrack ||
		t.ParentKey == 0 || t.ParentKey == t.Key || !t.Key.IsPluginKey() {
		return spokenBookTracks{}, spokenTrackSpan{}, false
	}
	book, err := s.spokenBookTrackSpans(ctx, pr, t.ParentKey)
	span, ok := book.spans[t.Key]
	return book, span, ok && err == nil && span.total > 0
}

func (s *Server) spokenResumeKey(ctx context.Context, pr *Request, book *frontend.Title, keys []frontend.RatingKey) frontend.RatingKey {
	if len(keys) < 2 || !s.isSpokenAlbum(ctx, book) || s.state() == nil {
		return 0
	}
	tracks, err := s.spokenBookTrackSpans(ctx, pr, book.Key)
	if err != nil || len(tracks.spans) == 0 {
		return 0
	}
	state, err := s.state().Get(ctx, pr.User.ID, book.Key)
	if err != nil || state.ViewOffset <= 0 {
		return 0
	}
	for _, key := range keys {
		if span, ok := tracks.spans[key]; ok && state.ViewOffset >= span.start && state.ViewOffset < span.end {
			return key
		}
	}
	return 0
}
