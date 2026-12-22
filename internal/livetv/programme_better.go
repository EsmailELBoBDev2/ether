package livetv

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/transcode"
)

const (
	betterCopySearch   = time.Minute             // to find and open the better copy
	betterCopyLead     = 5 * time.Second         // ahead of the channel, to open it at a position
	betterCopyTrial    = 2 * time.Second         // read and decoded first, and not shown
	betterCopySpeed    = 1.3                     // times real time it must manage
	betterCopySame     = 1500 * time.Millisecond // a different cut of the film would jump
	betterCopyLeast    = 5 * time.Minute         // not worth it near the end
	betterCopyMaxDelay = 20 * time.Second        // give up when it cannot catch up
)

// betterCopyDecoder airs the copy a tune could open at once, and moves to the
// title's best copy as soon as that is ready. The best copy is chosen and opened
// as for a movie, in the background, and taken over at the exact next picture.
// If it is ready while the channel's title still shows, the programme starts
// with it. Nothing waits for it, and without it the first copy simply plays on.
type betterCopyDecoder struct {
	p         *scheduleBroadcastPlanner
	channel   Channel
	plan      broadcastPlan
	programme Programme // as aired, with its own item
	info      core.MediaInfo
	first     transcode.Decoder
	stopFirst func()
	releaseID string
	start     time.Duration // source position of picture 0

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu      sync.Mutex
	current transcode.Decoder
	played  int64 // pictures handed to the channel
	better  *openedCopy
	stop    func() // ends the better copy's playback session
	closed  bool
	lastPCM []byte
	fade    pcmFade
}

// openedCopy waits for the channel to reach picture at.
type openedCopy struct {
	decoder   transcode.Decoder
	at        int64
	releaseID string
	info      core.MediaInfo
}

// withBetterCopy lets a programme that opened with the ordinary copy move to a
// better one. It returns the winner unchanged when this airing should not.
func (p *scheduleBroadcastPlanner) withBetterCopy(parent context.Context, c Channel, plan broadcastPlan, winner *programmeSourceResult) (transcode.Decoder, func()) {
	item := winner.candidate.Item
	if winner.best || item.Key == 0 || winner.releaseID == "" || winner.info.Duration <= 0 || winner.info.Estimated || winner.info.DurationEstimated ||
		winner.info.Duration-winner.offset < betterCopyLeast || item.BreakReleaseID != "" { // breaks are cut for one exact file
		return winner.decoder, winner.release
	}
	if _, analysing := winner.decoder.(*breakTapDecoder); analysing {
		return winner.decoder, winner.release
	}
	p.sourceMu.Lock()
	state := p.sourceStateLocked(plan.id)
	failed := state.bestFailed || len(state.excluded[item.Key]) > 0
	p.sourceMu.Unlock()
	if failed {
		return winner.decoder, winner.release // something already went wrong in this airing
	}
	ctx, cancel := context.WithCancel(parent)
	d := &betterCopyDecoder{p: p, channel: c, plan: plan, programme: winner.candidate, info: winner.info, first: winner.decoder, current: winner.decoder,
		stopFirst: sync.OnceFunc(winner.release), releaseID: winner.releaseID, start: winner.offset, ctx: ctx, cancel: cancel}
	d.wg.Go(d.find)
	return d, d.stopFirst
}

func (d *betterCopyDecoder) frames(media time.Duration) int64 {
	return int64(media) * int64(d.p.format.FPSNum) / (int64(d.p.format.FPSDen) * int64(time.Second))
}

func (d *betterCopyDecoder) media(frames int64) time.Duration {
	return time.Duration(frames * int64(d.p.format.FPSDen) * int64(time.Second) / int64(d.p.format.FPSNum))
}

func (d *betterCopyDecoder) position() int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.played
}

func (d *betterCopyDecoder) find() {
	log := d.p.broadcastLogger().With("programme", d.programme.ID)
	began := time.Now()
	copied, stop, err := d.open()
	if err != nil {
		if d.ctx.Err() == nil {
			log.Info("library channel stays on the ordinary copy", "reason", err)
		}
		return
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		copied.decoder.Close()
		stop()
		return
	}
	d.better, d.stop = copied, stop
	d.mu.Unlock()
	attrs := []any{"release", copied.releaseID, "after", time.Since(began).Round(time.Millisecond), "bitrate_kbps", copied.info.BitrateKbps}
	if v := copied.info.Video(); v != nil {
		attrs = append(attrs, "height", v.Height)
	}
	log.Info("library channel opened the best copy", attrs...)
}

