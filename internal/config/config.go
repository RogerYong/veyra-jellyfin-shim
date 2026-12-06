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

type ServerConfig struct {
	Name         string        `json:"name"`
	ServerType   string        `json:"server_type"` // "auto" | "jellyfin" | "emby"
	URL          string        `json:"url"`
	ServerURL    string        `json:"server_url"`
	JellyfinURL  string        `json:"jellyfin_url"`
	Auth         AuthConfig    `json:"auth"`
	DeviceName   string        `json:"device_name"`
	DeviceID     string        `json:"device_id"`
	PathMappings []PathMapping `json:"path_mappings"`
}

type ShimConfig struct {
	ServerType          string         `json:"server_type"` // "auto" | "jellyfin" | "emby"
	ServerURL           string         `json:"server_url"`  // optional alias for jellyfin_url
	JellyfinURL         string         `json:"jellyfin_url"`
	Auth                AuthConfig     `json:"auth"`
	DeviceName          string         `json:"device_name"`
	DeviceID            string         `json:"device_id"`
	ClientName          string         `json:"client_name"`
	ClientVersion       string         `json:"client_version"`
	VeyraExe            string         `json:"veyra_exe"`
	VeyraArgs           []string       `json:"veyra_args"`
	IPCPipeName         string         `json:"ipc_pipe_name"`
	PreferSMBOverHTTP   bool           `json:"prefer_smb_over_http"`
	ProgressIntervalSec float64        `json:"progress_interval_sec"`
	Tray                bool           `json:"tray"`
	PathMappings        []PathMapping  `json:"path_mappings"`
	Servers             []ServerConfig `json:"servers,omitempty"`
	ConfigDir           string         `json:"-"`
	Name                string         `json:"-"`
	StateKey            string         `json:"-"`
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
		ServerType: "auto",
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

	cfg.ServerType = strings.ToLower(strings.TrimSpace(cfg.ServerType))
	if cfg.ServerType == "" {
		cfg.ServerType = "auto"
	}
	switch cfg.ServerType {
	case "auto", "jellyfin", "emby":
	default:
		return nil, fmt.Errorf("config.json invalid 'server_type': %q (must be 'auto', 'jellyfin', or 'emby')", cfg.ServerType)
	}

	cfg.ServerURL = strings.TrimRight(strings.TrimSpace(cfg.ServerURL), "/")
	cfg.JellyfinURL = strings.TrimRight(strings.TrimSpace(cfg.JellyfinURL), "/")
	if cfg.JellyfinURL == "" && cfg.ServerURL != "" {
		cfg.JellyfinURL = cfg.ServerURL
	}
	if len(cfg.Servers) == 0 && cfg.JellyfinURL == "" {
		return nil, fmt.Errorf("config.json missing 'jellyfin_url' (or 'server_url' / 'servers')")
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

	cfg.PathMappings = cleanPathMappings(cfg.PathMappings)

	for i := range cfg.Servers {
		s := &cfg.Servers[i]
		s.Name = strings.TrimSpace(s.Name)
		s.ServerType = strings.ToLower(strings.TrimSpace(s.ServerType))
		if s.ServerType == "" {
			s.ServerType = "auto"
		}
		switch s.ServerType {
		case "auto", "jellyfin", "emby":
		default:
			return nil, fmt.Errorf("config.json servers[%d] invalid 'server_type': %q (must be 'auto', 'jellyfin', or 'emby')", i, s.ServerType)
		}
		s.URL = strings.TrimRight(strings.TrimSpace(s.URL), "/")
		s.ServerURL = strings.TrimRight(strings.TrimSpace(s.ServerURL), "/")
		s.JellyfinURL = strings.TrimRight(strings.TrimSpace(s.JellyfinURL), "/")
		if s.URL == "" {
			if s.JellyfinURL != "" {
				s.URL = s.JellyfinURL
			} else {
				s.URL = s.ServerURL
			}
		}
		if s.URL == "" {
			return nil, fmt.Errorf("config.json servers[%d] missing 'url'", i)
		}
		s.Auth.Mode = strings.ToLower(strings.TrimSpace(s.Auth.Mode))
		if s.Auth.Mode == "" {
			s.Auth.Mode = "api_key"
		}
		s.Auth.APIKey = strings.TrimSpace(s.Auth.APIKey)
		s.Auth.UserID = strings.TrimSpace(s.Auth.UserID)
		s.Auth.Username = strings.TrimSpace(s.Auth.Username)
		s.DeviceName = strings.TrimSpace(s.DeviceName)
		s.DeviceID = strings.TrimSpace(s.DeviceID)
		s.PathMappings = cleanPathMappings(s.PathMappings)
	}
	return cfg, nil
}

func cleanPathMappings(in []PathMapping) []PathMapping {
	cleaned := make([]PathMapping, 0, len(in))
	for _, m := range in {
		from := strings.TrimSpace(m.From)
		to := strings.TrimSpace(m.To)
		if from != "" && to != "" {
			cleaned = append(cleaned, PathMapping{From: from, To: to})
		}
	}
	return cleaned
}

func sanitizeStateKey(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "_")
}

// ExpandServers returns one ShimConfig per configured server.
// For legacy single-server configs (len(Servers) == 0), it returns [c] unchanged.
func (c *ShimConfig) ExpandServers() []*ShimConfig {
	if len(c.Servers) == 0 {
		if c.Name == "" {
			if c.ServerType == "emby" {
				c.Name = "Emby"
			} else {
				c.Name = "Jellyfin"
			}
		}
		return []*ShimConfig{c}
	}
	out := make([]*ShimConfig, 0, len(c.Servers))
	multi := len(c.Servers) > 1
	for i, s := range c.Servers {
		clone := *c
		clone.Servers = nil
		clone.ServerType = s.ServerType
		clone.ServerURL = s.URL
		clone.JellyfinURL = s.URL
		clone.Auth = s.Auth
		if s.DeviceName != "" {
			clone.DeviceName = s.DeviceName
		}
		if s.DeviceID != "" {
			clone.DeviceID = s.DeviceID
		} else if multi {
			suffix := s.ServerType
			if suffix == "" || suffix == "auto" {
				suffix = fmt.Sprintf("s%d", i+1)
			}
			clone.DeviceID = fmt.Sprintf("%s-%s", c.DeviceID, suffix)
		}
		if len(s.PathMappings) > 0 {
			clone.PathMappings = s.PathMappings
		}
		label := s.Name
		if label == "" {
			switch s.ServerType {
			case "emby":
				label = "Emby"
			case "jellyfin":
				label = "Jellyfin"
			default:
				label = fmt.Sprintf("Server%d", i+1)
			}
		}
		clone.Name = label
		if multi {
			key := sanitizeStateKey(clone.DeviceID)
			if key == "" {
				key = fmt.Sprintf("server_%d", i+1)
			}
			clone.StateKey = key
		}
		out = append(out, &clone)
	}
	return out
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
