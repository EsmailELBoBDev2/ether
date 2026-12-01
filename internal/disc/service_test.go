package disc

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type sessionTestEngine struct {
	inputStarted chan struct{}
	inputRelease chan struct{}
	started      chan Disc
	closed       chan struct{}
	advance      sync.Once
}

type featureTestEngine struct{ available bool }

func (*featureTestEngine) Start(context.Context, Disc) (DiscState, error) {
	return DiscState{Mode: Scene, Scene: &MenuScene{ID: "menu"}}, nil
}
func (*featureTestEngine) Input(context.Context, DiscInput) (DiscState, error) {
	return DiscState{}, nil
}
func (*featureTestEngine) Close() error              { return nil }
func (e *featureTestEngine) DiscMenuAvailable() bool { return e.available }

func TestDiscFeatureKeepsBuiltInMenusWhenBDJIsUnavailable(t *testing.T) {
	javaAvailable := false
	s := NewService(t.Context(), ServiceOptions{Factories: map[DiscFormat]Factory{
		DVD:  func() Engine { return &featureTestEngine{available: true} },
		HDMV: func() Engine { return &featureTestEngine{available: true} },
		BDJ:  func() Engine { return &featureTestEngine{available: javaAvailable} },
	}})
	t.Cleanup(s.Close)
	if feature := s.Feature(); !feature.Available || len(feature.Formats) != 2 || feature.Formats[0] != DVD || feature.Formats[1] != HDMV {
		t.Fatalf("feature without Java runtime = %+v", feature)
	}
	javaAvailable = true
	if feature := s.Feature(); len(feature.Formats) != 3 || feature.Formats[0] != BDJ || feature.Formats[1] != DVD || feature.Formats[2] != HDMV {
		t.Fatalf("feature with Java runtime = %+v", feature)
	}
}

func TestDiscFeatureAndAdmissionAgreeOnFormatAvailability(t *testing.T) {
	javaAvailable := false
	s := NewService(t.Context(), ServiceOptions{Factories: map[DiscFormat]Factory{
		DVD: func() Engine { return &featureTestEngine{available: true} },
		BDJ: func() Engine { return &featureTestEngine{available: javaAvailable} },
	}})
	t.Cleanup(s.Close)
	req := DiscSessionRequest{TitleID: "movie", Start: "firstPlay", Viewport: Viewport{Width: 1920, Height: 1080}}
	bind := func(context.Context, context.Context) (Binding, error) { return Binding{Format: BDJ}, nil }
	if feature := s.Feature(); !slices.Equal(feature.Formats, []DiscFormat{DVD}) {
		t.Fatalf("feature = %+v", feature)
	}
	if _, err := s.Create(t.Context(), Owner{Viewer: 1}, req, bind); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("unadvertised BD-J admission = %v", err)
	}
	javaAvailable = true
	if feature := s.Feature(); !slices.Equal(feature.Formats, []DiscFormat{BDJ, DVD}) {
		t.Fatalf("feature = %+v", feature)
	}
	if _, err := s.Create(t.Context(), Owner{Viewer: 1}, req, bind); err != nil {
		t.Fatalf("advertised BD-J admission = %v", err)
	}
}

func TestDiscFeatureAndCreateFollowGlobalSwitch(t *testing.T) {
	enabled := true
	bound := false
	s := NewService(t.Context(), ServiceOptions{
		Enabled: func() bool { return enabled },
		Factories: map[DiscFormat]Factory{
			DVD: func() Engine { return &featureTestEngine{available: true} },
		},
	})
	t.Cleanup(s.Close)
	if feature := s.Feature(); !feature.Available || !slices.Equal(feature.Formats, []DiscFormat{DVD}) {
		t.Fatalf("enabled feature = %+v", feature)
	}
	enabled = false
	if feature := s.Feature(); feature.Available || feature.Reason != "disabled" || len(feature.Formats) != 0 {
		t.Fatalf("disabled feature = %+v", feature)
	}
	_, err := s.Create(t.Context(), Owner{Viewer: 1, Grant: "grant"}, DiscSessionRequest{
		TitleID: "movie", Start: "topMenu", Viewport: Viewport{Width: 720, Height: 480},
	}, func(context.Context, context.Context) (Binding, error) {
		bound = true
		return Binding{Format: DVD}, nil
	})
	if !errors.Is(err, ErrUnsupported) || bound {
		t.Fatalf("disabled create = %v, bound = %v", err, bound)
	}
}

func (e *sessionTestEngine) Start(_ context.Context, d Disc) (DiscState, error) {
	e.started <- d
	return DiscState{Mode: Scene, Scene: &MenuScene{ID: "initial"}}, nil
}
func (e *sessionTestEngine) Input(ctx context.Context, _ DiscInput) (DiscState, error) {
	if e.inputStarted != nil {
		close(e.inputStarted)
		select {
		case <-e.inputRelease:
		case <-ctx.Done():
			return DiscState{}, ctx.Err()
		}
	}
	return DiscState{}, nil
}
func (e *sessionTestEngine) Advance(context.Context) (DiscState, error) {
	var state DiscState
	e.advance.Do(func() { state = DiscState{Mode: Scene, Scene: &MenuScene{ID: "advanced"}} })
	return state, nil
}
func (e *sessionTestEngine) Close() error { close(e.closed); return nil }

func TestDiscDeleteWaitsForCapacityRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := NewService(t.Context(), ServiceOptions{MaxPerViewer: 1, Factories: map[DiscFormat]Factory{
			DVD: func() Engine {
				return &sessionTestEngine{started: make(chan Disc, 1), closed: make(chan struct{})}
			},
		}})
		t.Cleanup(s.Close)
		owner := Owner{Viewer: 1, Grant: "grant"}
		req := DiscSessionRequest{TitleID: "dvd", Start: "topMenu", Viewport: Viewport{Width: 720, Height: 480}}
		release := make(chan struct{})
		bind := func(context.Context, context.Context) (Binding, error) {
			return Binding{Format: DVD, Close: func() { <-release }}, nil
		}
		first, err := s.Create(t.Context(), owner, req, bind)
		if err != nil {
			t.Fatal(err)
		}
		deleted := make(chan struct{})
		go func() {
			s.Delete(t.Context(), owner, first.ID)
			close(deleted)
		}()
		synctest.Wait()
		select {
		case <-deleted:
			t.Error("Delete returned before binding cleanup finished")
		default:
		}
		if _, err := s.Create(t.Context(), owner, req, bind); !errors.Is(err, ErrCapacity) {
			t.Errorf("create while binding is closing: got %v, want ErrCapacity", err)
		}
		close(release)
		<-deleted
		if _, err := s.Create(t.Context(), owner, req, bind); err != nil {
			t.Fatalf("create after Delete returned: %v", err)
		}
	})
}

func TestDiscServiceIdleCapacityAndAsyncRevision(t *testing.T) {
	var engines []*sessionTestEngine
	s := NewService(t.Context(), ServiceOptions{
		MaxPerViewer: 1, MaxSessions: 2, Poll: 20 * time.Millisecond, Idle: 200 * time.Millisecond,
		Factories: map[DiscFormat]Factory{DVD: func() Engine {
			e := &sessionTestEngine{started: make(chan Disc, 1), closed: make(chan struct{})}
			engines = append(engines, e)
			return e
		}},
	})
	t.Cleanup(s.Close)
	req := DiscSessionRequest{TitleID: "dvd", Start: "topMenu", Viewport: Viewport{Width: 720, Height: 480}}
	bind := func(context.Context, context.Context) (Binding, error) { return Binding{Format: DVD}, nil }
	owner := Owner{Viewer: 1, Grant: "a"}
	initial, err := s.Create(t.Context(), owner, req, bind)
	if err != nil || initial.Revision != 1 {
		t.Fatalf("create: %v, %v", initial, err)
	}
	if _, err := s.Create(t.Context(), Owner{Viewer: 1, Grant: "b"}, req, bind); !errors.Is(err, ErrCapacity) {
		t.Fatalf("second login evaded viewer limit: %v", err)
	}
	if _, err := s.Create(t.Context(), Owner{Viewer: 2, Grant: "c"}, req, bind); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(t.Context(), Owner{Viewer: 3, Grant: "d"}, req, bind); !errors.Is(err, ErrCapacity) {
		t.Fatalf("server limit: %v", err)
	}
	unchanged, err := s.Poll(t.Context(), owner, initial.ID, &initial.Revision)
	if err != nil || unchanged.Revision != initial.Revision {
		t.Fatalf("timeout: %v, %v", unchanged, err)
	}
	unchanged, err = s.Input(t.Context(), owner, initial.ID, DiscInput{Revision: initial.Revision, Action: "key", Key: "right"})
	if err != nil || unchanged.Revision != initial.Revision {
		t.Fatalf("no-op input: %v, %v", unchanged, err)
	}
	(<-engines[0].started).Notify()
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	for {
		got, err := s.Poll(t.Context(), owner, initial.ID, &initial.Revision)
		if err != nil {
			t.Fatal(err)
		}
		if got.Revision == 2 && got.State.Scene.ID == "advanced" {
			break
		}
		select {
		case <-deadline.C:
			t.Fatal("advance not published")
		default:
		}
	}
	select {
	case <-engines[0].closed:
	case <-time.After(time.Second):
		t.Fatal("idle session did not close")
	}
	if _, err := s.Poll(t.Context(), owner, initial.ID, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("poll expired session: %v", err)
	}
}

func TestDiscPollTimeoutDuringEngineInput(t *testing.T) {
	e := &sessionTestEngine{
		started: make(chan Disc, 1), closed: make(chan struct{}),
		inputStarted: make(chan struct{}), inputRelease: make(chan struct{}),
	}
	s := NewService(t.Context(), ServiceOptions{Poll: 20 * time.Millisecond, Factories: map[DiscFormat]Factory{DVD: func() Engine { return e }}})
	t.Cleanup(s.Close)
	defer close(e.inputRelease)
	owner := Owner{Viewer: 1, Grant: "grant"}
	first, err := s.Create(t.Context(), owner, DiscSessionRequest{TitleID: "dvd", Start: "topMenu", Viewport: Viewport{Width: 720, Height: 480}}, func(context.Context, context.Context) (Binding, error) {
		return Binding{Format: DVD}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = s.Input(t.Context(), owner, first.ID, DiscInput{Revision: first.Revision, Action: "key", Key: "ok"})
	}()
	select {
	case <-e.inputStarted:
	case <-time.After(time.Second):
		t.Fatal("engine input did not start")
	}
	polled := make(chan DiscSession, 1)
	go func() { got, _ := s.Poll(t.Context(), owner, first.ID, &first.Revision); polled <- got }()
	select {
	case got := <-polled:
		if got.Revision != first.Revision {
			t.Fatalf("poll returned revision %d", got.Revision)
		}
	case <-time.After(time.Second):
		t.Fatal("poll was blocked by engine input")
	}
}