// open finds the best copy and opens it a little ahead of the channel.
func (d *betterCopyDecoder) open() (_ *openedCopy, _ func(), err error) {
	ctx, cancel := context.WithTimeout(d.ctx, betterCopySearch)
	defer cancel()
	playback := d.p.s.o.Playback
	key := d.programme.Item.Key
	caps := d.p.preloadCaps()
	caps.ClientID = "channel-input/" + d.plan.id + "/" + strconv.FormatUint(uint64(key), 10) + "/best"
	group := "broadcast-" + d.channel.ID
	if d.channel.Personal != nil {
		group += "-viewer-" + strconv.FormatInt(d.p.user.ID, 10)
	}
	grouped, ok := playback.(core.ChannelPreparer)
	if !ok {
		return nil, nil, core.ErrNotAvailable
	}
	if ready, ok := playback.(interface {
		ChannelReadyRelease(context.Context, *core.User, core.RatingKey, core.ClientCaps) (string, bool)
	}); ok {
		// A copy already known to be ready needs no search.
		if id, ok := ready.ChannelReadyRelease(ctx, &d.p.user, key, caps); ok {
			caps.BroadcastReadyRelease = id
		}
	}
	ps, err := grouped.PrepareChannel(ctx, &d.p.user, key, caps, group)
	if err != nil {
		return nil, nil, err
	}
	stop := sync.OnceFunc(func() { playback.Stop(ps.ID) })
	defer func() {
		if err != nil {
			stop()
		}
	}()
	info := ps.Info
	if info.Estimated || info.DurationEstimated {
		if latest, ok := playback.Session(ps.ID); ok {
			info = latest.Info
		}
	}
	switch {
	case ps.SourceReleaseID() == d.releaseID:
		return nil, nil, errors.New("it is the best copy")
	case info.Estimated || info.DurationEstimated || (info.Duration-d.info.Duration).Abs() > betterCopySame:
		return nil, nil, fmt.Errorf("the best copy runs %s, not %s", info.Duration.Round(time.Second), d.info.Duration.Round(time.Second))
	}
	// Before the programme airs, take over at its next picture; on air, a little
	// ahead of where the channel is now.
	at := d.position()
	onAir := at > 1
	if onAir {
		at += d.frames(betterCopyLead)
	}
	input, trim, seeked := playback.InputURL(ps.ID), d.start+d.media(at), false
	if index, ok := playback.(interface {
		IndexedInput(context.Context, string, time.Duration) (string, time.Duration, bool)
	}); ok {
		if url, rest, ready := index.IndexedInput(ctx, input, trim); ready {
			input, trim, seeked = url, rest, true
		}
	}
	decoder, first, err := d.p.startProgrammeDecoder(ctx, d.ctx, transcode.DecoderRequest{SessionID: caps.ClientID, InputURL: input, Offset: trim, Seeked: seeked, Format: d.p.format,
		AudioIndex: d.p.s.programmeAudioTrack(ctx, &d.p.user, info, key), InputVideo: info.Video()})
	if err != nil {
		return nil, nil, err
	}
	primed := &primedProgrammeDecoder{Decoder: decoder, first: &first}
	if onAir {
		// Never trade a picture that plays for one that cannot keep up.
		began, trial := time.Now(), d.frames(betterCopyTrial)
		for range trial {
			frame, err := primed.Next(ctx)
			if err != nil {
				primed.Close()
				return nil, nil, err
			}
			frame.ReleaseVideo()
		}
		if speed := betterCopyTrial.Seconds() / time.Since(began).Seconds(); speed < betterCopySpeed {
			primed.Close()
			return nil, nil, fmt.Errorf("the best copy runs at only %.1fx here", speed)
		}
		at += trial
	}
	// Catch up here, never on the channel's clock.
	for late := time.Now().Add(betterCopyMaxDelay); at < d.position(); at++ {
		frame, err := primed.Next(ctx)
		if err == nil && time.Now().After(late) {
			frame.ReleaseVideo()
			err = errors.New("the best copy could not catch up with the channel")
		}
		if err != nil {
			primed.Close()
			return nil, nil, err
		}
		frame.ReleaseVideo()
	}
	return &openedCopy{decoder: primed, at: at, releaseID: ps.SourceReleaseID(), info: info}, stop, nil
}

func (d *betterCopyDecoder) Next(ctx context.Context) (transcode.RawFrame, error) {
	d.mu.Lock()
	better := d.better
	if better != nil && d.played >= better.at && !d.closed {
		d.better = nil
	} else {
		better = nil
	}
	current := d.current
	late := int64(0)
	if better != nil {
		late = d.played - better.at
	}
	d.mu.Unlock()
	if better != nil {
		// At most the pictures played while it was being installed.
		for ; late > 0; late-- {
			frame, err := better.decoder.Next(ctx)
			if err != nil {
				better.decoder.Close()
				better = nil
				break
			}
			frame.ReleaseVideo()
		}
	}
	if better != nil {
		current = d.change(better)
	}
	frame, err := current.Next(ctx)
	if err != nil {
		return frame, err
	}
	d.mu.Lock()
	d.played++
	if len(d.fade.from) > 0 {
		d.fade.apply(frame.PCM, d.p.format.Channels)
	}
	d.lastPCM = frame.PCM
	d.mu.Unlock()
	return frame, nil
}

func (d *betterCopyDecoder) change(better *openedCopy) transcode.Decoder {
	d.mu.Lock()
	if d.closed {
		current := d.current
		d.mu.Unlock()
		better.decoder.Close()
		return current
	}
	d.current = better.decoder
	if d.played > 0 {
		d.fade.start(d.lastPCM, d.p.format)
	}
	at := d.start + d.media(d.played)
	d.wg.Go(func() {
		d.first.Close()
		d.stopFirst()
	})
	d.mu.Unlock()
	// A failure from now on is this copy's: exclude it, and recover with the
	// ordinary one.
	d.p.sourceMu.Lock()
	if state := d.p.sourceStateLocked(d.plan.id); state.release == d.releaseID {
		state.release = better.releaseID
	}
	d.p.sourceMu.Unlock()
	d.p.broadcastLogger().Info("library channel changed to the best copy", "programme", d.programme.ID, "release", better.releaseID, "position", at.Round(time.Millisecond))
	return better.decoder
}

func (d *betterCopyDecoder) Close() error {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
	d.cancel()
	d.wg.Wait()
	d.mu.Lock()
	current, better, stop := d.current, d.better, d.stop
	d.better = nil
	d.mu.Unlock()
	err := current.Close()
	if better != nil {
		better.decoder.Close()
	}
	if stop != nil {
		stop()
	}
	return err
}

func (d *betterCopyDecoder) Diagnostics() string {
	d.mu.Lock()
	current := d.current
	d.mu.Unlock()
	if source, ok := current.(interface{ Diagnostics() string }); ok {
		return source.Diagnostics()
	}
	return ""
}
