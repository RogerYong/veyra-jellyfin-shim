# Veyra Jellyfin Shim

轻量的外置 Jellyfin 原生投屏接收端（Cast Receiver）与播放进度同步桥接器，通过本地 NDJSON IPC 管道驱动 Veyra 播放器。

## 特性
- 注册为 Jellyfin 原生投屏设备（`/Sessions/Capabilities/Full` + WebSocket 长连）。
- 支持 `api_key`、账号密码（`password`）及 `quick_connect` 三种认证方式。
- 优先匹配 `path_mappings` 将服务端路径转换为本机或 SMB 路径（自动加载同目录外挂字幕，Seek 稳定）；未命中时回退至 Jellyfin 原画直链 `/Videos/{id}/stream?static=true`。
- 收到 `Play` 时自动拉起 Veyra 并传参起播（含 `StartPositionTicks` 断点位置与外挂字幕）。
- 支持 Jellyfin 网页/手机端遥控：`Pause`、`Unpause`、`PlayPause`、`Seek`、`Stop`。
- 定期轮询 Veyra IPC `status`，向 Jellyfin 上报 `/Sessions/Playing`、`/Sessions/Playing/Progress` 与 `/Sessions/Playing/Stopped`。

## 运行方式（全在 `F:\`）
```powershell
cd F:\code\veyra-jellyfin-shim
copy config.example.json config.json
# 编辑 config.json 填入 jellyfin_url、认证信息、veyra_exe 和 path_mappings
$env:UV_CACHE_DIR = "F:\tmp\uv-cache"
uv run veyra-jellyfin-shim --config config.json
# 无托盘纯控制台运行：
uv run veyra-jellyfin-shim --config config.json --no-tray
```
