package debrid

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func keepReadOptions(answer func(*http.Request) (int, string)) ProviderOptions {
	return ProviderOptions{BaseURL: "https://provider.invalid", HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		status, body := answer(r)
		h := http.Header{}
		if r.URL.Path == "/torrents" {
			h.Set("X-Total-Count", fmt.Sprint(strings.Count(body, `"id"`)))
		}
		return &http.Response{Request: r, StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}}
}

func keepReadContext(ctx context.Context) context.Context {
	return core.WithIndexerPurpose(core.WithKeptBackground(ctx), core.IndexerPurposeKeep)
}

func TestKeepInventoryStates(t *testing.T) {
	for _, tc := range []struct {
		name                                      string
		provider                                  func(ProviderOptions) Provider
		list, row, held, pending, failed, unknown string
	}{
		{"RealDebrid", func(o ProviderOptions) Provider { return newRealDebrid(testKey, o) }, `[%s]`, `{"id":"%d","hash":"%s","status":"%s"}`, "downloaded", "magnet_conversion", "magnet_error", "other"},
		{"AllDebrid", func(o ProviderOptions) Provider { return newAllDebrid(testKey, o) }, `{"status":"success","data":{"magnets":[%s]}}`, `{"id":%d,"hash":"%s","statusCode":%s}`, "4", "2", "5", "-1"},
		{"TorBox", func(o ProviderOptions) Provider { return newTorBox(testKey, o) }, `{"success":true,"data":[%s]}`, `{"id":%d,"hash":"%s","download_state":%s}`, `"cached","download_present":true`, `"downloading","active":true`, `"stalled (no seeds)"`, `"other"`},
		{"DebridLink", func(o ProviderOptions) Provider { return newDebridLink(testKey, o) }, `{"success":true,"value":[%s]}`, `{"id":"%d","hashString":"%s",%s}`, `"status":100`, `"downloadPercent":35`, `"status":-1`, `"srvMaint":true`},
		{"Offcloud", func(o ProviderOptions) Provider { return newOffcloud(testKey, o) }, `[%s]`, `{"requestId":"%d","originalLink":"magnet:?xt=urn:btih:%s","status":"%s"}`, "downloaded", "downloading", "canceled", "other"},
		{"Torrin", func(o ProviderOptions) Provider { return newTorrin(testKey, o) }, `[%s]`, `{"id":"%d","info_hash":"%s","status":"%s"}`, "complete", "publishing", "evicted", "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := keepReadContext(t.Context())
			var body string
			p := tc.provider(keepReadOptions(func(r *http.Request) (int, string) {
				if r.URL.Path == "/queued/getqueued" {
					return 200, `{"success":true,"data":[]}`
				}
				return 200, body
			}))
			for _, state := range []struct {
				name, hash, state         string
				pending, skip, incomplete bool
			}{
				{"pending", testHash, tc.pending, true, false, false},
				{"failed", testHash, tc.failed, false, true, tc.name == "DebridLink"},
				{"unknown", testHash, tc.unknown, false, true, true},
				{"empty", "", tc.pending, false, true, true},
				{"corrupt", "bad", tc.pending, false, true, true},
				{"v2", strings.Repeat("a", 64), tc.pending, false, true, false},
				{"bad-v2", strings.Repeat("z", 64), tc.pending, false, true, true},
			} {
				body = fmt.Sprintf(tc.list, fmt.Sprintf(tc.row, 1, testHash, tc.held)+","+fmt.Sprintf(tc.row, 2, state.hash, state.state))
				inv := KeepInventory{Items: map[string][]KeepItem{}}
				err := inv.list(ctx, p)
				rows := inv.Items[testHash]
				if (err != nil) != state.incomplete || len(inv.Items) != 1 || len(rows) == 0 || rows[0] != (KeepItem{"1", false}) || state.skip && len(rows) != 1 || state.pending && (len(rows) != 2 || rows[1] != (KeepItem{"2", true})) {
					t.Errorf("%s: items %v, err %v", state.name, inv.Items, err)
				}
			}
			// A ready row can change while Keep is choosing which details to read.
			states := []string{tc.pending, tc.failed, tc.unknown}
			if tc.name == "TorBox" {
				states = append(states, `"completed","download_finished":true,"download_present":false`)
			}
			for _, state := range append(states, tc.held) {
				row := fmt.Sprintf(tc.row, 1, testHash, state)
				detail := tc.provider(keepReadOptions(func(r *http.Request) (int, string) {
					switch r.URL.Path {
					case "/torrents/info/1":
						return 200, strings.TrimSuffix(row, "}") + `,"files":[{"id":1,"path":"movie.mkv","bytes":9,"selected":1}],"links":["link"]}`
					case "/v4.1/magnet/status":
						return 200, fmt.Sprintf(tc.list, row)
					case "/v4/magnet/files":
						return 200, `{"status":"success","data":{"magnets":[{"id":1,"files":[{"n":"movie.mkv","s":9,"l":"link"}]}]}}`
					case "/torrents/mylist":
						return 200, `{"success":true,"data":` + strings.TrimSuffix(row, "}") + `,"files":[{"name":"movie.mkv","size":9}]}}`
					case "/seedbox/list":
						return 200, fmt.Sprintf(tc.list, strings.TrimSuffix(row, "}")+`,"files":[{"name":"movie.mkv","size":9}]}`)
					case "/cloud/status":
						return 200, row
					case "/cloud/explore/1":
						return 200, `[{"path":"movie.mkv","size":9,"url":"link"}]`
					case "/api/jobs/1":
						return 200, strings.TrimSuffix(row, "}") + `,"stream_urls":[{"file_name":"movie.mkv","size":9}]}`
					default:
						t.Fatal(r.URL.Path)
						return 500, ""
					}
				}))
				files, err := keepFiles(ctx, detail, testHash, "1")
				if state == tc.held {
					if err != nil || len(files) != 1 || files[0] != (KeepFile{"movie.mkv", 9, true}) {
						t.Errorf("held: %v, %v", files, err)
					}
				} else if err == nil || len(files) > 0 {
					t.Errorf("accepted %s detail %v", state, files)
				}
			}

		})
	}
}

