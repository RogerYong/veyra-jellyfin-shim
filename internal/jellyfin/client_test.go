package jellyfin

import (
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
