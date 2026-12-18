package debrid

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/braedonsaunders/ether/internal/core"
)

type gatedWarmBody struct {
	ctx    context.Context
	prefix *strings.Reader
	tail   *strings.Reader
	resume <-chan struct{}
}

func (b *gatedWarmBody) Read(dst []byte) (int, error) {
	if b.prefix.Len() > 0 {
		return b.prefix.Read(dst)
	}
	select {
	case <-b.resume:
		return b.tail.Read(dst)
	case <-b.ctx.Done():
		return 0, b.ctx.Err()
	}
}

func (*gatedWarmBody) Close() error { return nil }

func TestEncoderWarmDemandSharesOrHedgesRemainingBytes(t *testing.T) {
	for _, stalled := range []bool{false, true} {
		t.Run(fmt.Sprintf("stalled=%t", stalled), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const prefix = "prefix"
				start := int64(pluginSeekOffset)
				rest := strings.Repeat("z", testBlock-len(prefix))
				first := fmt.Sprintf("bytes=%d-%d", start, start+testBlock-1)
				tail := fmt.Sprintf("bytes=%d-%d", start+int64(len(prefix)), start+testBlock-1)
				resume := make(chan struct{})
				requests := make(chan string, 8)
				src := newPluginFirstByteSource(t, false, func(req *http.Request) (io.ReadCloser, error) {
					if tr := httptrace.ContextClientTrace(req.Context()); tr != nil && tr.GotConn != nil {
						tr.GotConn(httptrace.GotConnInfo{})
					}
					h := req.Header.Get("Range")
					switch h {
					case first:
						requests <- h
						return &gatedWarmBody{req.Context(), strings.NewReader(prefix), strings.NewReader(rest), resume}, nil
					case tail:
						if req.Context().Value(hedgeDialKey{}) == true {
							requests <- "hedge " + h
							return io.NopCloser(strings.NewReader(rest)), nil
						}
						requests <- h
						<-req.Context().Done()
						return nil, req.Context().Err()
					default:
						return io.NopCloser(bytes.NewReader(make([]byte, 64*testBlock))), nil
					}
				})
				warm, started := src.f.startRun(core.WithEncoderWarm(t.Context()), start/testBlock, 1, fetchPrefetch, false)
				if !started || <-requests != first {
					t.Fatal("planned range did not start")
				}
				got := make([]byte, testBlock)
				done := make(chan error, 1)
				go func() {
					_, err := src.ReadAtContext(t.Context(), got, start)
					done <- err
				}()
				synctest.Wait()
				if !warm.demand.Load() {
					t.Fatal("overlapping demand did not promote the warm range")
				}
				if !stalled {
					close(resume)
				}
				if err := <-done; err != nil || string(got) != prefix+rest {
					t.Fatalf("shared read returned incorrect bytes, error %v", err)
				}
				synctest.Wait()
				close(requests)
				var ranges []string
				for request := range requests {
					ranges = append(ranges, request)
				}
				if !stalled && len(ranges) != 0 {
					t.Fatalf("healthy join refetched %v", ranges)
				}
				if stalled && (len(ranges) != 2 || ranges[0] != tail || ranges[1] != "hedge "+tail) {
					t.Fatalf("expected primary and hedge for the unread tail, got %v", ranges)
				}
			})
		})
	}
}

func TestEncoderWarmLeavesConnectionForUnrelatedDemand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(core.WithEncoderWarm(t.Context()))
		defer cancel()
		requests := make(chan string, 16)
		const urgentOffset = 48 * testBlock
		urgentPrefix := fmt.Sprintf("bytes=%d-", urgentOffset)
		src := newPluginFirstByteSource(t, false, func(req *http.Request) (io.ReadCloser, error) {
			h := req.Header.Get("Range")
			if strings.HasPrefix(h, urgentPrefix) {
				requests <- "urgent"
				return io.NopCloser(bytes.NewReader(make([]byte, 16*testBlock))), nil
			}
			if core.IsEncoderWarm(req.Context()) {
				requests <- "warm"
				<-req.Context().Done()
				return nil, req.Context().Err()
			}
			return io.NopCloser(bytes.NewReader(make([]byte, 64*testBlock))), nil
		})
		var flights []*blockFlight
		for i := int64(0); i < int64(cap(src.f.conns)); i++ {
			flight, started := src.f.startRun(ctx, pluginSeekOffset/testBlock+i, 1, fetchPrefetch, false)
			if !started {
				t.Fatal("missing warm flight")
			}
			flights = append(flights, flight)
		}
		synctest.Wait()
		for i := 0; i < cap(src.f.raSlots); i++ {
			select {
			case lane := <-requests:
				if lane != "warm" {
					t.Fatalf("unexpected request %q", lane)
				}
			default:
				t.Fatal("warm did not fill its allowed slots")
			}
		}
		select {
		case lane := <-requests:
			t.Fatalf("warm occupied the reserved connection: %q", lane)
		default:
		}
		done := make(chan error, 1)
		go func() {
			_, err := src.ReadAtContext(t.Context(), make([]byte, 1), urgentOffset)
			done <- err
		}()
		synctest.Wait()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatal("urgent read waited behind warm ranges")
		}
		cancel()
		for _, fl := range flights {
			<-fl.done
		}
	})
}
