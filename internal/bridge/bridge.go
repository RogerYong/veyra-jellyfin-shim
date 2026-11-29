package bridge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/RogerYong/veyra-jellyfin-shim/internal/config"
	"github.com/RogerYong/veyra-jellyfin-shim/internal/ipc"
	"github.com/RogerYong/veyra-jellyfin-shim/internal/jellyfin"
	"github.com/gorilla/websocket"
)

type JellyfinAPI interface {
	Authenticate(ctx context.Context) error
	WebSocketURL() (string, error)
	AuthHeader(withToken bool) string
	RegisterCapabilities(ctx context.Context) error
	GetPlaybackInfo(ctx context.Context, itemID, mediaSourceID string) (*jellyfin.PlaybackInfo, error)
	ResolveMediaTarget(itemID string, info *jellyfin.PlaybackInfo, mediaSourceID string, subtitleIndex *int) jellyfin.ResolvedMedia
	ReportPlaying(ctx context.Context, itemID, mediaSourceID, playSessionID string, posSec float64, paused bool, playMethod, playlistItemID string, queue []jellyfin.QueueEntry) error
	ReportProgress(ctx context.Context, itemID, mediaSourceID, playSessionID string, posSec float64, paused bool, playMethod, playlistItemID string, queue []jellyfin.QueueEntry) error
	ReportStopped(ctx context.Context, itemID, mediaSourceID, playSessionID string, posSec float64, playlistItemID string) error
	UpdateConfig(cfg *config.ShimConfig)
}

type VeyraController interface {
	OpenMedia(ctx context.Context, path string, startPosSec float64, subtitlePath string, activate bool) error
	Pause(ctx context.Context) error
	Resume(ctx context.Context) error
	TogglePause(ctx context.Context) error
	Stop(ctx context.Context) error
	Seek(ctx context.Context, posSec float64) error
	Status(ctx context.Context) (*ipc.StatusResponse, error)
	PlaylistClear(ctx context.Context) error
	PlaylistSet(ctx context.Context, paths []string, autoAdvance, clear bool) error
	UpdateConfig(pipeName, veyraExe string, extraArgs []string)
}

type QueueItem struct {
	ItemID         string
	PlaylistItemID string
	MediaSourceID  string
	SubtitleIndex  *int
	TargetPath     string
}

type ActiveSession struct {
	ItemID          string
	MediaSourceID   string
	PlaySessionID   string
	TargetPath      string
	PlayMethod      string
	PlaylistItemID  string
	LastPositionSec float64
	LastPaused      bool
	StartedReported bool
}

type Bridge struct {
	mu            sync.Mutex
	cfg           *config.ShimConfig
	jf            JellyfinAPI
	ipc           VeyraController
	session       *ActiveSession
	queue         []QueueItem
	queueIndex    int
	userStopped   bool
	onStateChange func(string)
}

func New(cfg *config.ShimConfig, jf JellyfinAPI, veyra VeyraController, onStateChange func(string)) *Bridge {
	return &Bridge{
		cfg:           cfg,
		jf:            jf,
		ipc:           veyra,
		queueIndex:    -1,
		onStateChange: onStateChange,
	}
}

func (b *Bridge) SetOnStateChange(fn func(string)) {
	b.mu.Lock()
	b.onStateChange = fn
	b.mu.Unlock()
}

func (b *Bridge) notify(text string) {
	b.mu.Lock()
	fn := b.onStateChange
	b.mu.Unlock()
	if fn != nil {
		fn(text)
	}
}

func (b *Bridge) notifyLocked(text string) {
	fn := b.onStateChange
	if fn != nil {
		go fn(text)
	}
}

