package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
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
	cfg, err := config.LoadConfig(cfgPath)
	if err != nil {
		log.Fatalf("Failed to load config (%s): %v", cfgPath, err)
	}

	jf := jellyfin.NewClient(cfg)
	veyra := ipc.NewVeyraClient(cfg.IPCPipeName, cfg.VeyraExe, cfg.VeyraArgs)
	br := bridge.New(cfg, jf, veyra, nil)

	if !cfg.Tray || noTray {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		if err := br.Run(ctx); err != nil && ctx.Err() == nil {
			log.Fatalf("Bridge error: %v", err)
		}
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	systray.Run(func() {
		systray.SetIcon(makeTrayIconICO())
		systray.SetTitle("Veyra Jellyfin Shim")
		systray.SetTooltip("Veyra Jellyfin Shim — Starting...")

		mStatus := systray.AddMenuItem("Starting...", "Connection status")
		mStatus.Disable()
		systray.AddSeparator()
		mPlayPause := systray.AddMenuItem("Play / Pause", "Toggle playback")
		mStop := systray.AddMenuItem("Stop", "Stop playback")
		systray.AddSeparator()
		mReload := systray.AddMenuItem("Reload Config", "Reload config.json without restarting")
		mRestart := systray.AddMenuItem("Restart", "Restart shim process")
		mQuit := systray.AddMenuItem("Quit", "Exit shim")

		br.SetOnStateChange(func(text string) {
			mStatus.SetTitle(text)
			systray.SetTooltip("Veyra Jellyfin Shim — " + text)
		})

		go func() {
			defer close(done)
			if err := br.Run(ctx); err != nil && ctx.Err() == nil {
				log.Printf("Bridge error: %v", err)
				mStatus.SetTitle("Error: " + err.Error())
			}
		}()

		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-mPlayPause.ClickedCh:
					go br.TogglePause(ctx)
				case <-mStop.ClickedCh:
					go br.StopPlayback(ctx)
				case <-mReload.ClickedCh:
					if err := br.ReloadConfig(cfgPath); err != nil {
						log.Printf("Reload config failed: %v", err)
						mStatus.SetTitle("Reload failed: " + err.Error())
					}
				case <-mRestart.ClickedCh:
					log.Printf("Tray requested Restart")
					cancel()
					select {
					case <-done:
					case <-time.After(3 * time.Second):
					}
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
