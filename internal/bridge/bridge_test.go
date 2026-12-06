package bridge

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/RogerYong/veyra-jellyfin-shim/internal/config"
	"github.com/RogerYong/veyra-jellyfin-shim/internal/ipc"
	"github.com/RogerYong/veyra-jellyfin-shim/internal/jellyfin"
)

type fakeJF struct {
	real           *jellyfin.Client
	playingCalls   int
	stoppedCalls   int
	lastPlayingID  string
	lastStoppedPos float64
}

func (f *fakeJF) Authenticate(context.Context) error          { return nil }
func (f *fakeJF) WebSocketURL() (string, error)               { return "ws://127.0.0.1:1/socket", nil }
func (f *fakeJF) AuthHeader(bool) string                      { return "MediaBrowser" }
func (f *fakeJF) RegisterCapabilities(context.Context) error  { return nil }
func (f *fakeJF) UpdateConfig(cfg *config.ShimConfig)         { f.real.UpdateConfig(cfg) }
func (f *fakeJF) GetPlaybackInfo(_ context.Context, itemID, _ string) (*jellyfin.PlaybackInfo, error) {
	return &jellyfin.PlaybackInfo{
		PlaySessionID: "ps-" + itemID,
		MediaSources: []jellyfin.MediaSource{
			{ID: "ms-" + itemID, Path: "/media/tv/Show/" + itemID + ".mp4"},
		},
	}, nil
}
func (f *fakeJF) ResolveMediaTarget(itemID string, info *jellyfin.PlaybackInfo, mediaSourceID string, subIdx *int) jellyfin.ResolvedMedia {
	return f.real.ResolveMediaTarget(itemID, info, mediaSourceID, subIdx)
}
func (f *fakeJF) ReportPlaying(_ context.Context, itemID, _, _ string, _ float64, _ bool, _, _ string, _ []jellyfin.QueueEntry) error {
	f.playingCalls++
	f.lastPlayingID = itemID
	return nil
}
func (f *fakeJF) ReportProgress(context.Context, string, string, string, float64, bool, string, string, []jellyfin.QueueEntry) error {
	return nil
}
func (f *fakeJF) ReportStopped(_ context.Context, _, _, _ string, posSec float64, _ string) error {
	f.stoppedCalls++
	f.lastStoppedPos = posSec
	return nil
}

type fakeVeyra struct {
	openedPaths   []string
	openedStarts  []float64
	playlistPaths []string
	cleared       int
	nextStatus    *ipc.StatusResponse
}

func (v *fakeVeyra) OpenMedia(_ context.Context, path string, startPosSec float64, _ string, _ bool) error {
	v.openedPaths = append(v.openedPaths, path)
	v.openedStarts = append(v.openedStarts, startPosSec)
	return nil
}
func (v *fakeVeyra) Pause(context.Context) error                   { return nil }
func (v *fakeVeyra) Resume(context.Context) error                  { return nil }
func (v *fakeVeyra) TogglePause(context.Context) error             { return nil }
func (v *fakeVeyra) Stop(context.Context) error                    { return nil }
func (v *fakeVeyra) Seek(context.Context, float64) error           { return nil }
func (v *fakeVeyra) Status(context.Context) (*ipc.StatusResponse, error) { return v.nextStatus, nil }
func (v *fakeVeyra) PlaylistClear(context.Context) error           { v.cleared++; return nil }
func (v *fakeVeyra) PlaylistSet(_ context.Context, paths []string, _, _ bool) error {
	v.playlistPaths = paths
	return nil
}
func (v *fakeVeyra) UpdateConfig(string, string, []string) {}

