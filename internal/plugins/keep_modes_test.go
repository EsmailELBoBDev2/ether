package plugins

import (
	"context"
	"testing"
)

// The ranking adapter asks the manager why a plugin is not offered: shadow
// mode (never run) or a tunnel (never run for Keep). Both read the live
// record state, not a copy.
func TestHotShadowAndTunnel(t *testing.T) {
	env := newTestEnv(t)
	rec := env.installHello(t, "1.0.0")
	ctx := context.Background()
	if env.m.HotShadow(rec.ID) || env.m.HotTunnel(ctx, rec.ID) {
		t.Fatal("a plain plugin is neither in shadow mode nor behind a tunnel")
	}
	if err := env.m.SetShadow(ctx, rec.ID, true); err != nil {
		t.Fatal(err)
	}
	if !env.m.HotShadow(rec.ID) {
		t.Fatal("shadow mode not reported")
	}
	if err := env.m.SetShadow(ctx, rec.ID, false); err != nil {
		t.Fatal(err)
	}
	if env.m.HotShadow(rec.ID) {
		t.Fatal("leaving shadow mode not reported")
	}
	env.m.SetSidecarState(func(r Record) (bool, bool) { return r.ID == rec.ID, false })
	if !env.m.HotTunnel(ctx, rec.ID) || env.m.HotTunnel(ctx, "missing.plugin") {
		t.Fatal("tunnel not reported for the plugin that needs one")
	}
}
