package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

type StatusResponse struct {
	OK            bool    `json:"ok"`
	State         string  `json:"state"`
	Path          string  `json:"path"`
	PositionSec   float64 `json:"positionSec"`
	DurationSec   float64 `json:"durationSec"`
	Paused        bool    `json:"paused"`
	Ended         bool    `json:"ended"`
	PlaylistIndex int     `json:"playlistIndex"`
	PlaylistCount int     `json:"playlistCount"`
	AutoAdvance   bool    `json:"autoAdvance"`
}

type VeyraClient struct {
	mu        sync.RWMutex
	pipeName  string
	pipePath  string
	veyraExe  string
	extraArgs []string
}

func NewVeyraClient(pipeName, veyraExe string, extraArgs []string) *VeyraClient {
	c := &VeyraClient{}
	c.UpdateConfig(pipeName, veyraExe, extraArgs)
	return c
}

func (c *VeyraClient) UpdateConfig(pipeName, veyraExe string, extraArgs []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if strings.TrimSpace(pipeName) == "" {
		pipeName = "veyra-qml-ipc"
	}
	c.pipeName = pipeName
	c.pipePath = `\\.\pipe\` + pipeName
	c.veyraExe = veyraExe
	c.extraArgs = append([]string(nil), extraArgs...)
}

func (c *VeyraClient) send(ctx context.Context, payload map[string]any) (map[string]any, error) {
	c.mu.RLock()
	pipePath := c.pipePath
	c.mu.RUnlock()

	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	conn, err := winio.DialPipeContext(dialCtx, pipePath)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	if _, err := conn.Write(data); err != nil {
		return nil, err
	}

	reader := bufio.NewReader(conn)
	line, err := reader.ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return nil, err
	}
	var res map[string]any
	if err := json.Unmarshal(line, &res); err != nil {
		return nil, err
	}
	return res, nil
}

func (c *VeyraClient) Ping(ctx context.Context) bool {
	res, err := c.send(ctx, map[string]any{"cmd": "ping"})
	if err != nil {
		return false
	}
	ok, _ := res["ok"].(bool)
	return ok
}

func (c *VeyraClient) EnsureRunning(ctx context.Context, timeout time.Duration) error {
	if c.Ping(ctx) {
		return nil
	}
	c.mu.RLock()
	exe := c.veyraExe
	pipeName := c.pipeName
	pipePath := c.pipePath
	extra := append([]string(nil), c.extraArgs...)
	c.mu.RUnlock()

	if exe == "" {
		return fmt.Errorf("Veyra is not running and 'veyra_exe' is not configured")
	}
	info, err := os.Stat(exe)
	if err != nil || info.IsDir() {
		return fmt.Errorf("Veyra executable not found: %s", exe)
	}

	args := append([]string(nil), extra...)
	hasIPC := false
	for _, a := range args {
		if a == "--ipc-name" || strings.HasPrefix(a, "--ipc-name=") {
			hasIPC = true
			break
		}
	}
	if !hasIPC {
		args = append(args, "--ipc-name", pipeName)
	}

	log.Printf("Launching Veyra: %s %v", exe, args)
	cmd := exec.Command(exe, args...)
	cmd.Dir = filepath.Dir(exe)
	cmd.SysProcAttr = &windows.SysProcAttr{
		CreationFlags: windows.DETACHED_PROCESS,
	}
	env := os.Environ()
	env = ensureEnvDefault(env, "TMP", `F:\tmp`)
	env = ensureEnvDefault(env, "TEMP", `F:\tmp`)
	cmd.Env = env

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to launch Veyra: %w", err)
	}

	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if c.Ping(ctx) {
			log.Printf("Veyra IPC pipe ready: %s", pipePath)
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return fmt.Errorf("timed out waiting for Veyra IPC pipe '%s'", pipeName)
}

func ensureEnvDefault(env []string, key, def string) []string {
	prefix := strings.ToUpper(key) + "="
	for _, e := range env {
		if strings.HasPrefix(strings.ToUpper(e), prefix) {
			return env
		}
	}
	return append(env, key+"="+def)
}

func (c *VeyraClient) OpenMedia(ctx context.Context, path string, startPosSec float64, subtitlePath string, activate bool) error {
	if err := c.EnsureRunning(ctx, 20*time.Second); err != nil {
		return err
	}
	req := map[string]any{
		"cmd":      "open",
		"path":     path,
		"activate": activate,
	}
	if startPosSec >= 0 {
		req["startPositionSec"] = startPosSec
	}
	if subtitlePath != "" {
		req["subtitlePath"] = subtitlePath
	}
	res, err := c.send(ctx, req)
	if err != nil {
		return err
	}
	if ok, _ := res["ok"].(bool); !ok {
		return fmt.Errorf("IPC open failed: %v", res)
	}
	return nil
}

func (c *VeyraClient) Pause(ctx context.Context) error {
	_, err := c.send(ctx, map[string]any{"cmd": "pause"})
	return err
}

func (c *VeyraClient) Resume(ctx context.Context) error {
	_, err := c.send(ctx, map[string]any{"cmd": "resume"})
	return err
}

func (c *VeyraClient) TogglePause(ctx context.Context) error {
	_, err := c.send(ctx, map[string]any{"cmd": "toggle_pause"})
	return err
}

func (c *VeyraClient) Stop(ctx context.Context) error {
	_, err := c.send(ctx, map[string]any{"cmd": "stop"})
	return err
}

func (c *VeyraClient) Seek(ctx context.Context, posSec float64) error {
	if posSec < 0 {
		posSec = 0
	}
	_, err := c.send(ctx, map[string]any{"cmd": "seek", "positionSec": posSec})
	return err
}

func (c *VeyraClient) Status(ctx context.Context) (*StatusResponse, error) {
	res, err := c.send(ctx, map[string]any{"cmd": "status"})
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(res)
	if err != nil {
		return nil, err
	}
	var st StatusResponse
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func (c *VeyraClient) PlaylistClear(ctx context.Context) error {
	_, err := c.send(ctx, map[string]any{"cmd": "playlist_clear"})
	return err
}

func (c *VeyraClient) PlaylistSet(ctx context.Context, paths []string, autoAdvance, clear bool) error {
	_, err := c.send(ctx, map[string]any{
		"cmd":         "playlist_set",
		"paths":       paths,
		"autoAdvance": autoAdvance,
		"clear":       clear,
	})
	return err
}