func (b *Bridge) ReloadConfig(cfgPath string) error {
	newCfg, err := config.LoadConfig(cfgPath)
	if err != nil {
		return err
	}
	b.mu.Lock()
	b.cfg = newCfg
	b.mu.Unlock()
	b.jf.UpdateConfig(newCfg)
	b.ipc.UpdateConfig(newCfg.IPCPipeName, newCfg.VeyraExe, newCfg.VeyraArgs)
	log.Printf("Reloaded config from %s", cfgPath)
	b.notify("Reloaded: " + newCfg.DeviceName)
	return nil
}

func (b *Bridge) TogglePause(ctx context.Context) {
	_ = b.ipc.TogglePause(ctx)
}

func (b *Bridge) StopPlayback(ctx context.Context) {
	_ = b.ipc.Stop(ctx)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.userStopped = true
	b.queue = nil
	b.queueIndex = -1
	b.finalizeSessionLocked(ctx)
}

func (b *Bridge) Run(ctx context.Context) error {
	if err := b.jf.Authenticate(ctx); err != nil {
		return err
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		b.progressLoop(ctx)
	}()

	backoff := 1 * time.Second
	dialer := websocket.Dialer{
		Proxy:            nil,
		HandshakeTimeout: 10 * time.Second,
	}

	for ctx.Err() == nil {
		wsURL, err := b.jf.WebSocketURL()
		if err != nil {
			return err
		}
		log.Printf("Connecting Jellyfin WebSocket...")
		b.notify("Connecting...")

		headers := http.Header{}
		headers.Set("Authorization", b.jf.AuthHeader(true))
		conn, _, err := dialer.DialContext(ctx, wsURL, headers)
		if err == nil {
			if capErr := b.jf.RegisterCapabilities(ctx); capErr != nil {
				log.Printf("RegisterCapabilities error: %v", capErr)
			}
			backoff = 1 * time.Second
			b.mu.Lock()
			devName := b.cfg.DeviceName
			b.mu.Unlock()
			b.notify("Connected: " + devName)
			err = b.wsLoop(ctx, conn)
			_ = conn.Close()
		}

		if ctx.Err() != nil {
			break
		}
		log.Printf("WebSocket disconnected (%v); retrying in %s", err, backoff)
		b.notify(fmt.Sprintf("Reconnecting (%ds)...", int(backoff.Seconds())))
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > 30*time.Second {
			backoff = 30 * time.Second
		}
	}

	wg.Wait()
	b.mu.Lock()
	b.finalizeSessionLocked(context.Background())
	b.mu.Unlock()
	return nil
}

