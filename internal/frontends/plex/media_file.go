package plex

import (
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/libpath"
	"github.com/braedonsaunders/ether/internal/frontend/kit/quality"
	"github.com/braedonsaunders/ether/internal/frontends/plex/model"
)

func sessionFileVersion(info frontend.MediaInfo, ps *frontend.PlaySession, release frontend.Release) frontend.ReleaseVariant {
	if ps != nil && ps.Resolution != nil {
		release = ps.Resolution.Release
	}
	return frontend.ReleaseVariant{Info: info, Release: release}
}

func displayPartFile(t *frontend.Title, library string, version frontend.ReleaseVariant) string {
	info := version.Info
	if info.Container == "" {
		info.Container = version.Release.Info.Container
	}
	ext := libpath.MediaExtension(mediaFileExt(info), false)
	return libpath.MediaFile(t, library, quality.FileVersionLabel(version), ext)
}

func buildFileMedia(t *frontend.Title, info frontend.MediaInfo, stamp int64, file string) model.Media {
	m := buildMedia(t, info, stamp)
	m.Part[0].File = file
	return m
}