func TestKeepAllDebridIdentity(t *testing.T) {
	for _, mismatch := range []string{"status id", "status hash", "files id", "files hash"} {
		t.Run(mismatch, func(t *testing.T) {
			bad := true
			p := newAllDebrid(testKey, keepReadOptions(func(r *http.Request) (int, string) {
				id, hash := 7, testHash
				source := "status"
				if r.Method == http.MethodPost {
					source = "files"
				}
				if bad && mismatch == source+" id" {
					id = 8
				}
				if bad && mismatch == source+" hash" {
					hash = strings.Repeat("e", 40)
				}
				return 200, fmt.Sprintf(`{"status":"success","data":{"magnets":[{"id":%d,"hash":"%s","statusCode":4,"files":[{"n":"movie.mkv","s":9,"l":"link"}]}]}}`, id, hash)
			}))
			ctx := keepReadContext(t.Context())
			if files, err := keepFiles(ctx, p, testHash, "7"); err == nil || len(files) != 0 {
				t.Errorf("accepted wrong identity: %v, %v", files, err)
			}
			bad = false
			if files, err := keepFiles(ctx, p, testHash, "7"); err != nil || len(files) != 1 || files[0] != (KeepFile{"movie.mkv", 9, true}) {
				t.Fatal(files, err)
			}
		})
	}
}

