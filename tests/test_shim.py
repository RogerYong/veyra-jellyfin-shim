import asyncio
import unittest
from unittest.mock import AsyncMock

from veyra_jellyfin_shim.bridge import JellyfinVeyraBridge
from veyra_jellyfin_shim.config import AuthConfig, PathMapping, ShimConfig, map_media_path
from veyra_jellyfin_shim.jellyfin_client import JellyfinClient
from veyra_jellyfin_shim.main import _restart_command


class ShimUnitTests(unittest.TestCase):
    def setUp(self) -> None:
        self.mappings = [
            PathMapping(source_prefix="/media/", target_prefix="Z:\\"),
            PathMapping(source_prefix="/media/4k/", target_prefix=r"\\192.168.1.10\uhd"),
        ]
        self.cfg = ShimConfig(
            jellyfin_url="http://192.168.1.10:8096",
            auth=AuthConfig(mode="api_key", api_key="test-token", user_id="u1"),
            path_mappings=self.mappings,
        )

    def test_map_media_path_longest_prefix_and_slashes(self) -> None:
        self.assertEqual(
            map_media_path("/media/tv/Better.Call.Saul/S01E01.mp4", self.mappings),
            r"Z:\tv\Better.Call.Saul\S01E01.mp4",
        )
        self.assertEqual(
            map_media_path("/media/4k/Movie/film.mkv", self.mappings),
            r"\\192.168.1.10\uhd\Movie\film.mkv",
        )
        self.assertIsNone(map_media_path("/other/path/video.mkv", self.mappings))

    def test_resolve_media_target_mapped_and_fallback(self) -> None:
        jf = JellyfinClient(self.cfg)
        jf.token = "test-token"

        mapped_info = {
            "MediaSources": [
                {
                    "Id": "ms1",
                    "Path": "/media/tv/Show/S01E01.mp4",
                    "MediaStreams": [
                        {
                            "Type": "Subtitle",
                            "Index": 2,
                            "IsExternal": True,
                            "Path": "/media/tv/Show/S01E01.chs.srt",
                        }
                    ],
                }
            ]
        }
        res_local = jf.resolve_media_target("item1", mapped_info, subtitle_index=2)
        self.assertTrue(res_local.is_local)
        self.assertEqual(res_local.play_method, "DirectPlay")
        self.assertEqual(res_local.target_path, r"Z:\tv\Show\S01E01.mp4")
        self.assertEqual(res_local.subtitle_path, r"Z:\tv\Show\S01E01.chs.srt")

        unmapped_info = {
            "MediaSources": [
                {
                    "Id": "ms2",
                    "Path": "/unmapped/library/clip.mkv",
                    "MediaStreams": [],
                }
            ]
        }
        res_http = jf.resolve_media_target("item2", unmapped_info)
        self.assertFalse(res_http.is_local)
        self.assertEqual(res_http.play_method, "DirectStream")
        self.assertEqual(
            res_http.target_path,
            "http://192.168.1.10:8096/Videos/item2/stream?static=true&MediaSourceId=ms2&api_key=test-token",
        )


