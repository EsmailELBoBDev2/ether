package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/frontendtest"
	"github.com/braedonsaunders/ether/internal/frontends/xtream"
	"github.com/braedonsaunders/ether/internal/identity"
	"github.com/braedonsaunders/ether/internal/livetv"
	"github.com/braedonsaunders/ether/internal/store"
)

type guideTestLogin struct {
	frontendtest.Identity
	grants *identity.Grants
}

func (l guideTestLogin) AuthenticateAppPassword(ctx context.Context, _, password string) (*core.Viewer, error) {
	return l.grants.Resolve(ctx, "xtream", password)
}

type scalarGuideHost struct{ frontend.LiveTV }

func TestXtreamGuideExportQueryBudget(t *testing.T) {
	for _, count := range []int{3, 1500} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			testXtreamGuideExport(t, count)
		})
	}
}

func testXtreamGuideExport(t *testing.T, count int) {
	ctx := t.Context()
	a := setupTestAppConfigured(t, true, Options{}, nil)
	local, err := identity.NewLocal(a.db)
	if err != nil {
		t.Fatal(err)
	}
	id, err := local.CreateViewer(ctx, "export-viewer", "password-1234")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.users.RefreshViewers(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.livetv.SavePolicy(ctx, livetv.Policy{UserID: id, MaxRating: "PG"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Hour)
	seedExportGuide(t, a, now, count)
	source := *a.artwork
	source.URLImages = testRemoteLogo{}
	live := surfaceLiveTV{app: a, surface: "xtream", channelArtwork: source.ChannelImage, programmeArtwork: source.ProgrammeImages, artwork: source}
	exp, err := a.newSurfaceExperience("xtream", source)
	if err != nil {
		t.Fatal(err)
	}
	live.guideArtwork, _ = exp.(frontend.ItemArtworkPage)
	grants, err := identity.NewGrants(a.db, a.users, time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	token, err := grants.Issue(ctx, id, nil, "xtream", core.Device{ID: "export-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	images, err := identity.NewArtworkImageGrantService(a.db, "xtream", grants, func() frontend.Experience { return exp }, source, time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	host := frontend.Host{
		Identity: guideTestLogin{grants: grants}, LiveTV: live, Sessions: frontendtest.Sessions{}, Experience: exp, ImageGrants: images,
		Now: func() time.Time { return now }, SurfaceURL: func(context.Context, *http.Request) (string, error) { return "http://ether.test", nil },
		ClientIP: func(*http.Request) (netip.Addr, bool) { return netip.MustParseAddr("127.0.0.1"), true },
	}
	request := func(label string, openHost frontend.Host) (*bytes.Buffer, int64, time.Duration) {
		t.Helper()
		inst, err := (xtream.Frontend{}).Mount(ctx, openHost)
		if err != nil {
			t.Fatal(err)
		}
		defer inst.Close(ctx)
		reqCtx, stats := store.WithQueryStats(ctx)
		rec := httptest.NewRecorder()
		start := time.Now()
		inst.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/xmltv.php?username="+frontend.XtreamUsername(token)+"&password="+token, nil).WithContext(reqCtx))
		elapsed := time.Since(start)
		t.Logf("%s: %v, %d queries, %d rows, %v DB", label, elapsed, stats.Queries(), stats.Rows(), stats.DBTime())
		if rec.Code != http.StatusOK {
			t.Fatalf("guide status %d: %s", rec.Code, rec.Body)
		}
		return rec.Body, stats.Queries(), elapsed
	}
	got, queries, elapsed := request("batched", host)
	if queries > 12 || elapsed > 5*time.Second {
		t.Fatalf("guide exceeded 12 queries or 5 seconds: %d queries in %v", queries, elapsed)
	}
	if n := bytes.Count(got.Bytes(), []byte("<programme ")); n != count*39 {
		t.Fatalf("got %d allowed programmes, want %d", n, count*39)
	}
	if n := bytes.Count(got.Bytes(), []byte(`<icon src="http://ether.test/xtream/image/`)); n != count*39 {
		t.Fatalf("got %d authorized icons, want %d", n, count*39)
	}
	if count == 3 {
		host.LiveTV = scalarGuideHost{live}
		want, _, _ := request("legacy", host)
		if !bytes.Equal(got.Bytes(), want.Bytes()) {
			t.Fatal("XMLTV differs from the legacy encoder")
		}
	}
}

func seedExportGuide(t *testing.T, a *App, now time.Time, count int) {
	t.Helper()
	ctx := t.Context()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i := range count {
		id := fmt.Sprintf("export-%04d", i)
		channel := livetv.Channel{ID: id, Number: fmt.Sprint(i + 1), Name: "News & " + id, Kind: "iptv", Enabled: true, SourceID: "export", GuideID: id}
		b, err := json.Marshal(channel)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO livetv_channels(id,data) VALUES(?,?)`, id, b); err != nil {
			t.Fatal(err)
		}
		for j := range 40 {
			start := now.Add(time.Duration(j-4) * time.Hour)
			rating := "PG"
			if j == 1 {
				rating = "R"
			}
			p := livetv.Programme{Start: start, End: start.Add(time.Hour), Item: livetv.Item{Title: "News <&>", Summary: "Summary & details", Rating: rating, Thumb: "https://example.invalid/picture.png?token=secret"}}
			b, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO livetv_programmes(source_id,channel_id,start_ms,end_ms,data) VALUES(?,?,?,?,?)`, "export", id, p.Start.UnixMilli(), p.End.UnixMilli(), b); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
