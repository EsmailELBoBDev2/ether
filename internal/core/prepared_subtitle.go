package core

import "strings"

const PreparedSubtitleURLPrefix = "ether-subtitle:prepared-"

func IsPreparedSourceTrack(id string) bool { return strings.HasPrefix(id, PreparedSubtitleURLPrefix) }