class BridgePlaylistTests(unittest.IsolatedAsyncioTestCase):
    def _make_bridge(self) -> JellyfinVeyraBridge:
        cfg = ShimConfig(
            jellyfin_url="http://192.168.1.10:8096",
            auth=AuthConfig(mode="api_key", api_key="test-token", user_id="u1"),
            path_mappings=[PathMapping(source_prefix="/media/", target_prefix="Z:\\")],
        )
        bridge = JellyfinVeyraBridge(cfg)
        bridge.jf.token = "test-token"

        async def fake_playback_info(item_id: str, media_source_id: str | None = None) -> dict:
            return {
                "PlaySessionId": f"ps-{item_id}",
                "MediaSources": [
                    {
                        "Id": f"ms-{item_id}",
                        "Path": f"/media/tv/Show/{item_id}.mp4",
                        "MediaStreams": [],
                    }
                ],
            }

        bridge.jf.get_playback_info = AsyncMock(side_effect=fake_playback_info)
        bridge.jf.report_playing = AsyncMock()
        bridge.jf.report_progress = AsyncMock()
        bridge.jf.report_stopped = AsyncMock()
        bridge.ipc.open_media = AsyncMock(return_value={"ok": True})
        bridge.ipc.playlist_set = AsyncMock(return_value={"ok": True})
        bridge.ipc.playlist_clear = AsyncMock(return_value={"ok": True})
        bridge.ipc.stop = AsyncMock(return_value={"ok": True})
        return bridge

    async def test_play_now_start_index_next_prev_and_queue_commands(self) -> None:
        bridge = self._make_bridge()
        await bridge._handle_play(
            {
                "PlayCommand": "PlayNow",
                "ItemIds": ["ep1", "ep2", "ep3"],
                "StartIndex": 1,
                "StartPositionTicks": 10 * 10_000_000,
            }
        )
        self.assertEqual([q.item_id for q in bridge.queue], ["ep1", "ep2", "ep3"])
        self.assertEqual(bridge.queue_index, 1)
        self.assertEqual(bridge.session.item_id, "ep2")
        bridge.ipc.open_media.assert_awaited_with(
            path=r"Z:\tv\Show\ep2.mp4",
            start_position_sec=10.0,
            subtitle_path=None,
            activate=True,
        )
        bridge.ipc.playlist_set.assert_awaited_once()

        # PlayNext inserts right after current index (1 -> index 2)
        await bridge._handle_play({"PlayCommand": "PlayNext", "ItemIds": ["ep_next"]})
        self.assertEqual([q.item_id for q in bridge.queue], ["ep1", "ep2", "ep_next", "ep3"])

        # PlayLast appends to tail
        await bridge._handle_play({"PlayCommand": "PlayLast", "ItemIds": ["ep_last"]})
        self.assertEqual(
            [q.item_id for q in bridge.queue],
            ["ep1", "ep2", "ep_next", "ep3", "ep_last"],
        )

        # NextTrack moves to ep_next
        await bridge._handle_playstate({"Command": "NextTrack"})
        self.assertEqual(bridge.queue_index, 2)
        self.assertEqual(bridge.session.item_id, "ep_next")

        # PreviousTrack moves back to ep2
        await bridge._handle_playstate({"Command": "PreviousTrack"})
        self.assertEqual(bridge.queue_index, 1)
        self.assertEqual(bridge.session.item_id, "ep2")

    async def test_eof_auto_advance(self) -> None:
        bridge = self._make_bridge()
        bridge.cfg.progress_interval_sec = 0.01
        await bridge._handle_play({"PlayCommand": "PlayNow", "ItemIds": ["ep1", "ep2"]})
        bridge.session.started_reported = True

        calls = 0

        async def fake_status() -> dict:
            nonlocal calls
            calls += 1
            if calls == 1:
                return {
                    "ok": True,
                    "state": "stopped",
                    "ended": True,
                    "path": r"Z:\tv\Show\ep1.mp4",
                    "positionSec": 120.0,
                    "durationSec": 120.0,
                    "paused": False,
                }
            bridge.request_stop()
            return {
                "ok": True,
                "state": "playing",
                "ended": False,
                "path": r"Z:\tv\Show\ep2.mp4",
                "positionSec": 1.0,
                "durationSec": 120.0,
                "paused": False,
            }

        bridge.ipc.status = AsyncMock(side_effect=fake_status)
        await bridge._progress_loop()

        self.assertEqual(bridge.queue_index, 1)
        self.assertEqual(bridge.session.item_id, "ep2")
        bridge.jf.report_stopped.assert_awaited_once()
        bridge.jf.report_playing.assert_awaited_once()

    def test_restart_command_uses_module_entrypoint(self) -> None:
        cmd = _restart_command(["-c", "custom.json"])
        self.assertEqual(cmd[1:4], ["-m", "veyra_jellyfin_shim.main", "-c"])
        self.assertEqual(cmd[4], "custom.json")


if __name__ == "__main__":
    unittest.main()