func (b *Bridge) wsLoop(ctx context.Context, conn *websocket.Conn) error {
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	defer close(done)

	for ctx.Err() == nil {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		if len(raw) == 0 {
			continue
		}
		var msg struct {
			MessageType string          `json:"MessageType"`
			Data        json.RawMessage `json:"Data"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			continue
		}
		switch msg.MessageType {
		case "ForceKeepAlive":
			_ = conn.WriteJSON(map[string]string{"MessageType": "KeepAlive"})
		case "KeepAlive":
		case "Play", "PlayNow":
			var data playPayload
			if err := json.Unmarshal(msg.Data, &data); err == nil {
				b.handlePlay(ctx, data)
			}
		case "Playstate":
			var data playstatePayload
			if err := json.Unmarshal(msg.Data, &data); err == nil {
				b.handlePlaystate(ctx, data)
			}
		}
	}
	return ctx.Err()
}

type playPayload struct {
	PlayCommand         string   `json:"PlayCommand"`
	ItemIDs             []string `json:"ItemIds"`
	MediaSourceID       string   `json:"MediaSourceId"`
	StartIndex          int      `json:"StartIndex"`
	StartPositionTicks  int64    `json:"StartPositionTicks"`
	SubtitleStreamIndex *int     `json:"SubtitleStreamIndex"`
}

type playstatePayload struct {
	Command           string `json:"Command"`
	SeekPositionTicks int64  `json:"SeekPositionTicks"`
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func normPath(p string) string {
	if p == "" {
		return ""
	}
	return strings.ToLower(filepath.Clean(p))
}

func (b *Bridge) nowPlayingQueueLocked() []jellyfin.QueueEntry {
	out := make([]jellyfin.QueueEntry, 0, len(b.queue))
	for _, q := range b.queue {
		out = append(out, jellyfin.QueueEntry{
			ID:             q.ItemID,
			PlaylistItemID: q.PlaylistItemID,
		})
	}
	return out
}

func (b *Bridge) syncVeyraPlaylist(ctx context.Context) {
	b.mu.Lock()
	items := make([]QueueItem, len(b.queue))
	copy(items, b.queue)
	b.mu.Unlock()

	if len(items) == 0 {
		_ = b.ipc.PlaylistClear(ctx)
		return
	}

	paths := make([]string, 0, len(items))
	for i := range items {
		if items[i].TargetPath == "" {
			info, err := b.jf.GetPlaybackInfo(ctx, items[i].ItemID, items[i].MediaSourceID)
			if err == nil {
				res := b.jf.ResolveMediaTarget(items[i].ItemID, info, items[i].MediaSourceID, items[i].SubtitleIndex)
				items[i].TargetPath = res.TargetPath
				if items[i].MediaSourceID == "" {
					items[i].MediaSourceID = res.MediaSourceID
				}
			}
		}
		if items[i].TargetPath != "" {
			paths = append(paths, items[i].TargetPath)
		}
	}

	b.mu.Lock()
	for i := range items {
		if i < len(b.queue) && b.queue[i].PlaylistItemID == items[i].PlaylistItemID {
			b.queue[i].TargetPath = items[i].TargetPath
			b.queue[i].MediaSourceID = items[i].MediaSourceID
		}
	}
	b.mu.Unlock()

	if len(paths) > 0 {
		_ = b.ipc.PlaylistSet(ctx, paths, false, true)
	}
}

func (b *Bridge) openQueueIndexLocked(ctx context.Context, idx int, startSec float64) error {
	if idx < 0 || idx >= len(b.queue) {
		return nil
	}
	q := b.queue[idx]
	b.queueIndex = idx
	b.userStopped = false

	b.finalizeSessionLocked(ctx)

	info, err := b.jf.GetPlaybackInfo(ctx, q.ItemID, q.MediaSourceID)
	if err != nil {
		return err
	}
	res := b.jf.ResolveMediaTarget(q.ItemID, info, q.MediaSourceID, q.SubtitleIndex)
	b.queue[idx].TargetPath = res.TargetPath
	b.queue[idx].MediaSourceID = res.MediaSourceID

	playSessionID := info.PlaySessionID
	if playSessionID == "" {
		playSessionID = randomHex(16)
	}

	log.Printf("Cast Play [%d/%d] item=%s method=%s start=%.1fs target=%s sub=%s",
		idx+1, len(b.queue), q.ItemID, res.PlayMethod, startSec, res.TargetPath, res.SubtitlePath)

	if err := b.ipc.OpenMedia(ctx, res.TargetPath, startSec, res.SubtitlePath, true); err != nil {
		return err
	}

	b.session = &ActiveSession{
		ItemID:          q.ItemID,
		MediaSourceID:   res.MediaSourceID,
		PlaySessionID:   playSessionID,
		TargetPath:      res.TargetPath,
		PlayMethod:      res.PlayMethod,
		PlaylistItemID:  q.PlaylistItemID,
		LastPositionSec: startSec,
	}
	b.notifyLocked(fmt.Sprintf("Playing [%d/%d]: %s", idx+1, len(b.queue), q.ItemID))
	return nil
}

func (b *Bridge) handlePlay(ctx context.Context, data playPayload) {
	if len(data.ItemIDs) == 0 {
		log.Printf("Received Play without ItemIds")
		return
	}
	playCmd := strings.TrimSpace(data.PlayCommand)
	if playCmd == "" {
		playCmd = "PlayNow"
	}
	startSec := -1.0
	if data.StartPositionTicks > 0 {
		startSec = float64(data.StartPositionTicks) / jellyfin.TicksPerSecond
	}

	newItems := make([]QueueItem, 0, len(data.ItemIDs))
	for i, id := range data.ItemIDs {
		qi := QueueItem{
			ItemID:         id,
			PlaylistItemID: fmt.Sprintf("playlistItem%d_%s", i, randomHex(4)),
		}
		if i == 0 {
			qi.MediaSourceID = data.MediaSourceID
			qi.SubtitleIndex = data.SubtitleStreamIndex
		}
		newItems = append(newItems, qi)
	}

	b.mu.Lock()
	if playCmd == "PlayNext" && b.session != nil && b.queueIndex >= 0 && b.queueIndex < len(b.queue) {
		pos := b.queueIndex + 1
		updated := make([]QueueItem, 0, len(b.queue)+len(newItems))
		updated = append(updated, b.queue[:pos]...)
		updated = append(updated, newItems...)
		updated = append(updated, b.queue[pos:]...)
		b.queue = updated
		b.mu.Unlock()
		log.Printf("Queued %d item(s) as PlayNext at index %d", len(newItems), pos)
		b.syncVeyraPlaylist(ctx)
		return
	}

	if playCmd == "PlayLast" && b.session != nil && b.queueIndex >= 0 && b.queueIndex < len(b.queue) {
		b.queue = append(b.queue, newItems...)
		total := len(b.queue)
		b.mu.Unlock()
		log.Printf("Appended %d item(s) as PlayLast (total=%d)", len(newItems), total)
		b.syncVeyraPlaylist(ctx)
		return
	}

	b.queue = newItems
	idx := data.StartIndex
	if idx < 0 {
		idx = 0
	}
	if idx >= len(b.queue) {
		idx = len(b.queue) - 1
	}
	if startSec < 0 {
		startSec = 0
	}
	err := b.openQueueIndexLocked(ctx, idx, startSec)
	qLen := len(b.queue)
	b.mu.Unlock()

	if err != nil {
		log.Printf("Cast Play error: %v", err)
		return
	}
	if qLen > 1 {
		b.syncVeyraPlaylist(ctx)
	} else {
		_ = b.ipc.PlaylistClear(ctx)
	}
}

func (b *Bridge) handlePlaystate(ctx context.Context, data playstatePayload) {
	cmd := strings.TrimSpace(data.Command)
	log.Printf("Received Playstate command: %s", cmd)
	switch cmd {
	case "Pause":
		_ = b.ipc.Pause(ctx)
	case "Unpause":
		_ = b.ipc.Resume(ctx)
	case "PlayPause":
		_ = b.ipc.TogglePause(ctx)
	case "Stop":
		b.StopPlayback(ctx)
	case "Seek":
		_ = b.ipc.Seek(ctx, float64(data.SeekPositionTicks)/jellyfin.TicksPerSecond)
	case "NextTrack":
		b.mu.Lock()
		if b.queueIndex+1 < len(b.queue) {
			_ = b.openQueueIndexLocked(ctx, b.queueIndex+1, 0)
		}
		b.mu.Unlock()
	case "PreviousTrack":
		b.mu.Lock()
		if b.queueIndex > 0 {
			_ = b.openQueueIndexLocked(ctx, b.queueIndex-1, 0)
		}
		b.mu.Unlock()
	}
}

func (b *Bridge) finalizeSessionLocked(ctx context.Context) {
	sess := b.session
	if sess == nil {
		return
	}
	b.session = nil
	if sess.StartedReported {
		if err := b.jf.ReportStopped(ctx, sess.ItemID, sess.MediaSourceID, sess.PlaySessionID, sess.LastPositionSec, sess.PlaylistItemID); err != nil {
			log.Printf("Failed to report Stopped: %v", err)
		} else {
			log.Printf("Reported Stopped item=%s pos=%.1fs", sess.ItemID, sess.LastPositionSec)
		}
	}
	devName := b.cfg.DeviceName
	b.notifyLocked("Connected: " + devName)
}

func (b *Bridge) progressLoop(ctx context.Context) {
	for {
		b.mu.Lock()
		interval := time.Duration(b.cfg.ProgressIntervalSec * float64(time.Second))
		b.mu.Unlock()
		if interval < 10*time.Millisecond {
			interval = 10 * time.Millisecond
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}

		b.stepProgress(ctx)
	}
}

func (b *Bridge) stepProgress(ctx context.Context) {
	b.mu.Lock()
	sess := b.session
	b.mu.Unlock()
	if sess == nil {
		return
	}

	st, err := b.ipc.Status(ctx)
	if err != nil {
		b.mu.Lock()
		b.finalizeSessionLocked(ctx)
		b.mu.Unlock()
		return
	}
	if !st.OK {
		return
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	sess = b.session
	if sess == nil {
		return
	}

	// Detect manual track switch inside Veyra's own Playlist UI
	if st.Path != "" && normPath(st.Path) != normPath(sess.TargetPath) {
		for idx, q := range b.queue {
			if q.TargetPath != "" && normPath(q.TargetPath) == normPath(st.Path) && idx != b.queueIndex {
				log.Printf("Detected Veyra UI playlist switch -> [%d/%d] %s", idx+1, len(b.queue), q.ItemID)
				b.finalizeSessionLocked(ctx)
				b.queueIndex = idx
				if info, err := b.jf.GetPlaybackInfo(ctx, q.ItemID, q.MediaSourceID); err == nil {
					res := b.jf.ResolveMediaTarget(q.ItemID, info, q.MediaSourceID, q.SubtitleIndex)
					psid := info.PlaySessionID
					if psid == "" {
						psid = randomHex(16)
					}
					sess = &ActiveSession{
						ItemID:          q.ItemID,
						MediaSourceID:   res.MediaSourceID,
						PlaySessionID:   psid,
						TargetPath:      res.TargetPath,
						PlayMethod:      res.PlayMethod,
						PlaylistItemID:  q.PlaylistItemID,
						LastPositionSec: st.PositionSec,
						LastPaused:      st.Paused,
					}
					b.session = sess
				}
				break
			}
		}
	}

	if st.Ended && !b.userStopped {
		if st.DurationSec > 0 {
			sess.LastPositionSec = st.DurationSec
		}
		b.finalizeSessionLocked(ctx)
		if b.queueIndex+1 < len(b.queue) {
			if err := b.openQueueIndexLocked(ctx, b.queueIndex+1, 0); err != nil {
				log.Printf("Auto-advance failed: %v", err)
			}
		}
		return
	}

	if (st.State == "stopped" || st.State == "idle") && sess.StartedReported {
		b.finalizeSessionLocked(ctx)
		return
	}

	if st.State == "playing" || st.State == "paused" {
		sess.LastPositionSec = st.PositionSec
		sess.LastPaused = st.Paused
		var queuePayload []jellyfin.QueueEntry
		if len(b.queue) > 1 {
			queuePayload = b.nowPlayingQueueLocked()
		}
		if !sess.StartedReported {
			if err := b.jf.ReportPlaying(ctx, sess.ItemID, sess.MediaSourceID, sess.PlaySessionID, st.PositionSec, st.Paused, sess.PlayMethod, sess.PlaylistItemID, queuePayload); err != nil {
				log.Printf("Progress sync error: %v", err)
			} else {
				sess.StartedReported = true
				log.Printf("Reported Playing item=%s pos=%.1fs", sess.ItemID, st.PositionSec)
			}
		} else {
			if err := b.jf.ReportProgress(ctx, sess.ItemID, sess.MediaSourceID, sess.PlaySessionID, st.PositionSec, st.Paused, sess.PlayMethod, sess.PlaylistItemID, queuePayload); err != nil {
				log.Printf("Progress sync error: %v", err)
			}
		}
	}
}
