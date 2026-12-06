package jellyfin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/RogerYong/veyra-jellyfin-shim/internal/config"
)

const TicksPerSecond = 10_000_000

type ResolvedMedia struct {
	ItemID        string
	MediaSourceID string
	TargetPath    string
	SubtitlePath  string
	IsLocal       bool
	PlayMethod    string // "DirectPlay" | "DirectStream"
}

type MediaStream struct {
	Type       string `json:"Type"`
	Index      int    `json:"Index"`
	IsExternal bool   `json:"IsExternal"`
	Path       string `json:"Path"`
}

type MediaSource struct {
	ID           string        `json:"Id"`
	Path         string        `json:"Path"`
	MediaStreams []MediaStream `json:"MediaStreams"`
}

type PlaybackInfo struct {
	PlaySessionID string        `json:"PlaySessionId"`
	MediaSources  []MediaSource `json:"MediaSources"`
}

type QueueEntry struct {
	ID             string `json:"Id"`
	PlaylistItemID string `json:"PlaylistItemId"`
}

type authState struct {
	JellyfinURL string `json:"jellyfin_url"`
	Token       string `json:"token"`
	UserID      string `json:"user_id"`
}

type Client struct {
	mu         sync.RWMutex
	cfg        *config.ShimConfig
	serverType string // "jellyfin" | "emby" | ""
	Token      string
	UserID     string
	http       *http.Client
}

func NewClient(cfg *config.ShimConfig) *Client {
	st := strings.ToLower(strings.TrimSpace(cfg.ServerType))
	if st != "emby" && st != "jellyfin" {
		st = ""
	}
	return &Client{
		cfg:        cfg,
		serverType: st,
		UserID:     cfg.Auth.UserID,
		http: &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				Proxy: nil, // Bypass system proxy for local LAN Jellyfin/Emby
			},
		},
	}
}

func (c *Client) UpdateConfig(cfg *config.ShimConfig) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cfg = cfg
	st := strings.ToLower(strings.TrimSpace(cfg.ServerType))
	if st == "emby" || st == "jellyfin" {
		c.serverType = st
	} else {
		c.serverType = ""
	}
}

func (c *Client) isEmby() bool {
	c.mu.RLock()
	st := c.serverType
	cfgSt := ""
	if c.cfg != nil {
		cfgSt = c.cfg.ServerType
	}
	c.mu.RUnlock()
	if st != "" {
		return st == "emby"
	}
	return strings.EqualFold(cfgSt, "emby")
}

func (c *Client) ServerType() string {
	if c.isEmby() {
		return "emby"
	}
	return "jellyfin"
}

func (c *Client) apiPath(path string) string {
	if !c.isEmby() {
		return path
	}
	if strings.HasPrefix(path, "/emby/") || path == "/emby" {
		return path
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return "/emby" + path
}

func (c *Client) detectServerType(ctx context.Context) {
	cfg := c.getCfg()
	if cfg.ServerType == "emby" || cfg.ServerType == "jellyfin" {
		c.mu.Lock()
		c.serverType = cfg.ServerType
		c.mu.Unlock()
		return
	}
	var pub struct {
		ProductName string `json:"ProductName"`
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.JellyfinURL+"/System/Info/Public", nil)
	if err == nil {
		req.Header.Set("Accept", "application/json")
		if resp, err := c.http.Do(req); err == nil {
			defer resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				if body, err := io.ReadAll(resp.Body); err == nil {
					_ = json.Unmarshal(body, &pub)
				}
			}
		}
	}
	detected := "jellyfin"
	if strings.Contains(strings.ToLower(pub.ProductName), "emby") {
		detected = "emby"
	}
	c.mu.Lock()
	c.serverType = detected
	c.mu.Unlock()
	log.Printf("Detected media server type: %s (ProductName=%q)", detected, pub.ProductName)
}

func (c *Client) getCfg() *config.ShimConfig {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cfg
}

func (c *Client) AuthHeader(withToken bool) string {
	cfg := c.getCfg()
	c.mu.RLock()
	tok := c.Token
	c.mu.RUnlock()
	parts := []string{
		fmt.Sprintf(`MediaBrowser Client="%s"`, cfg.ClientName),
		fmt.Sprintf(`Device="%s"`, cfg.DeviceName),
		fmt.Sprintf(`DeviceId="%s"`, cfg.DeviceID),
		fmt.Sprintf(`Version="%s"`, cfg.ClientVersion),
	}
	if withToken && tok != "" {
		parts = append(parts, fmt.Sprintf(`Token="%s"`, tok))
	}
	return strings.Join(parts, ", ")
}

