package transcode

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
)

func TestAMDHDRPublishedSize(t *testing.T) {
	for _, proto := range []string{core.ProtocolHLS, core.ProtocolDASH} {
		for _, tc := range []struct {
			name          string
			threads, want int
		}{
			{"small", 2, 720}, {"HD", 4, 1080}, {"UHD", 8, 2160},
		} {
			t.Run(proto+"/"+tc.name, func(t *testing.T) {
				defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(tc.threads))
				m := newTestManager(t, newFakeRunner(), config.Transcode{ABRLadder: true})
				st := toneCard(AccelVAAPI, func(st *hardwareState) {
					st.feat.drm = &drmGraphicsFacts{Vendor: "amd", VCNMajor: 4}
					st.feat.vaapiToneMap = func(vaapiToneKey) vaapiToneMethod { return "" }
					st.feat.filters["tonemapx"], st.feat.filters["scale_vaapi"] = true, true
				})
				m.state.Store(st)
				req := ladderEncodeRequest(t, "hdr", 10*time.Minute)
				req.Info = mustParse(t, "mkv_hevc_hdr10.json")
				req.Protocol, req.LazyStart = proto, true
				req.Decision.MaxHeight, req.Decision.ToneMap, req.Decision.Container = 2160, true, ContainerFMP4
				s := startSession(t, m, req)
				if got := s.rungs[0].height; got != tc.want {
					t.Errorf("published %dp with %d threads, want %dp", got, tc.threads, tc.want)
				}
				for _, r := range s.rungs {
					spec := baseSpec(req.Info, r.decision)
					spec.Accel, spec.Features = st.hw, st.feat
					graph := filterGraph(buildArgs(spec))
					if r.height > tc.want || !strings.Contains(graph, "tonemapx=") || !strings.Contains(graph, "bt709") {
						t.Errorf("published %dp: %s", r.height, graph)
					}
				}
			})
		}
	}
}
