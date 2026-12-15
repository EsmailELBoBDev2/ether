package app

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/plugins/frontendadapter"
)

func adapterTicketCaps(adapter, client, deviceName string) core.ClientCaps {
	return core.ClientCaps{
		Protocol: core.Protocol("plugin:" + adapter), ClientID: client, Product: adapter,
		DeviceName: deviceName, NoPlaybackTelemetry: true,
	}
}

func (a *App) trackRawAdapterTicket(ctx context.Context, viewer *core.Viewer, grant frontendadapter.StreamGrant, token string, accept []string, media *frontend.KindMedia) *frontendadapter.RawTicketDelivery {
	if a.playback == nil {
		return nil
	}
	ref, err := core.ParseItemRef(grant.ItemID)
	if err != nil || ref.Plugin() != grant.Adapter {
		return nil
	}
	item, _, err := a.pluginsRT.pluginitems.GetByRef(ctx, ref)
	if err != nil {
		return nil
	}
	part := -1
	if grant.PartIndex != nil {
		part = *grant.PartIndex
	}
	prefix := frontendadapter.TicketPlaybackClientPrefix(token)
	scope := fmt.Sprintf("%d/%s", part, strings.Join(accept, ","))
	client := fmt.Sprintf("%sraw/%x", prefix, sha256.Sum256([]byte(scope)))
	write, done := a.playback.TrackRawAdapterDelivery(viewer, &core.Title{Key: item.Key, Title: item.Title}, adapterTicketCaps(grant.Adapter, client, grant.DeviceName), media.Duration)
	if write == nil {
		return nil
	}
	return &frontendadapter.RawTicketDelivery{
		Bytes: write, Close: done,
		Live: func() bool { return a.playback.HasLiveSessionWithClientPrefix(prefix) },
	}
}
