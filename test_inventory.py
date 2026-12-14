"""Offline regression tests for ReelVault's profile preview inventory counts."""

from types import SimpleNamespace
import unittest
from unittest.mock import Mock

import reelvault


# gallery-dl 1.32.22 extractor shapes: user_feed yields media records; user_reels
# yields wrappers containing a media record. The sample has three grid containers
# and two Reels, with one Reel present in both tabs.
GRID_PAGE = [
    {"pk": "grid-video", "code": "grid-video", "media_type": 2, "video_versions": [{"url": "offline"}]},
    {"pk": "overlap", "code": "overlap", "media_type": 2, "video_versions": [{"url": "offline"}]},
    {
        "pk": "carousel", "code": "carousel", "media_type": 8,
        "carousel_media": [
            {"media_type": 1, "pk": "photo-1"},
            {"media_type": 1, "pk": "photo-2"},
            {"media_type": 2, "pk": "video-slide-1", "video_versions": [{"url": "offline"}]},
            {"media_type": 2, "pk": "video-slide-2", "video_versions": [{"url": "offline"}]},
        ],
    },
]
REELS_PAGE = [
    {"media": {"pk": "overlap", "code": "overlap", "media_type": 2, "video_versions": [{"url": "offline"}]}},
    {"media": {"pk": "reels-only", "code": "reels-only", "media_type": 2, "video_versions": [{"url": "offline"}]}},
]


def make_profile(posts=GRID_PAGE, reels=REELS_PAGE):
    profile = SimpleNamespace(
        _node={"has_clips": True},
        mediacount=len(posts),
        get_posts=Mock(return_value=posts),
        get_reels=Mock(return_value=reels),
    )
    return profile


class ProfilePreviewInventoryTests(unittest.TestCase):
    def test_fixture_models_gallery_dl_page_items(self):
        profile = make_profile()
        post_count, reel_count, video_count = reelvault._derive_profile_counts(profile, True)

        # Grid count is the number of grid containers; Reel count is tab-specific.
        self.assertEqual(post_count.value, 3)
        self.assertEqual(reel_count.value, 2)
        self.assertEqual(video_count.value, 5)
        unique_containers = {item["pk"] for item in GRID_PAGE}
        unique_containers.update(item["media"]["pk"] for item in REELS_PAGE)
        self.assertEqual(len(unique_containers), 4)
        self.assertEqual(len({item["media"]["pk"] for item in REELS_PAGE} & {item["pk"] for item in GRID_PAGE}), 1)

    def test_partial_enumeration_is_neither_zero_nor_complete(self):
        profile = make_profile()
        profile.get_posts.return_value = iter(GRID_PAGE * 5)
        profile.get_reels.return_value = iter(REELS_PAGE * 7)

        _, reels_count, videos_count = reelvault._derive_profile_counts(profile, True)

        self.assertNotEqual(reels_count.value, 0)
        self.assertNotEqual(reels_count.precision, "exact")
        self.assertNotEqual(videos_count.value, 0)
        self.assertNotEqual(videos_count.precision, "exact")

    def test_preview_does_not_fetch_per_reel_details_or_write_media(self):
        profile = make_profile()
        writer = Mock()
        profile.get_reel_detail = writer
        profile.download = writer

        reelvault._derive_profile_counts(profile, True)

        profile.get_reels.assert_called_once_with()
        profile.get_posts.assert_called_once_with()
        writer.assert_not_called()


if __name__ == "__main__":
    unittest.main()
