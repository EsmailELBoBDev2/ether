package app

import (
	"os"
	"os/exec"

	"github.com/braedonsaunders/ether/internal/disc"
	"github.com/braedonsaunders/ether/internal/disc/bdj"
	bdjstream "github.com/braedonsaunders/ether/internal/disc/bdj/stream"
	"github.com/braedonsaunders/ether/internal/disc/dvd"
	"github.com/braedonsaunders/ether/internal/disc/hdmv"
)

func (a *App) discFactories() map[disc.DiscFormat]disc.Factory {
	factories := map[disc.DiscFormat]disc.Factory{
		disc.DVD:  dvd.NewEngine,
		disc.HDMV: hdmv.New,
	}
	config := bdj.Config{Bundle: os.Getenv("ETHER_BDJ_BUNDLE")}
	if a.transcoder != nil && config.Available() {
		if ffmpeg, err := exec.LookPath(a.transcoder.FFmpegPath()); err == nil {
			factories[disc.BDJ] = func() disc.Engine {
				return bdjstream.NewEngine(bdj.Factory(config), bdjstream.WithFFmpegPath(ffmpeg))
			}
		}
	}
	return factories
}
