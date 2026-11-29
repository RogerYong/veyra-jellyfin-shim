from __future__ import annotations

import argparse
import asyncio
import logging
import sys
import threading
from pathlib import Path

from .bridge import JellyfinVeyraBridge
from .config import load_config

_handlers: list[logging.Handler] = [logging.StreamHandler()] if sys.stderr else []
if not sys.stderr:
    _log_dir = Path(r"F:\tmp")
    _log_dir.mkdir(parents=True, exist_ok=True)
    _handlers.append(logging.FileHandler(_log_dir / "veyra-jellyfin-shim.log", encoding="utf-8"))

logging.basicConfig(
    level=logging.INFO,
    format="%(asctime)s [%(levelname)s] %(name)s: %(message)s",
    handlers=_handlers,
)
log = logging.getLogger("veyra.shim")


def _run_with_tray(bridge: JellyfinVeyraBridge) -> None:
    import pystray
    from PIL import Image, ImageDraw

    image = Image.new("RGBA", (64, 64), (18, 22, 32, 255))
    draw = ImageDraw.Draw(image)
    draw.rounded_rectangle((6, 6, 58, 58), radius=14, outline=(96, 165, 250, 255), width=4)
    draw.polygon([(24, 20), (24, 44), (46, 32)], fill=(96, 165, 250, 255))

    loop = asyncio.new_event_loop()
    state_label = "Starting..."

    def on_state(text: str) -> None:
        nonlocal state_label
        state_label = text
        icon.title = f"Veyra Jellyfin Shim — {text}"

    bridge._on_state_change = on_state

    def bg_runner() -> None:
        asyncio.set_event_loop(loop)
        try:
            loop.run_until_complete(bridge.run())
        finally:
            loop.close()

    def call_ipc(coro_fn) -> None:
        if loop.is_running():
            asyncio.run_coroutine_threadsafe(coro_fn(), loop)

    def on_quit(icon_obj, _item) -> None:
        loop.call_soon_threadsafe(bridge.request_stop)
        icon_obj.stop()

    menu = pystray.Menu(
        pystray.MenuItem(lambda _item: state_label, None, enabled=False),
        pystray.Menu.SEPARATOR,
        pystray.MenuItem("Play / Pause", lambda _i, _m: call_ipc(bridge.ipc.toggle_pause)),
        pystray.MenuItem("Stop", lambda _i, _m: call_ipc(bridge.ipc.stop)),
        pystray.Menu.SEPARATOR,
        pystray.MenuItem("Quit", on_quit),
    )

    icon = pystray.Icon("veyra-jellyfin-shim", image, "Veyra Jellyfin Shim", menu)
    t = threading.Thread(target=bg_runner, daemon=True)
    t.start()
    try:
        icon.run()
    finally:
        if loop.is_running():
            loop.call_soon_threadsafe(bridge.request_stop)
        t.join(timeout=5.0)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Jellyfin native cast receiver for Veyra")
    parser.add_argument(
        "-c",
        "--config",
        default="config.json",
        help="Path to config.json (default: config.json)",
    )
    parser.add_argument(
        "--no-tray",
        action="store_true",
        help="Run headless in console without system tray icon",
    )
    args = parser.parse_args(argv)

    cfg_path = Path(args.config)
    if not cfg_path.is_file():
        log.error("Config file not found: %s (copy config.example.json to config.json)", cfg_path)
        return 2

    cfg = load_config(cfg_path)
    bridge = JellyfinVeyraBridge(cfg)

    use_tray = cfg.tray and not args.no_tray
    if use_tray:
        _run_with_tray(bridge)
        return 0

    try:
        asyncio.run(bridge.run())
    except KeyboardInterrupt:
        pass
    return 0


if __name__ == "__main__":
    sys.exit(main())
