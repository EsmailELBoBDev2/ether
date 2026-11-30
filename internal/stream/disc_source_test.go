package stream

import (
	"bytes"
	"context"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/disc"
	"github.com/braedonsaunders/ether/internal/iso/isotest"
)

func TestDiscSourceDVDCellAcrossVOBs(t *testing.T) {
	first := randBytes(100, 128*2048)
	second := randBytes(101, 128*2048)
	ifo := []byte("DVDVIDEO-VMG")
	image := isotest.Build("DVD", []isotest.File{
		{Path: "VIDEO_TS/VIDEO_TS.IFO", Data: ifo},
		{Path: "VIDEO_TS/VTS_01_1.VOB", Data: first},
		{Path: "VIDEO_TS/VTS_01_2.VOB", Data: second},
	})
	f := newFakeFetcher()
	doc := post(t, f, 60_000, postFile{name: "dvd.iso", data: image})
	e := newTestEngine(t, f, nil, Options{})
	src := openSource(t, e, "dvd", doc)
	mediaSource, ok := src.(core.DiscMediaSource)
	if !ok {
		t.Fatal("normal playback source did not retain its disc")
	}
	start, cancel := context.WithCancel(t.Context())
	media, err := mediaSource.OpenDisc(start, t.Context())
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	defer media.Close()
	if got := src.(*source).DiscMenus().Engine("topMenu"); got != disc.DVD {
		t.Fatalf("engine = %s", got)
	}
	if err := src.Close(); err != nil {
		t.Fatal(err)
	}
	member, err := media.Open(t.Context(), "video_ts/video_ts.ifo")
	if err != nil {
		t.Fatal(err)
	}
	defer member.Close()
	read := make([]byte, len(ifo))
	if _, err := member.ReadAt(read, 0); err != nil || !bytes.Equal(read, ifo) {
		t.Fatalf("IFO bytes: %q, %v", read, err)
	}
	cell, err := media.Select(t.Context(), disc.PlaybackTarget{
		DVD: &disc.DVDTarget{VTS: 1, FirstSector: 127, LastSector: 128},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cell.Close()
	want := append(bytes.Clone(first[len(first)-2048:]), second[:2048]...)
	if actual := readAll(t, cell, 2048); !bytes.Equal(actual, want) {
		t.Fatal("cell consists of the wrong VOB sectors")
	}
}
