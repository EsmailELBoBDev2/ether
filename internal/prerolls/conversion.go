package prerolls

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

func (s *Service) attach(ctx context.Context, previous Preroll, source, path, generation string) (Preroll, error) {
	for {
		p, err := scanPreroll(s.db.QueryRowContext(ctx, `UPDATE prerolls SET video_state=?,video_problem='',video_source=?,source_path=?,
			video_owner=?,video_generation=?,duration_ms=0,width=0,height=0,bitrate_kbps=0,size_bytes=0,updated_at=?
			WHERE seq=? AND video_generation=? RETURNING `+prerollCols,
			StateProcessing, source, path, s.owner, generation, s.now().UnixNano(), previous.seq, previous.generation))
		if errors.Is(err, sql.ErrNoRows) {
			previous, err = s.bySeq(ctx, previous.seq)
			if err == nil {
				continue
			}
		}
		if err != nil {
			return Preroll{}, err
		}
		s.invalidate()
		s.signal()
		if previous.owner == s.owner || previous.owner == "" {
			s.discard(previous)
		}
		if counts, err := s.plays30d(ctx); err == nil {
			p.Plays30d = counts[p.seq]
		}
		return p, nil
	}
}

func (s *Service) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run drains durable work at startup and after each attachment. A delayed
// retry keeps transient failures resumable without spinning on a bad write.
func (s *Service) Run(ctx context.Context) {
	if s.conv == nil {
		return
	}
	for ctx.Err() == nil {
		if err := s.drain(ctx); err != nil && ctx.Err() == nil {
			s.log.Warn("pre-roll conversion queue", "err", err)
			timer := time.NewTimer(5 * time.Second)
			select {
			case <-ctx.Done():
			case <-timer.C:
			}
			timer.Stop()
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		}
	}
}

func (s *Service) drain(ctx context.Context) error {
	var firstErr error
	for _, owner := range []string{s.owner, ""} {
		var seq int64
		for ctx.Err() == nil {
			p, err := scanPreroll(s.db.QueryRowContext(ctx, `SELECT `+prerollCols+` FROM prerolls
				WHERE video_state=? AND video_owner=? AND seq>? ORDER BY seq LIMIT 1`,
				StateProcessing, owner, seq))
			if errors.Is(err, sql.ErrNoRows) {
				break
			}
			if err != nil {
				return err
			}
			seq = p.seq
			if owner == "" {
				p, err = s.adoptLegacy(ctx, p)
				if err != nil {
					return err
				}
				if p.generation == "" {
					continue
				}
			}
			if err := s.process(ctx, p); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// Older path attachments had no owner. A node may adopt a readable path;
// an older upload can only be adopted from its original local directory.
func (s *Service) adoptLegacy(ctx context.Context, p Preroll) (Preroll, error) {
	source, err := filepath.EvalSymlinks(p.sourcePath)
	if err != nil {
		return Preroll{}, nil
	}
	source, err = filepath.Abs(source)
	if err != nil || !fileExists(source) || (p.Video.Source == SourceUpload && filepath.Dir(source) != s.dir) {
		return Preroll{}, nil
	}
	generation := newPublicID()
	err = s.db.QueryRowContext(ctx, `UPDATE prerolls SET video_owner=?,video_generation=?,source_path=?
		WHERE seq=? AND video_state=? AND video_owner='' AND video_generation='' AND source_path=?
		RETURNING video_generation`, s.owner, generation, source, p.seq, StateProcessing, p.sourcePath).Scan(&p.generation)
	if errors.Is(err, sql.ErrNoRows) {
		return Preroll{}, nil
	}
	p.owner, p.sourcePath = s.owner, source
	return p, err
}

// SQLite is local to a process. PostgreSQL needs a session lock that
// survives across conversion and is released automatically on disconnect.
var localConversions sync.Map

var errConversionClaimed = errors.New("pre-roll conversion already claimed")

func (s *Service) process(ctx context.Context, p Preroll) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.owner != s.owner || p.generation == "" {
		return nil
	}
	key := "preroll-conversion:" + p.generation
	if _, held := localConversions.LoadOrStore(key, struct{}{}); held {
		return errConversionClaimed
	}
	defer localConversions.Delete(key)
	unlock, acquired, err := store.TrySessionLock(ctx, s.db, key)
	if err != nil {
		return err
	}
	if !acquired {
		return errConversionClaimed
	}
	if unlock != nil {
		defer unlock()
	}
	current, err := s.bySeq(ctx, p.seq)
	switch {
	case errors.Is(err, ErrNotFound):
		s.discard(p)
		return nil
	case err != nil:
		return err
	case current.generation != p.generation:
		s.discard(p)
		return nil
	case current.owner != s.owner || current.Video.State != StateProcessing:
		return nil
	}

	var v videoUpdate
	output := s.artifact(p, ".mp4")
	if fileExists(output) {
		v = s.outputMetadata(ctx, output)
	}
	if v.state != StateReady && ctx.Err() == nil {
		_ = os.Remove(output)
		v = s.convert(ctx, p)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	path := p.sourcePath
	if p.Video.Source == SourceUpload {
		path = ""
	}
	result, err := s.db.ExecContext(ctx, `UPDATE prerolls SET video_state=?,video_problem=?,source_path=?,
		duration_ms=?,width=?,height=?,bitrate_kbps=?,size_bytes=?,updated_at=?
		WHERE seq=? AND video_owner=? AND video_generation=? AND video_state=?`,
		v.state, v.problem, path, v.durationMs, v.width, v.height, v.bitrate, v.size, s.now().UnixNano(),
		p.seq, s.owner, p.generation, StateProcessing)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		current, err := s.bySeq(ctx, p.seq)
		if errors.Is(err, ErrNotFound) || (err == nil && current.generation != p.generation) {
			s.discard(p)
			return nil
		}
		return err
	}
	s.invalidate()
	s.removeUpload(p)
	s.log.Info("pre-roll video", "preroll", p.ID, "state", v.state, "problem", v.problem)
	return nil
}

func (s *Service) artifact(p Preroll, ext string) string {
	if p.generation != "" {
		ext = "." + p.generation + ext
	}
	return s.path(p.seq, ext)
}

func (s *Service) removeUpload(p Preroll) {
	if p.Video.Source == SourceUpload && filepath.Dir(p.sourcePath) == s.dir {
		_ = os.Remove(p.sourcePath)
	}
}

func (s *Service) discard(p Preroll) {
	for _, ext := range []string{".mp4", ".jpg", ".part.mp4", ".part.jpg"} {
		_ = os.Remove(s.artifact(p, ext))
	}
	s.removeUpload(p)
}
