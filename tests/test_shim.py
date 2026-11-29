import unittest

from veyra_jellyfin_shim.config import AuthConfig, PathMapping, ShimConfig, map_media_path
from veyra_jellyfin_shim.jellyfin_client import JellyfinClient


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


if __name__ == "__main__":
    unittest.main()