func (c *Client) doJSON(ctx context.Context, method, path string, body any, withToken bool, out any) error {
	cfg := c.getCfg()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	fullPath := c.apiPath(path)
	req, err := http.NewRequestWithContext(ctx, method, cfg.JellyfinURL+fullPath, reader)
	if err != nil {
		return err
	}
	authHdr := c.AuthHeader(withToken)
	req.Header.Set("Authorization", authHdr)
	req.Header.Set("X-Emby-Authorization", authHdr)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if withToken {
		c.mu.RLock()
		tok := c.Token
		c.mu.RUnlock()
		if tok != "" {
			req.Header.Set("X-MediaBrowser-Token", tok)
			req.Header.Set("X-Emby-Token", tok)
		}
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d %s: %s", resp.StatusCode, path, strings.TrimSpace(string(respBytes)))
	}
	if out != nil && len(respBytes) > 0 {
		return json.Unmarshal(respBytes, out)
	}
	return nil
}

func (c *Client) stateFilePath() string {
	cfg := c.getCfg()
	if cfg.StateKey != "" {
		return filepath.Join(cfg.ConfigDir, "auth_state_"+cfg.StateKey+".json")
	}
	return filepath.Join(cfg.ConfigDir, "auth_state.json")
}

func (c *Client) loadCachedAuth() bool {
	b, err := os.ReadFile(c.stateFilePath())
	if err != nil {
		return false
	}
	var st authState
	if err := json.Unmarshal(b, &st); err != nil {
		return false
	}
	if st.JellyfinURL == c.getCfg().JellyfinURL && st.Token != "" {
		c.mu.Lock()
		c.Token = st.Token
		if c.UserID == "" {
			c.UserID = st.UserID
		}
		c.mu.Unlock()
		return true
	}
	return false
}

func (c *Client) saveCachedAuth() {
	c.mu.RLock()
	st := authState{
		JellyfinURL: c.cfg.JellyfinURL,
		Token:       c.Token,
		UserID:      c.UserID,
	}
	c.mu.RUnlock()
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	if err := os.WriteFile(c.stateFilePath(), b, 0o600); err != nil {
		log.Printf("Failed to save auth_state.json: %v", err)
	}
}

func (c *Client) Authenticate(ctx context.Context) error {
	c.detectServerType(ctx)
	cfg := c.getCfg()
	switch cfg.Auth.Mode {
	case "api_key":
		if cfg.Auth.APIKey == "" {
			return fmt.Errorf("auth.mode='api_key' requires auth.api_key")
		}
		c.mu.Lock()
		c.Token = cfg.Auth.APIKey
		c.mu.Unlock()
		if c.UserID == "" {
			if err := c.resolveUserID(ctx); err != nil {
				return err
			}
		}
		return nil

	case "password", "quick_connect":
		if c.loadCachedAuth() {
			var me struct {
				ID   string `json:"Id"`
				Name string `json:"Name"`
			}
			if err := c.doJSON(ctx, http.MethodGet, "/Users/Me", nil, true, &me); err == nil && me.ID != "" {
				c.mu.Lock()
				c.UserID = me.ID
				c.mu.Unlock()
				log.Printf("Reused cached Jellyfin session for user %s", me.Name)
				return nil
			}
			c.mu.Lock()
			c.Token = ""
			c.mu.Unlock()
		}

		if cfg.Auth.Mode == "password" {
			if cfg.Auth.Username == "" {
				return fmt.Errorf("auth.mode='password' requires auth.username")
			}
			var res struct {
				AccessToken string `json:"AccessToken"`
				User        struct {
					ID   string `json:"Id"`
					Name string `json:"Name"`
				} `json:"User"`
			}
			err := c.doJSON(ctx, http.MethodPost, "/Users/AuthenticateByName", map[string]string{
				"Username": cfg.Auth.Username,
				"Pw":       cfg.Auth.Password,
			}, false, &res)
			if err != nil {
				return err
			}
			c.mu.Lock()
			c.Token = res.AccessToken
			c.UserID = res.User.ID
			c.mu.Unlock()
			c.saveCachedAuth()
			log.Printf("Authenticated as %s (%s)", res.User.Name, res.User.ID)
			return nil
		}

		// quick_connect
		var qc struct {
			Secret string `json:"Secret"`
			Code   string `json:"Code"`
		}
		if err := c.doJSON(ctx, http.MethodPost, "/QuickConnect/Initiate", nil, false, &qc); err != nil {
			return err
		}
		log.Printf("Quick Connect code: %s (enter in Jellyfin -> Quick Connect)", qc.Code)
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
			}
			var chk struct {
				Authenticated bool `json:"Authenticated"`
			}
			if err := c.doJSON(ctx, http.MethodGet, "/QuickConnect/Connect?Secret="+url.QueryEscape(qc.Secret), nil, false, &chk); err != nil {
				return err
			}
			if chk.Authenticated {
				break
			}
		}
		var res struct {
			AccessToken string `json:"AccessToken"`
			User        struct {
				ID   string `json:"Id"`
				Name string `json:"Name"`
			} `json:"User"`
		}
		if err := c.doJSON(ctx, http.MethodPost, "/Users/AuthenticateWithQuickConnect", map[string]string{
			"Secret": qc.Secret,
		}, false, &res); err != nil {
			return err
		}
		c.mu.Lock()
		c.Token = res.AccessToken
		c.UserID = res.User.ID
		c.mu.Unlock()
		c.saveCachedAuth()
		log.Printf("Quick Connect authenticated as %s", res.User.Name)
		return nil

	default:
		return fmt.Errorf("unsupported auth.mode: %s", cfg.Auth.Mode)
	}
}

