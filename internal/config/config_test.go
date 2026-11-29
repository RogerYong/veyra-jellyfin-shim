package config

import "testing"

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
