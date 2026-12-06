package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"fyne.io/systray"
	"github.com/RogerYong/veyra-jellyfin-shim/internal/bridge"
	"github.com/RogerYong/veyra-jellyfin-shim/internal/config"
	"github.com/RogerYong/veyra-jellyfin-shim/internal/ipc"
	"github.com/RogerYong/veyra-jellyfin-shim/internal/jellyfin"
	"golang.org/x/sys/windows"
)

func setupLogging() {
	log.SetFlags(log.LstdFlags)
	if _, err := os.Stderr.Stat(); err != nil {
		_ = os.MkdirAll(`F:\tmp`, 0o755)
		if f, err := os.OpenFile(`F:\tmp\veyra-jellyfin-shim.log`, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
			log.SetOutput(f)
		}
	}
}

func resolveConfigPath(flagPath string) string {
	if flagPath != "" {
		return flagPath
	}
	if _, err := os.Stat("config.json"); err == nil {
		return "config.json"
	}
	if exe, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(exe), "config.json")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return "config.json"
}

func spawnDetachedSelf(cfgDir string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, os.Args[1:]...)
	cmd.Dir = cfgDir
	cmd.SysProcAttr = &windows.SysProcAttr{
		CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP,
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	log.Printf("Spawned restarted shim PID=%d", cmd.Process.Pid)
	return nil
}

func main() {
	setupLogging()

	var cfgFlag string
	var noTray bool
	flag.StringVar(&cfgFlag, "c", "", "Path to config.json")
	flag.StringVar(&cfgFlag, "config", "", "Path to config.json")
	flag.BoolVar(&noTray, "no-tray", false, "Run headless without system tray icon")
	flag.Parse()

	cfgPath, err := filepath.Abs(resolveConfigPath(cfgFlag))
	if err != nil {
		log.Fatalf("Invalid config path: %v", err)
	}
	lock, acquired, err := acquireSingleInstance(cfgPath)
	if err != nil {
		log.Printf("Single-instance mutex error (continuing): %v", err)
	} else if !acquired {
		log.Printf("Another instance is already running for %s; exiting", cfgPath)
		return
	}
	defer lock.Release()

	cfg, err := config.LoadConfig(cfgPath)
	if err != nil {
		log.Fatalf("Failed to load config (%s): %v", cfgPath, err)
	}
	serverCfgs := cfg.ExpandServers()

	veyra := ipc.NewVeyraClient(cfg.IPCPipeName, cfg.VeyraExe, cfg.VeyraArgs)
	bridges := make([]*bridge.Bridge, len(serverCfgs))
	for i, sc := range serverCfgs {
		jf := jellyfin.NewClient(sc)
		bridges[i] = bridge.New(sc, jf, veyra, nil)
	}

	wireTakeover := func(ctx context.Context) {
		if len(bridges) <= 1 {
			return
		}
		for i := range bridges {
			idx := i
			bridges[idx].SetOnBeforePlay(func() {
				for j := range bridges {
					if j != idx {
						bridges[j].YieldSession(ctx)
					}
				}
			})
		}
	}

	if !cfg.Tray || noTray {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		wireTakeover(ctx)
		var wg sync.WaitGroup
		for i, br := range bridges {
			wg.Add(1)
			go func(label string, b *bridge.Bridge) {
				defer wg.Done()
				if err := b.Run(ctx); err != nil && ctx.Err() == nil {
					log.Printf("[%s] Bridge error: %v", label, err)
				}
			}(serverCfgs[i].Name, br)
		}
		wg.Wait()
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	wireTakeover(ctx)
	done := make(chan struct{})

	trayTitle := "Veyra Cast Shim"
	if len(serverCfgs) == 1 {
		if serverCfgs[0].ServerType == "emby" {
			trayTitle = "Veyra Emby Shim"
		} else {
			trayTitle = "Veyra Jellyfin Shim"
		}
	}

	systray.Run(func() {
		systray.SetIcon(makeTrayIconICO())
		systray.SetTitle(trayTitle)
		systray.SetTooltip(trayTitle + " — Starting...")

		mStatus := systray.AddMenuItem("Starting...", "Connection status")
		mStatus.Disable()
		systray.AddSeparator()
		mPlayPause := systray.AddMenuItem("Play / Pause", "Toggle playback")
		mStop := systray.AddMenuItem("Stop", "Stop playback")
		systray.AddSeparator()
		mReload := systray.AddMenuItem("Reload Config", "Reload config.json without restarting")
		mRestart := systray.AddMenuItem("Restart", "Restart shim process")
		mQuit := systray.AddMenuItem("Quit", "Exit shim")

		var statusMu sync.Mutex
		statuses := make([]string, len(serverCfgs))
		for i := range statuses {
			statuses[i] = "Starting..."
		}
		refreshStatus := func() {
			statusMu.Lock()
			var text string
			if len(serverCfgs) == 1 {
				text = statuses[0]
			} else {
				parts := make([]string, len(serverCfgs))
				for i, sc := range serverCfgs {
					s := statuses[i]
					if strings.HasPrefix(s, "Connected:") {
						s = "Connected"
					}
					parts[i] = sc.Name + ": " + s
				}
				text = strings.Join(parts, " | ")
			}
			statusMu.Unlock()
			mStatus.SetTitle(text)
			systray.SetTooltip(trayTitle + " — " + text)
		}

		for i, br := range bridges {
			idx := i
			br.SetOnStateChange(func(text string) {
				statusMu.Lock()
				statuses[idx] = text
				statusMu.Unlock()
				refreshStatus()
			})
		}

		go func() {
			defer close(done)
			var wg sync.WaitGroup
			for i, br := range bridges {
				wg.Add(1)
				go func(idx int, label string, b *bridge.Bridge) {
					defer wg.Done()
					if err := b.Run(ctx); err != nil && ctx.Err() == nil {
						log.Printf("[%s] Bridge error: %v", label, err)
						statusMu.Lock()
						statuses[idx] = "Error: " + err.Error()
						statusMu.Unlock()
						refreshStatus()
					}
				}(i, serverCfgs[i].Name, br)
			}
			wg.Wait()
		}()

		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-mPlayPause.ClickedCh:
					go func() { _ = veyra.TogglePause(ctx) }()
				case <-mStop.ClickedCh:
					go func() {
						for _, b := range bridges {
							b.StopPlayback(ctx)
						}
					}()
				case <-mReload.ClickedCh:
					newRoot, err := config.LoadConfig(cfgPath)
					if err != nil {
						log.Printf("Reload config failed: %v", err)
						mStatus.SetTitle("Reload failed: " + err.Error())
						continue
					}
					newExpanded := newRoot.ExpandServers()
					for i, b := range bridges {
						if i < len(newExpanded) {
							b.UpdateConfig(newExpanded[i])
						}
					}
					log.Printf("Reloaded config from %s (%d server(s))", cfgPath, len(newExpanded))
				case <-mRestart.ClickedCh:
					log.Printf("Tray requested Restart")
					cancel()
					select {
					case <-done:
					case <-time.After(3 * time.Second):
					}
					lock.Release()
					if err := spawnDetachedSelf(filepath.Dir(cfgPath)); err != nil {
						log.Printf("Restart spawn failed: %v", err)
					}
					systray.Quit()
					return
				case <-mQuit.ClickedCh:
					log.Printf("Tray requested Quit")
					cancel()
					select {
					case <-done:
					case <-time.After(3 * time.Second):
					}
					systray.Quit()
					return
				}
			}
		}()
	}, func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	})
}
