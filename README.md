# veyra-jellyfin-shim

Native Jellyfin cast receiver and progress sync bridge for **Veyra Player** on Windows (written in Go, compiled to a single ~7 MB standalone `.exe` with zero runtime dependencies).

## Features

- Registers as a controllable Jellyfin Cast receiver (`SupportsMediaControl: true`) via WebSocket + `/Sessions/Capabilities/Full`.
- Resolves Jellyfin items via configurable `path_mappings` (local/SMB `DirectPlay`) with `/Videos/{id}/stream?static=true` HTTP fallback (`DirectStream`).
- Auto-launches Veyra on first cast and controls playback (`open`, `pause`, `resume`, `toggle_pause`, `stop`, `seek`) over Veyra's local `QLocalServer` NDJSON named pipe (`\\.\pipe\veyra-qml-ipc`).
- Full playlist/queue support (`PlayNow`, `PlayNext`, `PlayLast`, `StartIndex`, `NextTrack`, `PreviousTrack`, EOF auto-advance, and two-way sync with Veyra's `PlaylistModel`).
- System tray icon with live connection/playback status, `Play / Pause`, `Stop`, `Reload Config` (hot-reload without dropping queue), `Restart`, and `Quit`.

## Build & Run

```powershell
go test -v ./...
go build -ldflags="-s -w -H windowsgui" -o veyra-jellyfin-shim.exe ./cmd/veyra-jellyfin-shim
```

Copy `config.example.json` to `config.json`, edit `jellyfin_url`, `auth`, `veyra_exe`, and `path_mappings`, then run `veyra-jellyfin-shim.exe` (or pass `--no-tray` for headless console mode).
