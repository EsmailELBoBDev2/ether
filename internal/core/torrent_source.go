package core

import (
	"net/url"
	"strings"
)

// TorrentSource is the provider input that may include tracker credentials.
// Its contents stay out of release JSON and formatted diagnostics.
type TorrentSource struct {
	magnet string
	data   []byte
}

func (*TorrentSource) String() string   { return "[redacted]" }
func (*TorrentSource) GoString() string { return "[redacted]" }

// SetTorrentSource records a magnet and optional original metainfo. The bytes
// are read-only. A private release's public locator remains its bare magnet.
func (r *Release) SetTorrentSource(magnet string, data []byte) {
	if len(data) > 0 || (r.Private && HasTorrentTrackers(magnet)) {
		r.TorrentSource = &TorrentSource{magnet: magnet, data: data}
	} else {
		r.TorrentSource = nil
	}
	if !r.Private {
		r.MagnetURL = magnet
	} else if r.InfoHash != "" {
		r.MagnetURL = "magnet:?xt=urn:btih:" + r.InfoHash
	} else {
		r.MagnetURL = ""
	}
}

func (r Release) TorrentMagnet() string {
	if r.TorrentSource != nil {
		return r.TorrentSource.magnet
	}
	return r.MagnetURL
}

func (r Release) TorrentData() []byte {
	if r.TorrentSource != nil {
		return r.TorrentSource.data
	}
	return nil
}

// HasTorrentDownloadSource reports whether a release has an announce magnet
// or a locator that can be used to fetch its torrent descriptor.
func (r Release) HasTorrentDownloadSource() bool {
	return r.NZBURL != "" || r.TorrentRef != "" || HasTorrentTrackers(r.TorrentMagnet())
}

func HasTorrentTrackers(magnet string) bool {
	u, err := url.Parse(magnet)
	if err != nil || !strings.EqualFold(u.Scheme, "magnet") {
		return false
	}
	for _, tracker := range u.Query()["tr"] {
		if strings.TrimSpace(tracker) != "" {
			return true
		}
	}
	return false
}
