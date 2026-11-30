package transcode

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"
)

// Remux before segmenting so FFmpeg's H.264 parser derives fresh key flags
// from the filtered bitstream. Filtering on the HLS output leaves the input
// recovery-point key flags intact, allowing cuts on non-IDR pictures.
func (m *Manager) startArchiveRun(ctx context.Context, spec runSpec, dir string, stdout, stderr *lineWriter) (Process, []string, error) {
	relay, err := newRawSocket()
	if err != nil {
		return nil, nil, err
	}
	stopAccept := context.AfterFunc(ctx, relay.close)
	defer stopAccept()

	args := []string{"-hide_banner", "-nostdin", "-loglevel", "warning", "-nostats", "-y", "-progress", "pipe:1",
		"-protocol_whitelist", "tcp", "-f", "mpegts", "-i", relay.url(),
		"-map", "0:v:0", "-map", "0:a:0?", "-c", "copy",
		"-hls_segment_options", "pes_payload_size=0"}
	args = append(args, hlsMuxArgs(spec)...)
	muxer, err := m.runner.Start(Command{Path: m.ffmpeg, Args: args, Dir: dir, Stdout: stdout, Stderr: stderr, Background: true})
	if err != nil {
		relay.close()
		if muxer != nil {
			muxer.Stop()
		}
		return nil, args, fmt.Errorf("start archive segmenter: %w", err)
	}

	// Bound startup even if a replacement runner never reads its input.
	_ = relay.ln.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second))
	conn, err := relay.accept()
	if err != nil {
		relay.close()
		muxer.Stop()
		return nil, args, err
	}
	// Removing the SEI NALs also removes buffering-period messages that
	// some providers place before the SPS they reference.
	producerArgs := append(buildCodecArgs(spec),
		"-bsf:v", "h264_mp4toannexb,filter_units=remove_types=6",
		"-muxdelay", "0", "-f", "mpegts", "pipe:1")
	producer, err := m.runner.Start(Command{Path: m.ffmpeg, Args: producerArgs, Dir: dir, Stdout: conn,
		Stderr: &lineWriter{fn: stderr.fn}, Background: true})
	if err != nil {
		relay.close()
		muxer.Stop()
		if producer != nil {
			producer.Stop()
		}
		return nil, producerArgs, fmt.Errorf("start archive remuxer: %w", err)
	}
	p := &archiveProcess{Process: muxer, done: make(chan struct{})}
	go func() {
		defer close(p.done)
		select {
		case <-producer.Done():
			relay.close()
			<-muxer.Done()
		case <-muxer.Done():
			relay.close()
			producer.Stop()
		}
		p.err = errors.Join(producer.Err(), muxer.Err())
	}()
	return p, producerArgs, nil
}

type archiveProcess struct {
	Process
	done chan struct{}
	err  error
}

func (p *archiveProcess) Done() <-chan struct{} { return p.done }
func (p *archiveProcess) Stop()                 { p.Process.Stop(); <-p.done }
func (p *archiveProcess) Err() error            { <-p.done; return p.err }