func TestKeepAccountPurpose(t *testing.T) {
	opts := keepReadOptions(func(r *http.Request) (int, string) {
		if core.IndexerPurpose(r.Context()) != core.IndexerPurposeKeep {
			t.Errorf("%s lost purpose", r.URL.Path)
		}
		switch r.URL.Path {
		case "/user":
			return 200, `{"username":"owner","type":"premium"}`
		case "/v4/user":
			return 200, `{"status":"success","data":{"user":{"username":"owner","isPremium":true}}}`
		default:
			return 200, `{"success":true,"value":{"username":"owner","accountType":1}}`
		}
	})
	for _, p := range []Provider{newRealDebrid(testKey, opts), newAllDebrid(testKey, opts), newDebridLink(testKey, opts)} {
		if a, err := p.Account(keepReadContext(t.Context())); err != nil || a.User != "owner" {
			t.Error(a, err)
		}
	}
}

func TestKeepPacerWait(t *testing.T) {
	ctx := keepReadContext(t.Context())
	p := &accountPacer{kind: "realdebrid", now: time.Now}
	_, release, err := p.reserve(core.WithExplicitPlay(t.Context()), false)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = p.reserve(ctx, false)
	release()
	if !errors.Is(err, core.ErrWaitingForSlot) {
		t.Errorf("Play active: %v", err)
	}
	for range 200 {
		_, done, err := p.reserve(ctx, false)
		if err != nil {
			if !errors.Is(err, core.ErrWaitingForSlot) || core.SourceRetryAt(err).IsZero() {
				t.Errorf("window: %v", err)
			}
			return
		}
		done()
	}
	t.Fatal("window never filled")
}

func TestKeepTorBoxQueue(t *testing.T) {
	for _, q := range []struct {
		status int
		body   string
		empty  bool
	}{
		{200, `{"success":true,"data":[]}`, true}, {200, `{"success":true,"data":null}`, true}, {200, "null", true}, {204, "", true},
		{200, `{"success":true,"data":{"message":"bad"}}`, false}, {404, `{"success":false,"error":"ITEM_NOT_FOUND"}`, false}, {404, "", false},
	} {
		p := newTorBox(testKey, keepReadOptions(func(r *http.Request) (int, string) {
			if r.URL.Path == "/queued/getqueued" {
				return q.status, q.body
			}
			return 200, `{"success":true,"data":[]}`
		}))
		inv := KeepInventory{Items: map[string][]KeepItem{}}
		if err := inv.list(keepReadContext(t.Context()), p); (err == nil) != q.empty || len(inv.Items) != 0 {
			t.Errorf("%d %q: %v %v", q.status, q.body, err, inv.Items)
		}
	}
}

func TestKeepTorBoxPages(t *testing.T) {
	for _, shifts := range []int{0, 1, 3} {
		t.Run(fmt.Sprint(shifts), func(t *testing.T) {
			starts := 0
			p := newTorBox(testKey, keepReadOptions(func(r *http.Request) (int, string) {
				if r.URL.Path == "/queued/getqueued" {
					return 200, `{"success":true,"data":[]}`
				}
				q := r.URL.Query()
				if q.Get("limit") != "1000" {
					t.Error("unbounded page")
				}
				start, end := 1, 1000
				switch q.Get("offset") {
				case "0", "":
					starts++
				case "950":
					start, end = 951, 1001
					if starts <= shifts {
						start--
					}
				default:
					t.Fatal("offset", q.Get("offset"))
				}
				var rows []string
				for i := start; i <= end; i++ {
					rows = append(rows, fmt.Sprintf(`{"id":%d,"hash":"%040x","download_present":true,"download_finished":true}`, i, i))
				}
				return 200, `{"success":true,"data":[` + strings.Join(rows, ",") + `]}`
			}))
			inv := KeepInventory{Items: map[string][]KeepItem{}}
			err := inv.list(keepReadContext(t.Context()), p)
			if starts != min(3, shifts+1) || (err != nil) != (shifts == 3) || err == nil && (len(inv.Items) != 1001 || len(inv.Items[fmt.Sprintf("%040x", 1001)]) != 1) {
				t.Errorf("attempts %d, got %d, err %v", starts, len(inv.Items), err)
			}
		})
	}
}
