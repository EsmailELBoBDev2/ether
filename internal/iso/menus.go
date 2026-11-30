package iso

import (
	"encoding/binary"
	"io"
	"strings"

	"github.com/braedonsaunders/ether/internal/disc"
)

// Menus records the menu routes found while the disc layout is analysed.
// A mixed Blu-ray may use different engines for insertion and top menu.
type Menus struct {
	Format    string
	FirstPlay disc.DiscFormat
	TopMenu   disc.DiscFormat
}

func (m Menus) Engine(start string) disc.DiscFormat {
	if start == "topMenu" {
		return m.TopMenu
	}
	return m.FirstPlay
}

func detectMenus(r io.ReaderAt, files []File, ig bool) Menus {
	var dvd bool
	var index *File
	for i := range files {
		f := &files[i]
		switch strings.ToUpper(f.Path) {
		case "VIDEO_TS/VIDEO_TS.IFO":
			dvd = true
		case "BDMV/INDEX.BDMV":
			index = f
		}
	}
	if index != nil {
		return DetectBluRayMenus(func(buf []byte, off int64) (int, error) {
			return index.ReadAt(r, buf, off)
		}, ig)
	}
	if dvd {
		return Menus{Format: "dvd", FirstPlay: disc.DVD, TopMenu: disc.DVD}
	}
	return Menus{}
}

// DetectBluRayMenus reads only the index header and its two entry points.
// ig is the presence of interactive graphics in the analysed playlist tables.
func DetectBluRayMenus(read func([]byte, int64) (int, error), ig bool) Menus {
	m := Menus{Format: "bluray"}
	var header [12]byte
	if n, err := read(header[:], 0); err != nil || n != len(header) || string(header[:4]) != "INDX" {
		return m
	}
	offset := int64(binary.BigEndian.Uint32(header[8:12]))
	var objects [30]byte
	if offset < 40 {
		return m
	}
	if n, err := read(objects[:], offset); err != nil || n != len(objects) || binary.BigEndian.Uint32(objects[:4]) < 26 {
		return m
	}
	engine := func(entry []byte) disc.DiscFormat {
		switch entry[0] >> 6 {
		case 1:
			if ig && binary.BigEndian.Uint16(entry[6:8]) != 0xffff {
				return disc.HDMV
			}
		case 2:
			return disc.BDJ
		}
		return ""
	}
	m.FirstPlay, m.TopMenu = engine(objects[4:16]), engine(objects[16:28])
	if m.FirstPlay == "" && objects[4]>>6 == 1 && binary.BigEndian.Uint16(objects[10:12]) == 0xffff {
		m.FirstPlay = m.TopMenu
	}
	return m
}

// ReadAt addresses a member by its file-relative offset.
func (f File) ReadAt(image io.ReaderAt, data []byte, off int64) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	if off < 0 {
		return 0, io.EOF
	}
	n := 0
	for _, extent := range f.Extents {
		if off >= extent.Length {
			off -= extent.Length
			continue
		}
		length := min(int64(len(data)-n), extent.Length-off)
		read, err := image.ReadAt(data[n:n+int(length)], extent.Offset+off)
		n += read
		if n == len(data) {
			return n, nil
		}
		if err != nil {
			return n, err
		}
		if int64(read) != length {
			break
		}
		off = 0
	}
	return n, io.EOF
}
