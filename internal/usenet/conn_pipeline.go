package usenet

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"time"

	"github.com/braedonsaunders/ether/internal/yenc"
)

// errPipelineUnanswered identifies a command stranded behind an earlier failed
// response. It has not consumed its own article retry budget.
var errPipelineUnanswered = errors.New("nntp: pipeline reply not reached")

func (c *Conn) bodyPipelineStarted(ctx context.Context, ids []string, opt *yenc.DecodeOptions, progress func(yenc.Header, []byte), started func(), deliver func(int, *yenc.Part, error)) {
	fail := func(from int, err error) {
		for i := from; i < len(ids); i++ {
			replyErr := err
			if i > from {
				replyErr = fmt.Errorf("%w: %w", errPipelineUnanswered, err)
			}
			deliver(i, nil, replyErr)
		}
	}
	if len(ids) == 0 {
		return
	}
	if len(ids) > 16 || c.inBody {
		fail(0, errors.New("nntp: invalid BODY pipeline window"))
		return
	}
	normalized := make([]string, len(ids))
	for i, id := range ids {
		var err error
		normalized[i], err = normalizeMessageID(id)
		if err != nil {
			fail(0, err)
			return
		}
	}
	end, err := c.begin(ctx, c.commandTimeout)
	if err != nil {
		fail(0, err)
		return
	}
	c.bodyStarted = false
	start := time.Now()
	for _, id := range normalized {
		if c.onCommand != nil && (c.traceEnabled == nil || c.traceEnabled()) {
			c.onCommand("BODY " + id)
		}
		if _, err = c.w.WriteString("BODY " + id + "\r\n"); err != nil {
			break
		}
	}
	if err == nil {
		err = c.w.Flush()
	}
	if err = end(err); err != nil {
		c.broken = true
		fail(0, err)
		return
	}
	if started != nil {
		started()
	}
	for i := range ids {
		var accepted atomic.Bool
		end, err = c.beginInterrupt(ctx, c.commandTimeout, func() bool {
			return accepted.Load() && context.Cause(ctx) != errPrefetchYield
		})
		if err != nil {
			c.broken = true
			fail(i, err)
			return
		}
		c.bodyStarted = false
		c.firstBody, c.firstBodyMeasured = 0, false
		code, msg, err := c.readBodyStatus()
		c.lastRTT = time.Since(start)
		if err != nil {
			c.broken = true
			fail(i, end(err))
			return
		}
		if code != 222 {
			err = end(&ProtocolError{Cmd: "BODY", Code: code, Msg: msg})
			// Unknown successful responses may have a multiline payload: never infer
			// framing. 400 explicitly announces connection closure.
			if code == 400 || code < 400 {
				c.broken = true
				fail(i, err)
				return
			}
			deliver(i, nil, err)
			continue
		}
		c.bodyStarted = true
		accepted.Store(true)
		c.bodyInput.ctx, c.bodyInput.remaining = ctx, cancelledBodyDrainBytes
		c.inBody = true
		br := &BodyReader{c: c, end: end}
		if len(ids) == 1 {
			// Time to the first body byte, without consuming it; a stall
			// later in the body belongs to the transfer. Peek takes bufio's
			// read error, so it fails the body here as the decoder would.
			if _, err := c.r.Peek(1); err != nil {
				if err == io.EOF {
					err = io.ErrUnexpectedEOF
				}
				br.finish(err)
				c.bodyInput.ctx = nil
				fail(i, br.ioErr)
				return
			}
			c.firstBody, c.firstBodyMeasured = time.Since(start), true
		}
		var part *yenc.Part
		var derr error
		if progress == nil {
			part, derr = decodeBody(br, opt)
		} else {
			part, derr = decodeProgressiveBody(br, opt, msg, normalized[i], progress)
		}
		cerr := br.Close()
		c.bodyInput.ctx = nil
		if br.ioErr != nil {
			fail(i, br.ioErr)
			return
		}
		if cerr != nil {
			fail(i, cerr)
			return
		}
		if derr != nil {
			deliver(i, part, fmt.Errorf("%w: %s: %w", ErrCorrupt, ids[i], derr))
		} else {
			deliver(i, part, nil)
		}
	}
}

// Only a matching BODY echo may publish a prefix. A provider that cannot
// identify the reply still takes the ordinary checked decoder path.
func decodeProgressiveBody(br *BodyReader, opt *yenc.DecodeOptions, msg, id string, progress func(yenc.Header, []byte)) (*yenc.Part, error) {
	_, msgID, _ := strings.Cut(msg, "<")
	echo, _, closed := strings.Cut(msgID, ">")
	if opt == nil || !closed || echo != id[1:len(id)-1] {
		return decodeBody(br, opt)
	}
	reported := false
	part, err := yenc.DecodeLines(yenc.ProgressLines(br, opt.MaxSize, func(h yenc.Header, data []byte) {
		reported = true
		progress(h, data)
	}), opt)
	if !reported {
		return part, err
	}
	if err != nil {
		return nil, err
	}
	if !checkedArticleCRC(part) {
		return nil, errors.New("reported article prefix has no checked CRC")
	}
	return part, nil
}

const cancelledBodyDrainBytes = 1 << 20

var errBodyDrainLimit = errors.New("nntp: cancelled BODY exceeds drain limit")

// bodyDrainReader limits actual BODY bytes still to be read after cancellation.
// Bytes already in bufio are free to consume, and no announced article size is
// trusted. The command still owns its socket until the terminator or failure.
type bodyDrainReader struct {
	io.Reader
	ctx       context.Context
	remaining int
}

func (r *bodyDrainReader) Read(p []byte) (int, error) {
	if r.ctx != nil && r.ctx.Err() != nil {
		if r.remaining == 0 {
			return 0, errBodyDrainLimit
		}
		p = p[:min(len(p), r.remaining)]
	}
	n, err := r.Reader.Read(p)
	if r.ctx != nil && r.ctx.Err() != nil {
		r.remaining = max(0, r.remaining-n)
	}
	return n, err
}

func minDeadline(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
