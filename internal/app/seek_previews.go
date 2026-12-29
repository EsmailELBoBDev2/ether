package app

import (
	"context"
	"path/filepath"
	"time"

	"github.com/braedonsaunders/ether/internal/transcode"
)

// waitForPreviewCapacity waits until previews may read and decode. The one picture
// somebody points at only waits for a play that is starting: it takes no place among
// the conversions, which a film can keep for hours.
func (a *App) waitForPreviewCapacity(ctx context.Context, pointed bool) (context.Context, func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if !a.playback.PreviewPlaybackBusy() {
			job, release := ctx, func() {}
			if !pointed {
				var err error
				if job, release, err = a.transcoder.AcquireTranscodeSlot(ctx, transcode.SlotBackground); err != nil {
					return nil, nil, err
				}
			}
			if !a.playback.PreviewPlaybackBusy() {
				job, cancel := context.WithCancel(job)
				go func() {
					tick := time.NewTicker(100 * time.Millisecond)
					defer tick.Stop()
					for {
						select {
						case <-job.Done():
							return
						case <-tick.C:
							if a.playback.PreviewPlaybackBusy() {
								cancel()
								return
							}
						}
					}
				}()
				return job, func() { cancel(); release() }, nil
			}
			release()
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (a *App) previewInput(ctx context.Context, input string) (string, func(), error) {
	// The spike source offers an owned local file, not a remote range URL.
	if a.spikeLibrary != nil && filepath.IsAbs(input) {
		return input, func() {}, nil
	}
	return a.playback.PreviewInput(ctx, input)
}