func (c *Client) resolveUserID(ctx context.Context) error {
	var users []struct {
		ID   string `json:"Id"`
		Name string `json:"Name"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/Users", nil, true, &users); err != nil {
		return err
	}
	if len(users) == 0 {
		return fmt.Errorf("no Jellyfin users returned by /Users")
	}
	username := c.getCfg().Auth.Username
	if username != "" {
		for _, u := range users {
			if strings.EqualFold(u.Name, username) {
				c.mu.Lock()
				c.UserID = u.ID
				c.mu.Unlock()
				return nil
			}
		}
	}
	c.mu.Lock()
	c.UserID = users[0].ID
	c.mu.Unlock()
	log.Printf("Resolved Jellyfin user_id=%s (%s)", users[0].ID, users[0].Name)
	return nil
}

func (c *Client) WebSocketURL() (string, error) {
	cfg := c.getCfg()
	u, err := url.Parse(cfg.JellyfinURL)
	if err != nil {
		return "", err
	}
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	wsPath := "/socket"
	if c.isEmby() {
		wsPath = "/embywebsocket"
	}
	u.Path = strings.TrimRight(u.Path, "/") + wsPath
	q := url.Values{}
	c.mu.RLock()
	tok := c.Token
	c.mu.RUnlock()
	q.Set("api_key", tok)
	q.Set("deviceId", cfg.DeviceID)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (c *Client) RegisterCapabilities(ctx context.Context) error {
	cfg := c.getCfg()
	payload := map[string]any{
		"PlayableMediaTypes": []string{"Video", "Audio"},
		"SupportedCommands": []string{
			"Play",
			"PlayState",
			"PlayNext",
			"PlayMediaSource",
			"DisplayMessage",
			"SetAudioStreamIndex",
			"SetSubtitleStreamIndex",
		},
		"SupportsMediaControl":         true,
		"SupportsPersistentIdentifier": true,
	}
	if err := c.doJSON(ctx, http.MethodPost, "/Sessions/Capabilities/Full", payload, true, nil); err != nil {
		return err
	}
	log.Printf("Registered %s cast device '%s' (id=%s)", c.ServerType(), cfg.DeviceName, cfg.DeviceID)
	return nil
}

func (c *Client) GetPlaybackInfo(ctx context.Context, itemID, mediaSourceID string) (*PlaybackInfo, error) {
	c.mu.RLock()
	uid := c.UserID
	c.mu.RUnlock()
	q := url.Values{}
	if uid != "" {
		q.Set("UserId", uid)
	}
	if mediaSourceID != "" {
		q.Set("MediaSourceId", mediaSourceID)
	}
	path := fmt.Sprintf("/Items/%s/PlaybackInfo", url.PathEscape(itemID))
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	body := map[string]string{}
	if uid != "" {
		body["UserId"] = uid
	}
	var info PlaybackInfo
	if err := c.doJSON(ctx, http.MethodPost, path, body, true, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

func (c *Client) ResolveMediaTarget(itemID string, info *PlaybackInfo, mediaSourceID string, subtitleIndex *int) ResolvedMedia {
	cfg := c.getCfg()
	var chosen *MediaSource
	if info != nil && len(info.MediaSources) > 0 {
		if mediaSourceID != "" {
			for i := range info.MediaSources {
				if info.MediaSources[i].ID == mediaSourceID {
					chosen = &info.MediaSources[i]
					break
				}
			}
		}
		if chosen == nil {
			chosen = &info.MediaSources[0]
		}
	}

	resolvedSourceID := itemID
	if chosen != nil && chosen.ID != "" {
		resolvedSourceID = chosen.ID
	} else if mediaSourceID != "" {
		resolvedSourceID = mediaSourceID
	}

	var remotePath string
	if chosen != nil {
		remotePath = chosen.Path
	}

	var mappedVideo string
	if cfg.PreferSMBOverHTTP && remotePath != "" {
		mappedVideo = config.MapMediaPath(remotePath, cfg.PathMappings)
	}

	var mappedSub string
	if chosen != nil && subtitleIndex != nil && *subtitleIndex >= 0 {
		for _, s := range chosen.MediaStreams {
			if s.Type == "Subtitle" && s.Index == *subtitleIndex {
				if s.IsExternal && s.Path != "" {
					mappedSub = config.MapMediaPath(s.Path, cfg.PathMappings)
				}
				break
			}
		}
	}

	if mappedVideo != "" {
		return ResolvedMedia{
			ItemID:        itemID,
			MediaSourceID: resolvedSourceID,
			TargetPath:    mappedVideo,
			SubtitlePath:  mappedSub,
			IsLocal:       true,
			PlayMethod:    "DirectPlay",
		}
	}

	c.mu.RLock()
	tok := c.Token
	c.mu.RUnlock()
	q := url.Values{}
	q.Set("static", "true")
	q.Set("MediaSourceId", resolvedSourceID)
	q.Set("api_key", tok)
	streamPath := c.apiPath(fmt.Sprintf("/Videos/%s/stream", url.PathEscape(itemID)))
	streamURL := fmt.Sprintf("%s%s?%s", cfg.JellyfinURL, streamPath, q.Encode())
	return ResolvedMedia{
		ItemID:        itemID,
		MediaSourceID: resolvedSourceID,
		TargetPath:    streamURL,
		SubtitlePath:  mappedSub,
		IsLocal:       false,
		PlayMethod:    "DirectStream",
	}
}

func (c *Client) ReportPlaying(ctx context.Context, itemID, mediaSourceID, playSessionID string, posSec float64, paused bool, playMethod, playlistItemID string, queue []QueueEntry) error {
	return c.reportState(ctx, "/Sessions/Playing", itemID, mediaSourceID, playSessionID, posSec, paused, playMethod, playlistItemID, queue)
}

func (c *Client) ReportProgress(ctx context.Context, itemID, mediaSourceID, playSessionID string, posSec float64, paused bool, playMethod, playlistItemID string, queue []QueueEntry) error {
	return c.reportState(ctx, "/Sessions/Playing/Progress", itemID, mediaSourceID, playSessionID, posSec, paused, playMethod, playlistItemID, queue)
}

func (c *Client) reportState(ctx context.Context, endpoint, itemID, mediaSourceID, playSessionID string, posSec float64, paused bool, playMethod, playlistItemID string, queue []QueueEntry) error {
	ticks := int64(posSec * TicksPerSecond)
	if ticks < 0 {
		ticks = 0
	}
	if playMethod == "" {
		playMethod = "DirectPlay"
	}
	payload := map[string]any{
		"ItemId":        itemID,
		"MediaSourceId": mediaSourceID,
		"PlaySessionId": playSessionID,
		"PositionTicks": ticks,
		"IsPaused":      paused,
		"CanSeek":       true,
		"PlayMethod":    playMethod,
	}
	if playlistItemID != "" {
		payload["PlaylistItemId"] = playlistItemID
	}
	if len(queue) > 0 {
		payload["NowPlayingQueue"] = queue
	}
	return c.doJSON(ctx, http.MethodPost, endpoint, payload, true, nil)
}

func (c *Client) ReportStopped(ctx context.Context, itemID, mediaSourceID, playSessionID string, posSec float64, playlistItemID string) error {
	ticks := int64(posSec * TicksPerSecond)
	if ticks < 0 {
		ticks = 0
	}
	payload := map[string]any{
		"ItemId":        itemID,
		"MediaSourceId": mediaSourceID,
		"PlaySessionId": playSessionID,
		"PositionTicks": ticks,
	}
	if playlistItemID != "" {
		payload["PlaylistItemId"] = playlistItemID
	}
	return c.doJSON(ctx, http.MethodPost, "/Sessions/Playing/Stopped", payload, true, nil)
}
