package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/kindstream"
	"github.com/braedonsaunders/ether/internal/livetv"
	"github.com/braedonsaunders/ether/internal/livetv/dvr"
)

const (
	recordingClockProbe  = "?clock=auto"
	recordingClockHeader = "X-Ether-Recording-Clock"
)

var recordingClockSlots = make(chan struct{}, 2)

func recordingClockVersion(info os.FileInfo) string {
	return fmt.Sprintf("%d-%d", info.Size(), info.ModTime().UnixNano())
}

func knownRecordingClock(rec dvr.Recording, info os.FileInfo) *dvr.RecordingClock {
	if c := rec.ClockRepair; rec.Gaps > 0 && c != nil && c.Size == info.Size() && c.MTime == info.ModTime().UnixNano() {
		return c
	}
	return nil
}

func (l *dvrLibrary) playbackClock(ctx context.Context, rec dvr.Recording, info os.FileInfo) *dvr.RecordingClock {
	if rec.Gaps == 0 || rec.DurationMS <= 0 {
		return nil
	}
	if known := knownRecordingClock(rec, info); known != nil {
		return known
	}
	result := l.clocks.DoChan(rec.ID+"/"+recordingClockVersion(info), func() (any, error) {
		recordingClockSlots <- struct{}{}
		defer func() { <-recordingClockSlots }()
		file, current, err := openDVRPlaybackFile(l.a.liveTVDVRSettings().Dir, rec.Path)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		if !os.SameFile(info, current) || recordingClockVersion(info) != recordingClockVersion(current) {
			return nil, nil
		}
		spans, err := livetv.FindDVRClockSpans(file, info.Size(), time.Duration(rec.DurationMS)*time.Millisecond)
		if err != nil {
			return nil, err
		}
		if current, err = file.Stat(); err != nil || recordingClockVersion(info) != recordingClockVersion(current) {
			return nil, err
		}
		clock := &dvr.RecordingClock{Size: info.Size(), MTime: info.ModTime().UnixNano(), Spans: spans}
		write, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		return clock, l.store.SaveRecordingClock(write, rec, *clock)
	})
	select {
	case answer := <-result:
		if clock, ok := answer.Val.(*dvr.RecordingClock); answer.Err == nil && ok {
			return clock
		}
	case <-ctx.Done():
	}
	return nil
}

type dvrClockByteSource struct {
	kindstream.ByteSource
	repaired    io.ReaderAt
	resumeLimit time.Duration
}

func (s *dvrClockByteSource) ReadAt(p []byte, off int64) (int, error) {
	return s.repaired.ReadAt(p, off)
}

func (s *dvrClockByteSource) ReadAtContext(ctx context.Context, p []byte, off int64) (int, error) {
	if reader, ok := s.repaired.(core.ContextReaderAt); ok {
		return reader.ReadAtContext(ctx, p, off)
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return s.ReadAt(p, off)
}

func (s *dvrClockByteSource) PlaybackPositionLimit() time.Duration { return s.resumeLimit }

func (l *dvrLibrary) wrapLocalRecording(ctx context.Context, source core.PlayableSource, file kindstream.ByteSource, info os.FileInfo) kindstream.ByteSource {
	id, probe := strings.CutSuffix(source.URL, recordingClockProbe)
	if !probe {
		return file
	}
	read, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	rec, err := l.store.Recording(read, id)
	if err != nil || rec.Path != source.Path || rec.Status != dvr.JobCompleted && rec.Status != dvr.JobPartial {
		return file
	}
	if clock := l.playbackClock(read, rec, info); clock != nil && len(clock.Spans) != 0 {
		return &dvrClockByteSource{ByteSource: file, repaired: livetv.DVRClockReader(file, info.Size(), clock.Spans),
			resumeLimit: time.Duration(rec.DurationMS) * time.Millisecond}
	}
	return file
}
