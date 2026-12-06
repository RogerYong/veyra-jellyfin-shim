package jellyfin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RogerYong/veyra-jellyfin-shim/internal/config"
)

func TestResolveMediaTargetMappedAndFallback(t *testing.T) {
	cfg := &config.ShimConfig{
		JellyfinURL:       "http://192.168.1.10:8096",
		PreferSMBOverHTTP: true,
		PathMappings: []config.PathMapping{
			{From: "/media/", To: `Z:\`},
		},
	}
	c := NewClient(cfg)
	c.Token = "test-token"

	subIdx := 2
	mappedInfo := &PlaybackInfo{
		MediaSources: []MediaSource{
			{
				ID:   "ms1",
				Path: "/media/tv/Show/S01E01.mp4",
				MediaStreams: []MediaStream{
					{
						Type:       "Subtitle",
						Index:      2,
						IsExternal: true,
						Path:       "/media/tv/Show/S01E01.chs.srt",
					},
				},
			},
		},
	}
	resLocal := c.ResolveMediaTarget("item1", mappedInfo, "", &subIdx)
	if !resLocal.IsLocal || resLocal.PlayMethod != "DirectPlay" {
		t.Fatalf("expected DirectPlay local, got %+v", resLocal)
	}
	if resLocal.TargetPath != `Z:\tv\Show\S01E01.mp4` {
		t.Fatalf("unexpected target path: %s", resLocal.TargetPath)
	}
	if resLocal.SubtitlePath != `Z:\tv\Show\S01E01.chs.srt` {
		t.Fatalf("unexpected subtitle path: %s", resLocal.SubtitlePath)
	}

	unmappedInfo := &PlaybackInfo{
		MediaSources: []MediaSource{
			{
				ID:   "ms2",
				Path: "/unmapped/library/clip.mkv",
			},
		},
	}
	resHTTP := c.ResolveMediaTarget("item2", unmappedInfo, "", nil)
	if resHTTP.IsLocal || resHTTP.PlayMethod != "DirectStream" {
		t.Fatalf("expected DirectStream HTTP, got %+v", resHTTP)
	}
	want := "http://192.168.1.10:8096/Videos/item2/stream?MediaSourceId=ms2&api_key=test-token&static=true"
	if resHTTP.TargetPath != want {
		t.Fatalf("got %q, want %q", resHTTP.TargetPath, want)
	}
}

func TestEmbyEndpointsHeadersAndAutoDetect(t *testing.T) {
	var sawEmbyUsers bool
	var sawEmbyToken string
	var sawEmbyAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/System/Info/Public":
			_, _ = w.Write([]byte(`{"ProductName":"Emby Server","Version":"4.10.3.0"}`))
		case "/emby/Users":
			sawEmbyUsers = true
			sawEmbyToken = r.Header.Get("X-Emby-Token")
			sawEmbyAuth = r.Header.Get("X-Emby-Authorization")
			_, _ = w.Write([]byte(`[{"Id":"u1","Name":"Roger"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := &config.ShimConfig{
		ServerType:  "auto",
		JellyfinURL: srv.URL,
		DeviceName:  "Veyra (Test)",
		DeviceID:    "veyra-test",
		ClientName:  "Veyra",
		ClientVersion: "2.2.2",
		Auth: config.AuthConfig{
			Mode:   "api_key",
			APIKey: "emby-secret",
		},
	}
	c := NewClient(cfg)
	if err := c.Authenticate(context.Background()); err != nil {
		t.Fatalf("Authenticate failed: %v", err)
	}
	if c.ServerType() != "emby" {
		t.Fatalf("expected auto-detected emby, got %q", c.ServerType())
	}
	if !sawEmbyUsers || sawEmbyToken != "emby-secret" || !strings.Contains(sawEmbyAuth, `Token="emby-secret"`) {
		t.Fatalf("unexpected Emby headers/path: users=%v token=%q auth=%q", sawEmbyUsers, sawEmbyToken, sawEmbyAuth)
	}
	wsURL, err := c.WebSocketURL()
	if err != nil {
		t.Fatalf("WebSocketURL failed: %v", err)
	}
	if !strings.Contains(wsURL, "/embywebsocket?") {
		t.Fatalf("expected /embywebsocket in %q", wsURL)
	}
	res := c.ResolveMediaTarget("313", &PlaybackInfo{MediaSources: []MediaSource{{ID: "ms313", Path: "/unmapped/a.mp4"}}}, "", nil)
	if !strings.Contains(res.TargetPath, "/emby/Videos/313/stream?") {
		t.Fatalf("expected /emby/Videos/313/stream in %q", res.TargetPath)
	}
}
