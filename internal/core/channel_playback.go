package core

// PreloadsChannelSource reports early preparation of a scheduled programme.
func (c ClientCaps) PreloadsChannelSource() bool {
	return c.BroadcastBitrateKbps > 0 && c.BroadcastPreloadSource
}

// ChannelSourceBitrateLimit is the ordinary source limit during tune and recovery.
func (c ClientCaps) ChannelSourceBitrateLimit() int {
	if c.PreloadsChannelSource() {
		return 0
	}
	return c.BroadcastBitrateKbps
}
