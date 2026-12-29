package livetv

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/mediaproc"
)

// Use several open GOPs from one encoder so the second cut really starts
// with a CRA and the returning cut has its own following pictures.
func TestHoldOpenGOP(t *testing.T) {
	_, ff := steadyBridgeTestManager(t)
	for _, format := range []string{"mpegts", "fmp4"} {
		for _, profile := range []string{"single", "slices", "main10"} {
			t.Run(format+"/"+profile, func(t *testing.T) {
				pix, params := "yuv420p", ":slices=1"
				if profile == "slices" {
					params = ":slices=4:wpp=1"
				}
				if profile == "main10" {
					pix = "yuv420p10le"
				}
				dir := t.TempDir()
				ext := "ts"
				if format == "fmp4" {
					ext = "m4s"
				}
				cmd := mediaproc.CommandContext(t.Context(), time.Minute, ff, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x288:rate=25", "-f", "lavfi", "-i", "anullsrc=r=48000:cl=stereo", "-t", "14", "-pix_fmt", pix, "-c:v", "libx265", "-preset", "ultrafast", "-tag:v", "hvc1", "-x265-params", "pools=1:log-level=error:keyint=50:min-keyint=50:scenecut=0:open-gop=1:bframes=3:repeat-headers=1"+params, "-c:a", "aac", "-f", "hls", "-hls_time", "2", "-hls_segment_type", format, "-hls_segment_filename", "cut%d."+ext, "out.m3u8")
				cmd.Dir = dir
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%s %v", out, err)
				}
				read := func(file string) []byte {
					b, err := os.ReadFile(filepath.Join(dir, file))
					if err != nil {
						t.Fatal(err)
					}
					return b
				}
				now := time.Unix(1_000_000, 0)
				tl := newOwnedTimeline("cra", slog.New(slog.DiscardHandler), func() time.Time { return now }, 0, func(slateProfile) *slateClip { t.Fatal("card"); return nil })
				tl.setRelayOutputDeadline(false, true, false)
				tl.rebaseMedia = true
				var media []byte
				init := ""
				if ext == "m4s" {
					media = read("init.mp4")
					init = "init"
					tl.addResource(init, bytes.Clone(media), "video/mp4")
				}
				add := func(name string) {
					data := read(name + "." + ext)
					if name == "cut5" {
						// The provider requests that queued pictures be discarded.
						// All slices of the returning BLA must clear that request.
						k := bytes.Index(data, []byte{42, 1})
						if k < 0 || k+3 >= len(data) {
							t.Fatal("no CRA on return")
						}
						data[k+2] |= 64
					}
					tl.ingest(&ownedSegment{dur: 2 * time.Second, data: data, format: inspectTS(data), ext: ext, mapRes: init})
					piece := tl.window[len(tl.window)-1].data
					if name == "cut5" {
						k := bytes.Index(piece, []byte{36, 1})
						if k < 0 || k+3 >= len(piece) || piece[k+2]&64 != 0 {
							t.Fatal("return did not clear discard flag")
						}
					}
					media = append(media, piece...)
					now = now.Add(2 * time.Second)
				}
				for i := range 5 {
					add(fmt.Sprint("cut", i))
				}
				head := bytes.Clone(media)
				const repeats = 91
				// The last group ends near 250. Repeating for 180 s crosses
				// the eight-bit picture order wrap.
				source := tl.window[len(tl.window)-1]
				original := bytes.Clone(source.data)
				var repeated []byte
				tl.inputHealth = func() (UpstreamHealth, bool) { return UpstreamHealth{Kind: "ts", Failed: true}, true }
				tl.stopRecovery = func() { t.Fatal("channel ended") }
				tl.noteInputFailure()
				for i := 1; i <= repeats; i++ {
					now = tl.lastAt.Add(tl.nextDueLocked())
					tl.tickLocked(now)
					if tl.slating != i {
						t.Fatalf("no CRA hold %d", i)
					}
					repeated = append(repeated, tl.window[len(tl.window)-1].data...)
					media = append(media, tl.window[len(tl.window)-1].data...)
					now = now.Add(2 * time.Second)
				}
				if source.data != nil && !bytes.Equal(original, source.data) {
					t.Fatal("source changed")
				}
				decode := func(name string, b []byte) []string {
					file := filepath.Join(dir, name+"."+ext)
					if err := os.WriteFile(file, b, 0600); err != nil {
						t.Fatal(err)
					}
					out, err := mediaproc.CommandContext(t.Context(), time.Minute, ff, "-v", "error", "-xerror", "-i", file, "-map", "0:v:0", "-fps_mode", "passthrough", "-f", "framecrc", "-").CombinedOutput()
					if err != nil || bytes.Contains(out, []byte("Duplicate")) {
						t.Fatalf("%s %v: %.400s", name, err, out)
					}
					var hashes []string
					for _, line := range strings.Split(string(out), "\n") {
						if strings.HasPrefix(line, "0,") {
							hashes = append(hashes, line[strings.LastIndex(line, ","):])
						} else if line != "" && !strings.HasPrefix(line, "#") {
							t.Fatalf("%s: %s", name, line)
						}
					}
					return hashes
				}
				if ext == "m4s" {
					repeated = append(read("init.mp4"), repeated...)
				}
				held := decode("held", repeated)
				if len(held) != repeats {
					t.Fatalf("got %d repeats, want %d", len(held), repeats)
				}
				for _, v := range held {
					if v != held[0] {
						t.Fatal("held picture changed")
					}
				}
				add("cut5")
				add("cut6")
				before := decode("before", head)
				all := decode("all", media)
				if len(before) < 245 || len(all) != len(before)+repeats+100 {
					t.Fatalf("before %d holds %d total %d, wanted 100 back", len(before), len(held), len(all))
				}
				for i, v := range append(before, held...) {
					if v != all[i] {
						t.Fatalf("picture %d changed", i)
					}
				}
				t.Logf("%d before + %d repeated + 100 back", len(before), len(held))
			})
		}
	}
}
