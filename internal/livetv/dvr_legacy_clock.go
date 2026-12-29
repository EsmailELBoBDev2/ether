package livetv

import (
	"errors"
	"io"
	"math"
	"time"

	"github.com/braedonsaunders/ether/internal/livetv/dvr"
)

const (
	dvrClockProbeSize = 4096 * tsPacket
	dvrClockProbes    = 24
	dvrClockReadLimit = 64
)

var errUnclearDVRClock = errors.New("could not verify the recording's clock")

type dvrClockPoint struct {
	at, pat, dts, frame int64
	key                 bool
}

type dvrClockScan struct {
	file    io.ReaderAt
	size    int64
	ticks   int64
	reads   int
	delta   int64
	elapsed int64
	spans   []dvr.RecordingSpan
}

// FindDVRClockSpans samples the file, then examines the neighbourhood of a
// jump until a PAT followed by a new picture confirms the join.
func FindDVRClockSpans(file io.ReaderAt, size int64, duration time.Duration) ([]dvr.RecordingSpan, error) {
	if size < 5*tsPacket || size%tsPacket != 0 || duration <= 0 {
		return nil, nil
	}
	s := dvrClockScan{file: file, size: size, ticks: duration.Microseconds() * 90 / 1000}
	count := min(dvrClockProbes, int(1+(size-1)/dvrClockProbeSize))
	var previous dvrClockPoint
	havePoint := false
	for i := range count {
		off := max(0, size-dvrClockProbeSize) * int64(i) / int64(max(1, count-1))
		off -= off % tsPacket
		points, err := s.sample(off)
		if errors.Is(err, errUnclearDVRClock) || err == nil && len(points) == 0 {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		for _, point := range points {
			if !havePoint {
				previous, havePoint = point, true
				continue
			}
			if point.at <= previous.at {
				continue
			}
			if err := s.check(previous, point, previous.at >= off); err != nil {
				if errors.Is(err, errUnclearDVRClock) {
					return nil, nil
				}
				return nil, err
			}
			previous = point
		}
	}
	elapsed := s.elapsed + previous.frame
	if math.Abs(float64(elapsed-s.ticks)) > float64(max(2*90000, s.ticks/50)) {
		return nil, nil
	}
	return s.spans, nil
}

func (s *dvrClockScan) check(a, b dvrClockPoint, adjacent bool) error {
	gap := tsClockDistance(b.dts, a.dts)
	expected := float64(b.at-a.at) * float64(s.ticks) / float64(s.size)
	if float64(gap) >= expected/4-45000 && float64(gap) <= 3*expected+45000 {
		s.elapsed += gap
		return nil
	}
	if !adjacent {
		off := max(0, a.at+(b.at-a.at-dvrClockProbeSize)/2)
		off -= off % tsPacket
		points, err := s.sample(off)
		if err != nil {
			return err
		}
		last := a
		for _, point := range points {
			if point.at <= a.at || point.at >= b.at {
				continue
			}
			if err := s.check(last, point, last.at >= off); err != nil {
				return err
			}
			last = point
		}
		covered := last.at >= off && b.at < off+dvrClockProbeSize
		if last == a && !covered {
			return errUnclearDVRClock
		}
		return s.check(last, b, covered)
	}
	if b.pat <= a.at || !b.key || a.frame == 0 || len(s.spans) == dvrClockReadLimit {
		return errUnclearDVRClock
	}
	s.elapsed += a.frame
	s.delta += tsClockDistance(a.dts+a.frame, b.dts)
	s.spans = append(s.spans, dvr.RecordingSpan{Offset: b.pat, Delta: s.delta})
	return nil
}

func (s *dvrClockScan) sample(off int64) ([]dvrClockPoint, error) {
	if s.reads == dvrClockReadLimit {
		return nil, errUnclearDVRClock
	}
	s.reads++
	data := make([]byte, min(dvrClockProbeSize, s.size-off))
	if _, err := s.file.ReadAt(data, off); err != nil {
		return nil, err
	}
	if !isTS(data) {
		return nil, errUnclearDVRClock
	}
	pmt, video := -1, -1
	var points []dvrClockPoint
	var pat, frame int64
	for at := 0; at+tsPacket <= len(data); at += tsPacket {
		p := data[at : at+tsPacket]
		if p[0] != 0x47 {
			return nil, errUnclearDVRClock
		}
		if p[1]&0x40 == 0 {
			continue
		}
		pid := int(p[1]&0x1f)<<8 | int(p[2])
		payload := tsPayload(p)
		switch {
		case pid == 0 && len(payload) > 0:
			if next := ownedParsePAT(payload); next >= 0 {
				if pmt >= 0 && pmt != next {
					return nil, errUnclearDVRClock
				}
				pmt, pat = next, off+int64(at)
			}
		case pid == pmt && video < 0:
			for next, stream := range ownedParsePMT(payload) {
				if stream.kind == "video" && (video < 0 || int(next) < video) {
					video = int(next)
				}
			}
		case pid == video && len(payload) >= 14 && payload[0] == 0 && payload[1] == 0 && payload[2] == 1 && payload[7]&0x80 != 0:
			dts := readPESTime(payload[9:14])
			if payload[7]>>6 == 3 && len(payload) >= 19 {
				dts = readPESTime(payload[14:19])
			}
			if len(points) > 0 {
				step := tsClockDistance(dts, points[len(points)-1].dts)
				if step > 0 && step <= 18000 {
					frame = step
				}
			}
			points = append(points, dvrClockPoint{at: off + int64(at), pat: pat,
				dts: dts, frame: frame, key: p[3]&0x20 != 0 && p[4] > 0 && p[5]&0x40 != 0})
		}
	}
	return points, nil
}

type dvrTimestampReader struct {
	file  io.ReaderAt
	size  int64
	spans []dvr.RecordingSpan
}

// DVRClockReader shifts only timestamps, keeping every byte range and
// continuity counter in its original place.
func DVRClockReader(file io.ReaderAt, size int64, spans []dvr.RecordingSpan) io.ReaderAt {
	if len(spans) == 0 {
		return file
	}
	return &dvrTimestampReader{file: file, size: size, spans: spans}
}

func (r *dvrTimestampReader) ReadAt(dst []byte, off int64) (int, error) {
	if off < 0 || off >= r.size || len(dst) == 0 || int64(len(dst)) <= r.spans[0].Offset-off {
		return r.file.ReadAt(dst, off)
	}
	start := off - off%tsPacket
	end := off + min(int64(len(dst)), r.size-off)
	end += (tsPacket - end%tsPacket) % tsPacket
	data := dst
	if start != off || end-off != int64(len(dst)) {
		data = make([]byte, end-start)
	}
	n, err := r.file.ReadAt(data, start)
	for i, span := range r.spans {
		from, to := max(0, span.Offset-start), int64(n)
		if i+1 < len(r.spans) {
			to = min(to, r.spans[i+1].Offset-start)
		}
		if from < to {
			shiftTSPackets(data[from:to], span.Delta, nil)
		}
	}
	skip := min(int64(n), off-start)
	wrote := copy(dst, data[skip:n])
	if wrote < len(dst) && err == nil {
		err = io.EOF
	}
	return wrote, err
}
