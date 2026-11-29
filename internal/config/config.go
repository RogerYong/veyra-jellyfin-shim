package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type PathMapping struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type AuthConfig struct {
	Mode     string `json:"mode"`
	APIKey   string `json:"api_key"`
	UserID   string `json:"user_id"`
	Username string `json:"username"`
	Password string `json:"password"`
}

type ShimConfig struct {
	JellyfinURL         string        `json:"jellyfin_url"`
	Auth                AuthConfig    `json:"auth"`
	DeviceName          string        `json:"device_name"`
	DeviceID            string        `json:"device_id"`
	ClientName          string        `json:"client_name"`
	ClientVersion       string        `json:"client_version"`
	VeyraExe            string        `json:"veyra_exe"`
	VeyraArgs           []string      `json:"veyra_args"`
	IPCPipeName         string        `json:"ipc_pipe_name"`
	PreferSMBOverHTTP   bool          `json:"prefer_smb_over_http"`
	ProgressIntervalSec float64       `json:"progress_interval_sec"`
	Tray                bool          `json:"tray"`
	PathMappings        []PathMapping `json:"path_mappings"`
	ConfigDir           string        `json:"-"`
}

func defaultHostname() string {
	h, err := os.Hostname()
	if err != nil || strings.TrimSpace(h) == "" {
		return "Windows"
	}
	return strings.TrimSpace(h)
}

func LoadConfig(path string) (*ShimConfig, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	rawBytes, err := os.ReadFile(absPath)
	if err != nil {
		return nil, err
	}

	host := defaultHostname()
	cfg := &ShimConfig{
		Auth: AuthConfig{
			Mode: "api_key",
		},
		DeviceName:          fmt.Sprintf("Veyra (%s)", host),
		DeviceID:            fmt.Sprintf("veyra-shim-%s", strings.ToLower(host)),
		ClientName:          "Veyra",
		ClientVersion:       "2.2.2",
		IPCPipeName:         "veyra-qml-ipc",
		PreferSMBOverHTTP:   true,
		ProgressIntervalSec: 2.0,
		Tray:                true,
		ConfigDir:           filepath.Dir(absPath),
	}

	if err := json.Unmarshal(rawBytes, cfg); err != nil {
		return nil, err
	}

	cfg.JellyfinURL = strings.TrimRight(strings.TrimSpace(cfg.JellyfinURL), "/")
	if cfg.JellyfinURL == "" {
		return nil, fmt.Errorf("config.json missing 'jellyfin_url'")
	}
	cfg.Auth.Mode = strings.ToLower(strings.TrimSpace(cfg.Auth.Mode))
	if cfg.Auth.Mode == "" {
		cfg.Auth.Mode = "api_key"
	}
	cfg.Auth.APIKey = strings.TrimSpace(cfg.Auth.APIKey)
	cfg.Auth.UserID = strings.TrimSpace(cfg.Auth.UserID)
	cfg.Auth.Username = strings.TrimSpace(cfg.Auth.Username)

	cfg.DeviceName = strings.TrimSpace(cfg.DeviceName)
	cfg.DeviceID = strings.TrimSpace(cfg.DeviceID)
	cfg.ClientName = strings.TrimSpace(cfg.ClientName)
	cfg.ClientVersion = strings.TrimSpace(cfg.ClientVersion)
	cfg.VeyraExe = strings.TrimSpace(cfg.VeyraExe)
	cfg.IPCPipeName = strings.TrimSpace(cfg.IPCPipeName)
	if cfg.IPCPipeName == "" {
		cfg.IPCPipeName = "veyra-qml-ipc"
	}
	if cfg.ProgressIntervalSec < 0.5 {
		cfg.ProgressIntervalSec = 0.5
	}

	cleaned := make([]PathMapping, 0, len(cfg.PathMappings))
	for _, m := range cfg.PathMappings {
		from := strings.TrimSpace(m.From)
		to := strings.TrimSpace(m.To)
		if from != "" && to != "" {
			cleaned = append(cleaned, PathMapping{From: from, To: to})
		}
	}
	cfg.PathMappings = cleaned
	return cfg, nil
}

func normalizeRemotePrefix(prefix string) string {
	p := strings.ReplaceAll(strings.TrimSpace(prefix), "\\", "/")
	if len(p) > 1 && !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

func MapMediaPath(remotePath string, mappings []PathMapping) string {
	if strings.TrimSpace(remotePath) == "" || len(mappings) == 0 {
		return ""
	}
	normalizedRemote := strings.ReplaceAll(strings.TrimSpace(remotePath), "\\", "/")

	sorted := make([]PathMapping, len(mappings))
	copy(sorted, mappings)
	sort.SliceStable(sorted, func(i, j int) bool {
		return len(normalizeRemotePrefix(sorted[i].From)) > len(normalizeRemotePrefix(sorted[j].From))
	})

	for _, m := range sorted {
		src := normalizeRemotePrefix(m.From)
		if src == "" {
			continue
		}
		srcNoSlash := strings.TrimRight(src, "/")
		if normalizedRemote == srcNoSlash || strings.HasPrefix(normalizedRemote, src) {
			rel := ""
			if strings.HasPrefix(normalizedRemote, src) {
				rel = normalizedRemote[len(src):]
			}
			relWin := strings.ReplaceAll(strings.TrimLeft(rel, "/"), "/", "\\")
			target := strings.ReplaceAll(strings.TrimSpace(m.To), "/", "\\")
			if relWin != "" && !strings.HasSuffix(target, "\\") {
				target += "\\"
			}
			return target + relWin
		}
	}
	return ""
}
