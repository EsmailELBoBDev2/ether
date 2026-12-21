package core

import (
	"context"
	"time"
)

// Library channels always air a source that passes the ordinary channel limit.
// These types describe the optional step above it: a better source that was
// read and decoded fast enough on this machine shortly before it airs.

// ChannelSourceUpgrade is what a channel's picture pipeline can use beyond the
// ordinary channel source limit. The zero value allows nothing beyond it.
type ChannelSourceUpgrade struct {
	MaxHeight int  // tallest usable source; 0 turns upgrades off
	HDR       bool // the pipeline tone-maps HDR and Dolby Vision sources
}

// Allowed reports whether any upgrade may be tried.
func (u ChannelSourceUpgrade) Allowed() bool { return u.MaxHeight > 0 }

// ChannelDecodeProof is one timed run of the channel's real decoder on the
// opened candidate.
type ChannelDecodeProof struct {
	Format string        // working picture, for example "1920x1080@30/1 nv12"
	Route  string        // decoder used: "cpu" or a hardware backend
	Media  time.Duration // media decoded after warm-up
	Speed  float64       // media time over wall time
	Errors int           // decode errors reported during the run
	At     time.Time     // when the run finished
}

// ChannelUpgradeSource is implemented by playback. A nil implementation, or a
// zero ChannelSourceUpgrade, leaves every channel on its ordinary source.
//
// Live TV calls it in the background, for a later programme or for the one on
// air. The ordinary source stays open and ready, or on air, throughout. Only
// when a programme has no ordinary source and no substitute does a trial run
// without one, behind the channel's usual card. The context is cancelled when
// the trial must give way to playback or runs out of time; no tune waits for it.
type ChannelUpgradeSource interface {
	// ChannelKnownHeight is the tallest source known from local evidence. It
	// never searches or contacts a provider.
	ChannelKnownHeight(ctx context.Context, u *User, key RatingKey, caps ClientCaps, up ChannelSourceUpgrade) (height int, ok bool)

	// PrepareChannelUpgrade opens a source beyond the ordinary limit. It
	// returns ErrNotAvailable when there is none, or when the provider has no
	// spare connection. caps.BroadcastReadyRelease names the ordinary source
	// that is already open, if any. The caller stops the session it returns.
	PrepareChannelUpgrade(ctx context.Context, u *User, key RatingKey, caps ClientCaps, group string, up ChannelSourceUpgrade) (*PlaySession, error)

	// BeginChannelUpgradeSample marks the start of the timed run, after the
	// decoder has warmed up. False ends the trial.
	BeginChannelUpgradeSample(sessionID string) bool

	// ConfirmChannelUpgrade combines the decode run with bytes the provider
	// delivered during it, and binds a pass to the opened file, its delivery
	// path and the decoder. reason explains a refusal, for logs.
	ConfirmChannelUpgrade(ctx context.Context, sessionID string, proof ChannelDecodeProof) (ok bool, reason string)

	// ChannelUpgradeCurrent repeats the check at handoff: the pass is fresh and
	// the file, path, decoder and stall state are unchanged.
	ChannelUpgradeCurrent(sessionID string, proof ChannelDecodeProof) bool

	// ChannelUpgradeStalled withdraws the pass after a stall on air and bars
	// the source for the rest of that programme.
	ChannelUpgradeStalled(sessionID string)
}

// ChannelPictureLimit names what holds a channel's picture where it is.
type ChannelPictureLimit string

const (
	ChannelPictureUnlimited ChannelPictureLimit = "none"       // the full 4K picture
	ChannelPictureProcessor ChannelPictureLimit = "processor"  // the processor encodes and is too slow
	ChannelPictureGraphics  ChannelPictureLimit = "graphics"   // the graphics card or its transfers are too slow
	ChannelPictureUntested  ChannelPictureLimit = "untested"   // 4K has not been measured here yet
	ChannelPictureMemory    ChannelPictureLimit = "memory"     // no room for 4K pictures
	ChannelPictureSource    ChannelPictureLimit = "source"     // no better copy of the programme is ready
	ChannelPictureViewer    ChannelPictureLimit = "viewer"     // every viewer asked for a smaller picture
	ChannelPictureBusy      ChannelPictureLimit = "busy"       // lowered for now to keep playing smoothly
	ChannelPictureNextStart ChannelPictureLimit = "next_start" // 4K is possible once the channel starts again
)

// ChannelPicture is the best picture a running library channel is sending.
// The zero value means that the channel is not running.
type ChannelPicture struct {
	Height int
	// BitrateKbps is measured over the media published in about the last half
	// minute. It is 0 until enough has been published.
	BitrateKbps int
	Limit       ChannelPictureLimit
	Reason      string // one plain English sentence for the owner
}