func newTestBridge() (*Bridge, *fakeJF, *fakeVeyra) {
	cfg := &config.ShimConfig{
		JellyfinURL:         "http://192.168.1.10:8096",
		PreferSMBOverHTTP:   true,
		ProgressIntervalSec: 1.0,
		PathMappings:        []config.PathMapping{{From: "/media/", To: `Z:\`}},
	}
	jf := &fakeJF{real: jellyfin.NewClient(cfg)}
	v := &fakeVeyra{}
	return New(cfg, jf, v, nil), jf, v
}

func TestPlayNowStartIndexNextPrevAndQueueCommands(t *testing.T) {
	ctx := context.Background()
	b, _, v := newTestBridge()

	b.handlePlay(ctx, playPayload{
		PlayCommand:        "PlayNow",
		ItemIDs:            []string{"ep1", "ep2", "ep3"},
		StartIndex:         1,
		StartPositionTicks: 10 * jellyfin.TicksPerSecond,
	})
	if b.queueIndex != 1 || b.session == nil || b.session.ItemID != "ep2" {
		t.Fatalf("unexpected state after PlayNow: idx=%d sess=%+v", b.queueIndex, b.session)
	}
	if len(v.openedPaths) != 1 || v.openedPaths[0] != `Z:\tv\Show\ep2.mp4` || v.openedStarts[0] != 10 {
		t.Fatalf("unexpected open: %+v %+v", v.openedPaths, v.openedStarts)
	}
	if len(v.playlistPaths) != 3 {
		t.Fatalf("expected 3 synced playlist paths, got %+v", v.playlistPaths)
	}

	b.handlePlay(ctx, playPayload{PlayCommand: "PlayNext", ItemIDs: []string{"ep_next"}})
	if len(b.queue) != 4 || b.queue[2].ItemID != "ep_next" {
		t.Fatalf("PlayNext failed: %+v", b.queue)
	}

	b.handlePlay(ctx, playPayload{PlayCommand: "PlayLast", ItemIDs: []string{"ep_last"}})
	if len(b.queue) != 5 || b.queue[4].ItemID != "ep_last" {
		t.Fatalf("PlayLast failed: %+v", b.queue)
	}

	b.handlePlaystate(ctx, playstatePayload{Command: "NextTrack"})
	if b.queueIndex != 2 || b.session.ItemID != "ep_next" {
		t.Fatalf("NextTrack failed: idx=%d sess=%+v", b.queueIndex, b.session)
	}

	b.handlePlaystate(ctx, playstatePayload{Command: "PreviousTrack"})
	if b.queueIndex != 1 || b.session.ItemID != "ep2" {
		t.Fatalf("PreviousTrack failed: idx=%d sess=%+v", b.queueIndex, b.session)
	}
}

func TestEOFAutoAdvance(t *testing.T) {
	ctx := context.Background()
	b, jf, v := newTestBridge()

	b.handlePlay(ctx, playPayload{
		PlayCommand: "PlayNow",
		ItemIDs:     []string{"ep1", "ep2"},
	})
	b.session.StartedReported = true

	v.nextStatus = &ipc.StatusResponse{
		OK:          true,
		State:       "stopped",
		Ended:       true,
		Path:        `Z:\tv\Show\ep1.mp4`,
		PositionSec: 120,
		DurationSec: 120,
	}
	b.stepProgress(ctx)

	if jf.stoppedCalls != 1 || jf.lastStoppedPos != 120 {
		t.Fatalf("expected 1 stopped report at 120s, got %d at %.1f", jf.stoppedCalls, jf.lastStoppedPos)
	}
	if b.queueIndex != 1 || b.session == nil || b.session.ItemID != "ep2" {
		t.Fatalf("expected auto-advance to ep2, got idx=%d sess=%+v", b.queueIndex, b.session)
	}
}

func TestPersistAndRestoreStateOnRestart(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	cfg := &config.ShimConfig{
		JellyfinURL:         "http://192.168.1.10:8096",
		PreferSMBOverHTTP:   true,
		ProgressIntervalSec: 1.0,
		PathMappings:        []config.PathMapping{{From: "/media/", To: `Z:\`}},
		ConfigDir:           tmpDir,
	}

	b1 := New(cfg, &fakeJF{real: jellyfin.NewClient(cfg)}, &fakeVeyra{}, nil)
	b1.handlePlay(ctx, playPayload{
		PlayCommand: "PlayNow",
		ItemIDs:     []string{"ep1", "ep2", "ep3"},
		StartIndex:  1,
	})

	// Simulate restart: new Bridge instance reads queue_state.json and sees Veyra still playing ep2
	jf2 := &fakeJF{real: jellyfin.NewClient(cfg)}
	v2 := &fakeVeyra{
		nextStatus: &ipc.StatusResponse{
			OK:          true,
			State:       "playing",
			Path:        `Z:\tv\Show\ep2.mp4`,
			PositionSec: 42.5,
			DurationSec: 120,
		},
	}
	b2 := New(cfg, jf2, v2, nil)
	b2.restorePersistedState(ctx)
	if len(b2.queue) != 3 || b2.queueIndex != 1 {
		t.Fatalf("expected 3 queue items at index 1, got len=%d idx=%d", len(b2.queue), b2.queueIndex)
	}
	if b2.session == nil || b2.session.ItemID != "ep2" {
		t.Fatalf("expected re-attached session for ep2, got %+v", b2.session)
	}

	b2.stepProgress(ctx)
	if jf2.playingCalls != 1 || jf2.lastPlayingID != "ep2" {
		t.Fatalf("expected ReportPlaying re-attach for ep2, got calls=%d id=%s", jf2.playingCalls, jf2.lastPlayingID)
	}

	// Explicit Stop clears persisted state
	b2.StopPlayback(ctx)
	b3 := New(cfg, &fakeJF{real: jellyfin.NewClient(cfg)}, &fakeVeyra{}, nil)
	b3.restorePersistedState(ctx)
	if len(b3.queue) != 0 || b3.session != nil {
		t.Fatalf("expected cleared state after Stop, got len=%d sess=%+v", len(b3.queue), b3.session)
	}
}

func TestPlayPayloadFlexibleItemIDs(t *testing.T) {
	// Emby sends numeric ItemIds
	embyRaw := `{"PlayCommand":"PlayNow","ItemIds":[196,197],"StartPositionTicks":0,"MediaSourceId":"mediasource_196"}`
	var p1 playPayload
	if err := json.Unmarshal([]byte(embyRaw), &p1); err != nil {
		t.Fatalf("emby unmarshal failed: %v", err)
	}
	if len(p1.ItemIDs) != 2 || p1.ItemIDs[0] != "196" || p1.ItemIDs[1] != "197" {
		t.Fatalf("unexpected emby ItemIDs: %+v", p1.ItemIDs)
	}

	// Jellyfin sends string ItemIds
	jfRaw := `{"PlayCommand":"PlayNow","ItemIds":["abc","def"],"StartPositionTicks":10000000}`
	var p2 playPayload
	if err := json.Unmarshal([]byte(jfRaw), &p2); err != nil {
		t.Fatalf("jellyfin unmarshal failed: %v", err)
	}
	if len(p2.ItemIDs) != 2 || p2.ItemIDs[0] != "abc" || p2.ItemIDs[1] != "def" {
		t.Fatalf("unexpected jellyfin ItemIDs: %+v", p2.ItemIDs)
	}
}

