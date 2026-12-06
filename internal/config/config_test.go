package config

import (
	"os"
	"testing"
)

func TestMapMediaPathLongestPrefixAndSlashes(t *testing.T) {
	mappings := []PathMapping{
		{From: "/media/", To: `Z:\`},
		{From: "/media/4k/", To: `\\192.168.1.10\uhd`},
	}

	got1 := MapMediaPath("/media/tv/Better.Call.Saul/S01E01.mp4", mappings)
	if got1 != `Z:\tv\Better.Call.Saul\S01E01.mp4` {
		t.Fatalf("got %q", got1)
	}

	got2 := MapMediaPath("/media/4k/Movie/film.mkv", mappings)
	if got2 != `\\192.168.1.10\uhd\Movie\film.mkv` {
		t.Fatalf("got %q", got2)
	}

	got3 := MapMediaPath("/other/path/video.mkv", mappings)
	if got3 != "" {
		t.Fatalf("expected empty, got %q", got3)
	}
}

func TestLoadConfigServerTypeAndAlias(t *testing.T) {
	dir := t.TempDir()
	p := dir + "/config.emby.json"
	raw := `{"server_type":"emby","server_url":"http://192.168.1.9:8097/","auth":{"mode":"api_key","api_key":"abc"}}`
	if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(p)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if cfg.ServerType != "emby" {
		t.Fatalf("expected server_type=emby, got %q", cfg.ServerType)
	}
	if cfg.JellyfinURL != "http://192.168.1.9:8097" {
		t.Fatalf("expected normalized URL, got %q", cfg.JellyfinURL)
	}
}

func TestLoadConfigMultiServerExpand(t *testing.T) {
	dir := t.TempDir()
	p := dir + "/config.json"
	raw := `{
		"device_name": "Veyra (ZenDesktop)",
		"device_id": "veyra-shim-zendesktop",
		"path_mappings": [{"from": "/downloads/", "to": "Z:\\rogerMedia\\"}],
		"servers": [
			{"name": "Jellyfin", "server_type": "jellyfin", "url": "http://192.168.1.9:8096", "device_id": "veyra-shim-zendesktop", "auth": {"mode": "password", "username": "roger", "password": "p1"}},
			{"name": "Emby", "server_type": "emby", "url": "http://192.168.1.9:8097/", "device_id": "veyra-shim-zendesktop-emby", "auth": {"mode": "password", "username": "Roger", "password": "p2"}}
		]
	}`
	if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(p)
	if err != nil {
		t.Fatalf("LoadConfig multi-server failed: %v", err)
	}
	expanded := cfg.ExpandServers()
	if len(expanded) != 2 {
		t.Fatalf("expected 2 servers, got %d", len(expanded))
	}
	if expanded[0].ServerType != "jellyfin" || expanded[0].JellyfinURL != "http://192.168.1.9:8096" || expanded[0].StateKey != "veyra-shim-zendesktop" {
		t.Fatalf("unexpected server[0]: %+v", expanded[0])
	}
	if expanded[1].ServerType != "emby" || expanded[1].JellyfinURL != "http://192.168.1.9:8097" || expanded[1].StateKey != "veyra-shim-zendesktop-emby" {
		t.Fatalf("unexpected server[1]: %+v", expanded[1])
	}
	if len(expanded[1].PathMappings) != 1 || expanded[1].PathMappings[0].From != "/downloads/" {
		t.Fatalf("expected inherited path_mappings, got %+v", expanded[1].PathMappings)
	}
}
