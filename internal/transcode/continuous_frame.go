package transcode

import (
	"bytes"
	"sync"
	"sync/atomic"
)

type rawVideoPool struct {
	size int
	free sync.Pool
}

type rawVideoBuffer struct {
	pool *rawVideoPool
	refs atomic.Int32
	data []byte
}

func (p *rawVideoPool) get() *rawVideoBuffer {
	b, _ := p.free.Get().(*rawVideoBuffer)
	if b == nil {
		b = &rawVideoBuffer{pool: p, data: make([]byte, p.size)}
	}
	b.refs.Store(1)
	return b
}

// RetainVideo returns another owned reference to this frame's picture.
// Audio and metadata are still shared. Release each owned reference once.
func (f RawFrame) RetainVideo() RawFrame {
	if f.videoBuffer != nil {
		f.videoBuffer.refs.Add(1)
	}
	return f
}

// ReleaseVideo gives up ownership of the picture and clears Video. It is safe
// on ordinary frames, which have no pooled storage.
func (f *RawFrame) ReleaseVideo() {
	b := f.videoBuffer
	f.Video, f.videoBuffer = nil, nil
	if b != nil && b.refs.Add(-1) == 0 {
		b.pool.free.Put(b)
	}
}

// SetVideoFrom replaces the picture with its own reference to src's picture.
func (f *RawFrame) SetVideoFrom(src RawFrame) {
	src = src.RetainVideo()
	f.ReleaseVideo()
	f.Video, f.videoBuffer = src.Video, src.videoBuffer
}

// MakeVideoWritable detaches a picture that may still be shared. With force,
// it also copies ordinary frames, whose sharing is tracked by the caller.
func (f *RawFrame) MakeVideoWritable(force bool) {
	if force || f.videoBuffer != nil && f.videoBuffer.refs.Load() > 1 {
		video := bytes.Clone(f.Video)
		f.ReleaseVideo()
		f.Video = video
	}
}
