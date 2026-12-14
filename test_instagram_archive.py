from datetime import datetime
import json
import lzma
from pathlib import Path
import sqlite3
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import MagicMock, patch
from zipfile import ZipFile

from instaloader import load_structure_from_file
from instaloader.nodeiterator import NodeIterator

import instagram_archive as cli


class ArchiveTests(unittest.TestCase):
    def test_authenticated_download_archives_existing_and_new_media_in_tidy_layout(self):
        with TemporaryDirectory() as directory, patch.object(cli, "ArchiveLoader") as backend, patch.object(cli, "Profile") as profiles:
            loader = backend.return_value.__enter__.return_value
            loader.test_login.return_value = "reader"
            loader.context.has_stored_errors = False
            profile = profiles.from_id.return_value
            profile.userid = 123
            profile.username = "sample"
            profile.full_name = "Sample User"
            profile.biography = "Hello world"
            profile.followers = 100
            profile.followees = 50
            profile.mediacount = 3
            profile.external_url = "https://example.com"
            profile.is_private = False
            profile.igtvcount = 0
            root = Path(directory)
            media = root / "sample"
            posts = media / "posts"
            reels = media / "reels"
            posts.mkdir(parents=True)
            reels.mkdir()
            (posts / "2025-01-01_00-00-00_1.jpg").write_bytes(b"previous")
            (reels / "retry.mp4.temp").write_bytes(b"unfinished")

            def download(items, target, **options):
                self.assertNotIn("max_count", options)
                if target == "reels":
                    (reels / "2025-01-03_00-00-00_3.mp4").write_bytes(b"new reel")
                    (reels / "2025-01-02_00-00-00_2.mp4").write_bytes(b"older reel")

            loader.posts_download_loop.side_effect = download
            self.assertEqual(cli.main(["123", "--login", "@Reader", "--output", directory]), 0)
            profiles.from_id.assert_called_once_with(loader.context, 123)
            loader.load_session_from_file.assert_called_once_with("reader")
            loader.download_profiles.assert_called_once_with({profile}, posts=False, raise_errors=True)
            loader.download_tagged.assert_called_once_with(profile, target="tagged")
            loader.download_stories.assert_called_once_with([profile], filename_target="stories")
            loader.get_highlights.assert_called_once_with(profile)
            profile.get_igtv_posts.assert_not_called()
            with ZipFile(root / "sample.zip") as archive:
                self.assertIsNone(archive.testzip())
                self.assertEqual(
                    archive.namelist(),
                    [
                        "sample/01_posts/photos/2025-01-01_00-00-00_1.jpg",
                        "sample/02_reels/videos/2025-01-02_00-00-00_2.mp4",
                        "sample/02_reels/videos/2025-01-03_00-00-00_3.mp4",
                        "sample/INDEX.md",
                    ],
                )
            self.assertEqual((media / "02_reels" / "videos" / "2025-01-03_00-00-00_3.mp4").read_bytes(), b"new reel")

    def test_backend_error_leaves_media_and_previous_zip(self):
        with TemporaryDirectory() as directory, patch.object(cli, "ArchiveLoader") as backend, patch.object(cli, "Profile") as profiles:
            loader = backend.return_value.__enter__.return_value
            loader.context.has_stored_errors = True
            profile = profiles.from_username.return_value
            profile.userid = 123
            profile.username = "sample"
            profile.is_private = False
            root = Path(directory)
            previous = root / "sample.zip"
            previous.write_bytes(b"previous archive")
            self.assertEqual(cli.main(["@Sample", "--output", directory]), 1)
            profiles.from_username.assert_called_once_with(loader.context, "sample")
            self.assertTrue((root / "sample").is_dir())
            self.assertEqual(previous.read_bytes(), b"previous archive")

    def test_unsafe_target_rejected_before_backend_runs(self):
        with patch.object(cli, "ArchiveLoader") as backend:
            for args in (["../sample"], ["sample", "--login", "../reader"]):
                with self.subTest(args=args), self.assertRaises(SystemExit) as result:
                    cli.main(args)
                self.assertEqual(result.exception.code, 2)
            backend.assert_not_called()

    def test_unfinished_pagination_preserves_previous_zip(self):
        page = {
            "edges": [{"node": "first"}],
            "page_info": {"has_next_page": True, "end_cursor": "next"},
        }
        for next_page in ({"edges": []}, page):
            with self.subTest(next_page=next_page), TemporaryDirectory() as directory:
                existing_zip = Path(directory) / "sample.zip"
                existing_zip.write_bytes(b"previous archive")
                with (
                    patch.object(cli.Profile, "from_username") as resolve,
                    patch.object(cli.ArchiveLoader, "download_profilepic_if_new"),
                    patch.object(cli.ArchiveLoader, "save_metadata_json"),
                    patch.object(cli.ArchiveLoader, "download_post"),
                ):
                    def profile_for(context, username):
                        profile = resolve.return_value
                        profile.username = username
                        profile.userid = 123
                        profile.is_private = False
                        profile.mediacount = 2
                        context.graphql_query = lambda *args: next_page
                        profile.get_posts.return_value = NodeIterator(
                            context, "example", lambda response: response, lambda node: node,
                            {}, first_data=page,
                        )
                        return profile

                    resolve.side_effect = profile_for
                    self.assertEqual(cli.main(["sample", "--output", directory]), 1)
                self.assertEqual(existing_zip.read_bytes(), b"previous archive")

    def test_backend_abort_returns_failure(self):
        with patch.object(cli, "download", side_effect=cli.AbortDownloadException("rate limited")):
            self.assertEqual(cli.main(["sample"]), 1)

    def test_variant_selection_uses_pixel_dimensions(self):
        variants = [
            {"width": 360, "height": 640, "url": "low"},
            {"width": 1080, "height": 1920, "url": "highest"},
            {"width": 720, "height": 1280, "url": "medium"},
            {"url": "unknown"},
        ]
        self.assertEqual(cli.best_variant(variants), "highest")
        self.assertIsNone(cli.best_variant([{"url": "unknown"}]))

    def test_reel_and_carousel_download_use_best_available_variant(self):
        small = {"width": 360, "height": 640, "url": "https://example.com/small.mp4"}
        large = {"width": 1080, "height": 1920, "url": "https://example.com/large.mp4"}
        thumbnail = {"width": 1080, "height": 1920, "url": "https://example.com/cover.jpg"}
        with (
            TemporaryDirectory() as directory,
            cli.ArchiveLoader(
                filename_pattern="{date_utc}_{mediaid}",
                download_video_thumbnails=False,
                post_metadata_txt_pattern="",
            ) as loader,
            patch.object(loader, "download_pic", return_value=True) as download,
        ):
            loader.dirname_pattern = directory + "/{target}"
            loader.context.username = "reader"
            reel = cli.Post(loader.context, {
                "shortcode": "reel", "id": "123", "date": 1735689600,
                "__typename": "GraphVideo", "is_video": True,
                "iphone_struct": {"video_versions": [small, large]},
            })
            loader.download_post(reel, "reels")
            self.assertEqual(download.call_args.kwargs["url"], large["url"])
            self.assertEqual(Path(download.call_args.kwargs["filename"]).name, "2025-01-01_00-00-00_123")
            metadata = Path(directory) / "reels" / "2025-01-01_00-00-00_123.json.xz"
            self.assertEqual(load_structure_from_file(loader.context, str(metadata)).mediaid, 123)

            slide = {
                "is_video": True,
                "display_url": thumbnail["url"],
                "video_url": small["url"],
            }
            carousel = cli.Post(loader.context, {
                "shortcode": "carousel", "id": "124", "date": 1735689600,
                "__typename": "GraphSidecar", "is_video": False,
                "edge_sidecar_to_children": {"edges": [{"node": slide}]},
                "iphone_struct": {
                    "carousel_media": [{
                        "image_versions2": {"candidates": [thumbnail]},
                        "video_versions": [small, large],
                    }],
                },
            })
            loader.download_post(carousel, "posts")
            self.assertEqual(download.call_args.kwargs["url"], large["url"])
            self.assertEqual(download.call_args.kwargs["filename_suffix"], "1")
            carousel._iphone_struct_ = None
            with patch.object(loader.context, "get_iphone_json", side_effect=cli.InstaloaderException("unavailable")):
                loader.download_post(carousel, "posts")
            self.assertEqual(download.call_args.kwargs["url"], small["url"])
            self.assertFalse(loader.context.has_stored_errors)
            self.assertTrue(loader.context.iphone_support)

    def test_interactive_prompts_for_destination_then_profile_link(self):
        with (
            patch("builtins.input", side_effect=["my archives", "https://www.instagram.com/Sample/?igsh=x"]) as prompt,
            patch.object(cli, "download", return_value=Path("test.zip")) as download,
        ):
            self.assertEqual(cli.main([]), 0)
        self.assertEqual(download.call_args.args[0].output, Path("my archives"))
        self.assertEqual(download.call_args.args[0].profile, "sample")
        self.assertTrue(prompt.call_args_list[0].args[0].startswith("ZIP destination"))
        self.assertTrue(prompt.call_args_list[1].args[0].startswith("Instagram profile"))

    def test_private_profile_rejected_before_downloading_with_login(self):
        with (
            TemporaryDirectory() as directory,
            patch.object(cli, "ArchiveLoader") as backend,
            patch.object(cli, "Profile") as profiles,
        ):
            loader = backend.return_value.__enter__.return_value
            loader.test_login.return_value = "reader"
            profiles.from_username.return_value.is_private = True
            self.assertEqual(cli.main(["reader", "--login", "reader", "--output", directory]), 1)
            loader.download_profiles.assert_not_called()
            self.assertEqual(list(Path(directory).iterdir()), [])

    def test_parse_target_supports_profiles_subpaths_and_media_links(self):
        self.assertEqual(cli.parse_target("https://www.instagram.com/p/C_abc123XYZ/"), cli.MediaTarget("C_abc123XYZ", "post"))
        self.assertEqual(cli.parse_target("https://www.instagram.com/reel/D_reel987/"), cli.MediaTarget("D_reel987", "reel"))
        self.assertEqual(cli.parse_target("https://www.instagram.com/reels/D_reel987/"), cli.MediaTarget("D_reel987", "reel"))
        self.assertEqual(cli.parse_target("https://www.instagram.com/tv/E_igtv555/"), cli.MediaTarget("E_igtv555", "tv"))
        self.assertEqual(cli.parse_target("https://www.instagram.com/alice/p/C_abc123XYZ/"), cli.MediaTarget("C_abc123XYZ", "post"))
        self.assertEqual(cli.parse_target("https://www.instagram.com/alice/reel/D_reel987/"), cli.MediaTarget("D_reel987", "reel"))
        self.assertEqual(cli.parse_target("https://www.instagram.com/Alice/reels/"), "alice")
        self.assertEqual(cli.parse_target("https://www.instagram.com/Alice/tagged/"), "alice")
        self.assertEqual(cli.parse_target("https://www.instagram.com/stories/Alice/123456789/"), "alice")
        for bad in (
            "https://www.instagram.com/accounts/login/",
            "https://www.instagram.com/direct/inbox/",
            "https://www.instagram.com/explore/",
            "https://www.instagram.com/p/../../etc/",
        ):
            with self.subTest(bad=bad), self.assertRaises(cli.argparse.ArgumentTypeError):
                cli.parse_target(bad)

    def test_best_image_strips_se_query_param_cleanly(self):
        self.assertEqual(
            cli.best_image({"image_versions2": {"candidates": [{"width": 1080, "height": 1080, "url": "https://cdn.example/a.jpg?se=7"}]}}),
            "https://cdn.example/a.jpg",
        )
        self.assertEqual(
            cli.best_image({"image_versions2": {"candidates": [{"width": 1080, "height": 1080, "url": "https://cdn.example/a.jpg?se=7&oh=abc"}]}}),
            "https://cdn.example/a.jpg?oh=abc",
        )
        self.assertEqual(
            cli.best_image({"image_versions2": {"candidates": [{"width": 1080, "height": 1080, "url": "https://cdn.example/a.jpg?oh=abc&se=7&oe=999"}]}}),
            "https://cdn.example/a.jpg?oh=abc&oe=999",
        )

    def test_organize_archive_categorizes_photos_videos_carousels_highlights_and_metadata(self):
        with TemporaryDirectory() as directory:
            folder = Path(directory) / "alice"
            (folder / "profile").mkdir(parents=True)
            (folder / "profile" / "2025-01-01_00-00-00_UTC_profile_pic.jpg").write_bytes(b"avatar")
            with lzma.open(folder / "profile" / "alice.json.xz", "wt", encoding="utf-8") as handle:
                json.dump({"node": {"username": "alice", "id": "42", "full_name": "Alice", "biography": "Bio"}}, handle)

            posts = folder / "posts"
            posts.mkdir()
            # Single photo
            (posts / "2025-01-01_10-00-00_100.jpg").write_bytes(b"photo1")
            (posts / "2025-01-01_10-00-00_100.txt").write_text("caption 1", encoding="utf-8")
            # Single video + thumbnail
            (posts / "2025-01-02_10-00-00_200.mp4").write_bytes(b"video1")
            (posts / "2025-01-02_10-00-00_200.jpg").write_bytes(b"thumb1")
            # Carousel with 10 slides (tests zero-padded ordering + video slide thumbnail)
            (posts / "2025-01-03_10-00-00_300_1.jpg").write_bytes(b"s1")
            (posts / "2025-01-03_10-00-00_300_2.mp4").write_bytes(b"s2v")
            (posts / "2025-01-03_10-00-00_300_2.jpg").write_bytes(b"s2t")
            (posts / "2025-01-03_10-00-00_300_10.jpg").write_bytes(b"s10")
            (posts / "2025-01-03_10-00-00_300.txt").write_text("carousel cap", encoding="utf-8")

            hl = folder / "highlights" / "9999"
            hl.mkdir(parents=True)
            (hl / "title.txt").write_text("Summer Trips!", encoding="utf-8")
            (hl / "cover.jpg").write_bytes(b"hlcover")
            (hl / "2025-01-05_12-00-00_500.mp4").write_bytes(b"hlvid")

            cli.organize_archive(folder)
            # Re-running organize_archive is idempotent
            cli.organize_archive(folder)

            self.assertTrue((folder / "00_profile" / "2025-01-01_00-00-00_UTC_profile_pic.jpg").is_file())
            self.assertTrue((folder / "00_profile" / "profile_info.txt").is_file())
            self.assertIn("@alice", (folder / "00_profile" / "profile_info.txt").read_text(encoding="utf-8"))
            self.assertTrue((folder / "01_posts" / "photos" / "2025-01-01_10-00-00_100.jpg").is_file())
            self.assertTrue((folder / "01_posts" / "videos" / "2025-01-02_10-00-00_200.mp4").is_file())
            self.assertTrue((folder / "01_posts" / "thumbnails" / "2025-01-02_10-00-00_200.jpg").is_file())
            self.assertEqual(
                sorted(p.name for p in (folder / "01_posts" / "carousels" / "2025-01-03_10-00-00_300").iterdir()),
                ["01.jpg", "02.mp4", "10.jpg"],
            )
            self.assertTrue((folder / "01_posts" / "thumbnails" / "2025-01-03_10-00-00_300_02.jpg").is_file())
            self.assertTrue((folder / "01_posts" / "metadata" / "2025-01-03_10-00-00_300.txt").is_file())
            self.assertTrue((folder / "04_highlights" / "01_Summer_Trips!_9999" / "videos" / "2025-01-05_12-00-00_500.mp4").is_file())
            self.assertTrue((folder / "INDEX.md").is_file())
            self.assertFalse((folder / "posts").exists())
            self.assertEqual(cli.collect_existing_media_ids(folder / "01_posts"), {100, 200, 300})

    def test_single_reel_download_with_no_zip_and_manifest(self):
        with (
            TemporaryDirectory() as directory,
            patch.object(cli, "ArchiveLoader") as backend,
            patch.object(cli, "Post") as posts_cls,
        ):
            loader = backend.return_value.__enter__.return_value
            loader.context.has_stored_errors = False
            post = posts_cls.from_shortcode.return_value
            post.shortcode = "D_reel987"
            post.mediaid = 987654321
            root = Path(directory)

            def fake_download(p, target):
                out = root / "media_reel_D_reel987" / target
                out.mkdir(parents=True, exist_ok=True)
                (out / "2025-01-01_00-00-00_987654321.mp4").write_bytes(b"video")

            loader.download_post.side_effect = fake_download
            rc = cli.main(["https://www.instagram.com/reel/D_reel987/", "--output", directory, "--no-zip", "--manifest"])
            self.assertEqual(rc, 0)
            posts_cls.from_shortcode.assert_called_once_with(loader.context, "D_reel987")
            self.assertFalse((root / "media_reel_D_reel987.zip").exists())
            self.assertTrue((root / "media_reel_D_reel987" / "01_reel" / "videos" / "2025-01-01_00-00-00_987654321.mp4").is_file())
            manifest = json.loads((root / "media_reel_D_reel987.manifest.json").read_text(encoding="utf-8"))
            self.assertTrue(manifest["complete"])
            self.assertEqual(manifest["shortcode"], "D_reel987")
            self.assertEqual(manifest["stats"]["total_media"], 1)

    def test_batch_from_file_and_partial_failure_isolation(self):
        with (
            TemporaryDirectory() as directory,
            patch.object(cli, "ArchiveLoader") as backend,
            patch.object(cli, "Profile") as profiles,
        ):
            root = Path(directory)
            targets_file = root / "targets.txt"
            targets_file.write_text("# comment\n\n@alice\nhttps://www.instagram.com/bob/\n", encoding="utf-8")
            loader = backend.return_value.__enter__.return_value
            loader.context.has_stored_errors = False
            loader.context.error_log = []

            def resolve_profile(ctx, username):
                if username == "alice":
                    raise cli.InstaloaderException("profile not found")
                p = MagicMock()
                p.userid = 456
                p.username = username
                p.is_private = False
                p.mediacount = 1
                p.igtvcount = 0
                return p

            profiles.from_username.side_effect = resolve_profile
            rc = cli.main(["--from-file", str(targets_file), "--output", directory, "--no-zip"])
            self.assertEqual(rc, 1)
            self.assertTrue((root / "bob").is_dir())
            backend.assert_called_once()

    def test_section_filtering_and_own_account_saved_posts(self):
        with (
            TemporaryDirectory() as directory,
            patch.object(cli, "ArchiveLoader") as backend,
            patch.object(cli, "Profile") as profiles,
        ):
            loader = backend.return_value.__enter__.return_value
            loader.test_login.return_value = "reader"
            loader.context.has_stored_errors = False
            profile = profiles.from_username.return_value
            profile.userid = 777
            profile.username = "reader"
            profile.is_private = False
            profile.igtvcount = 0

            # Default auth run on own account automatically includes saved posts
            rc = cli.main(["reader", "--login", "reader", "--output", directory, "--no-zip"])
            self.assertEqual(rc, 0)
            profile.get_saved_posts.assert_called_once()

        # Requesting auth-only section without --login fails cleanly
        with TemporaryDirectory() as directory, patch.object(cli, "ArchiveLoader") as backend, patch.object(cli, "Profile") as profiles:
            loader = backend.return_value.__enter__.return_value
            loader.context.has_stored_errors = False
            profiles.from_username.return_value.username = "sample"
            profiles.from_username.return_value.is_private = False
            self.assertEqual(cli.main(["sample", "--include", "stories", "--output", directory]), 1)

    def test_allow_private_with_authorized_login(self):
        with (
            TemporaryDirectory() as directory,
            patch.object(cli, "ArchiveLoader") as backend,
            patch.object(cli, "Profile") as profiles,
        ):
            loader = backend.return_value.__enter__.return_value
            loader.test_login.return_value = "reader"
            loader.context.has_stored_errors = False
            profile = profiles.from_username.return_value
            profile.userid = 888
            profile.username = "friend"
            profile.is_private = True
            profile.followed_by_viewer = True
            profile.igtvcount = 0

            rc = cli.main([
                "friend", "--login", "reader", "--allow-private",
                "--include", "posts", "--output", directory, "--no-zip",
            ])
            self.assertEqual(rc, 0)
            profile.get_posts.assert_called_once()

            profile.followed_by_viewer = False
            rc = cli.main([
                "friend", "--login", "reader", "--allow-private",
                "--include", "posts", "--output", directory, "--no-zip",
            ])
            self.assertEqual(rc, 1)

    def test_dedupe_reels_skips_mediaids_already_in_organized_posts(self):
        with (
            TemporaryDirectory() as directory,
            patch.object(cli, "ArchiveLoader") as backend,
            patch.object(cli, "Profile") as profiles,
        ):
            loader = backend.return_value.__enter__.return_value
            loader.context.has_stored_errors = False
            profile = profiles.from_username.return_value
            profile.userid = 321
            profile.username = "sample"
            profile.is_private = False
            profile.mediacount = 1

            posts_dir = Path(directory) / "sample" / "01_posts" / "videos"
            posts_dir.mkdir(parents=True)
            (posts_dir / "2025-01-01_00-00-00_55555.mp4").write_bytes(b"already there")

            captured_filter = {}

            def capture_loop(items, target, **kwargs):
                if target == "reels":
                    captured_filter["fn"] = kwargs.get("post_filter")

            loader.posts_download_loop.side_effect = capture_loop
            rc = cli.main(["sample", "--output", directory, "--dedupe-reels", "--no-zip"])
            self.assertEqual(rc, 0)
            self.assertIn("fn", captured_filter)
            self.assertFalse(captured_filter["fn"](MagicMock(mediaid=55555)))
            self.assertTrue(captured_filter["fn"](MagicMock(mediaid=99999)))

    def test_date_range_max_count_and_media_type_filters(self):
        with (
            TemporaryDirectory() as directory,
            patch.object(cli, "ArchiveLoader") as backend,
            patch.object(cli, "Profile") as profiles,
        ):
            loader = backend.return_value.__enter__.return_value
            loader.context.has_stored_errors = False
            profile = profiles.from_username.return_value
            profile.userid = 322
            profile.username = "sample"
            profile.is_private = False
            profile.mediacount = 10

            captured = {}

            def capture_loop(items, target, **kwargs):
                if target == "posts":
                    captured.update(kwargs)

            loader.posts_download_loop.side_effect = capture_loop
            rc = cli.main([
                "sample", "--include", "posts", "--since", "2025-01-01", "--until", "2025-12-31",
                "--max-count", "5", "--only-videos", "--resume", "--no-zip", "--output", directory,
            ])
            self.assertEqual(rc, 0)
            self.assertEqual(backend.call_args.kwargs["resume_prefix"], "iterator")
            self.assertEqual(captured["max_count"], 5)
            self.assertTrue(captured["takewhile"](MagicMock(date_utc=datetime(2025, 6, 1))))
            self.assertFalse(captured["takewhile"](MagicMock(date_utc=datetime(2024, 12, 31))))
            self.assertTrue(captured["post_filter"](MagicMock(date_utc=datetime(2025, 6, 1), is_video=True)))
            self.assertFalse(captured["post_filter"](MagicMock(date_utc=datetime(2025, 6, 1), is_video=False)))
            self.assertFalse(captured["post_filter"](MagicMock(date_utc=datetime(2026, 1, 1), is_video=True)))

    def test_fast_update_does_not_fail_on_unfinished_pagination(self):
        page = {
            "edges": [{"node": "first"}],
            "page_info": {"has_next_page": True, "end_cursor": "next"},
        }
        with TemporaryDirectory() as directory:
            with (
                patch.object(cli.Profile, "from_username") as resolve,
                patch.object(cli.ArchiveLoader, "download_profilepic_if_new"),
                patch.object(cli.ArchiveLoader, "save_metadata_json"),
                patch.object(cli.ArchiveLoader, "download_post", return_value=False),
            ):
                def profile_for(context, username):
                    profile = resolve.return_value
                    profile.username = username
                    profile.userid = 123
                    profile.is_private = False
                    profile.mediacount = 2
                    profile.get_posts.return_value = NodeIterator(
                        context, "example", lambda response: response, lambda node: node,
                        {}, first_data=page,
                    )
                    return profile

                resolve.side_effect = profile_for
                rc = cli.main(["sample", "--include", "posts", "--fast-update", "--no-zip", "--output", directory])
                self.assertEqual(rc, 0)

    def test_retries_recover_from_transient_error_and_clear_error_log(self):
        with (
            TemporaryDirectory() as directory,
            patch.object(cli, "ArchiveLoader") as backend,
            patch.object(cli, "Profile") as profiles,
            patch.object(cli.time, "sleep") as sleep_mock,
        ):
            loader = backend.return_value.__enter__.return_value
            loader.context.error_log = []
            type(loader.context).has_stored_errors = property(lambda ctx: bool(ctx.error_log))
            profile = profiles.from_username.return_value
            profile.userid = 999
            profile.username = "sample"
            profile.is_private = False
            profile.mediacount = 1

            attempts = {"count": 0}

            def flaky_posts(items, target, **kwargs):
                if target == "posts":
                    attempts["count"] += 1
                    if attempts["count"] == 1:
                        loader.context.error_log.append("429 rate limit")
                        raise cli.AbortDownloadException("429")

            loader.posts_download_loop.side_effect = flaky_posts
            rc = cli.main([
                "sample", "--include", "posts", "--retries", "2", "--retry-wait", "5",
                "--no-zip", "--output", directory,
            ])
            self.assertEqual(rc, 0)
            self.assertEqual(attempts["count"], 2)
            self.assertEqual(loader.context.error_log, [])
            sleep_mock.assert_called_once()

    def test_cookies_file_and_firefox_sqlite_cookie_import(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            # Netscape cookies.txt
            cookie_txt = root / "cookies.txt"
            cookie_txt.write_text(
                "# Netscape HTTP Cookie File\n"
                ".instagram.com\tTRUE\t/\tTRUE\t2147483647\tsessionid\tabc123\n"
                ".example.com\tTRUE\t/\tTRUE\t2147483647\tother\tignore\n",
                encoding="utf-8",
            )
            cookies = cli.load_cookies_from_netscape(cookie_txt)
            self.assertEqual(cookies, {"sessionid": "abc123"})

            # Firefox cookies.sqlite
            db_path = root / "cookies.sqlite"
            conn = sqlite3.connect(str(db_path))
            conn.execute("CREATE TABLE moz_cookies (host TEXT, name TEXT, value TEXT)")
            conn.execute("INSERT INTO moz_cookies VALUES ('.instagram.com', 'sessionid', 'ff_sess')")
            conn.execute("INSERT INTO moz_cookies VALUES ('.instagram.com', 'ds_user_id', '12345')")
            conn.commit()
            conn.close()
            ff_cookies = cli.load_cookies_from_firefox(db_path)
            self.assertEqual(ff_cookies["sessionid"], "ff_sess")
            self.assertEqual(ff_cookies["ds_user_id"], "12345")

    def test_dry_run_does_not_create_folder_or_download(self):
        with (
            TemporaryDirectory() as directory,
            patch.object(cli, "ArchiveLoader") as backend,
            patch.object(cli, "Profile") as profiles,
        ):
            loader = backend.return_value.__enter__.return_value
            profile = profiles.from_username.return_value
            profile.userid = 555
            profile.username = "sample"
            profile.is_private = False
            profile.mediacount = 42
            profile.igtvcount = 0

            rc = cli.main(["sample", "--dry-run", "--output", directory])
            self.assertEqual(rc, 0)
            loader.download_profiles.assert_not_called()
            loader.posts_download_loop.assert_not_called()
            self.assertEqual(list(Path(directory).iterdir()), [])

    def test_audit_detects_healthy_corrupt_and_cleans_temp(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            good = root / "alice" / "01_posts" / "photos"
            good.mkdir(parents=True)
            (good / "2025-01-01_00-00-00_1.jpg").write_bytes(b"ok")
            (good / "leftover.mp4.temp").write_bytes(b"partial")
            self.assertEqual(cli.main(["--audit", "--clean-temp", "--output", directory]), 0)
            self.assertFalse((good / "leftover.mp4.temp").exists())

            # Add a 0-byte file -> audit reports unhealthy (exit 1)
            (good / "2025-01-02_00-00-00_2.jpg").write_bytes(b"")
            self.assertEqual(cli.main(["--audit", "--output", directory]), 1)

    def test_loader_flags_comments_geotags_no_thumbnails_and_delay(self):
        with (
            TemporaryDirectory() as directory,
            patch.object(cli, "ArchiveLoader") as backend,
            patch.object(cli, "Profile") as profiles,
        ):
            loader = backend.return_value.__enter__.return_value
            loader.context.has_stored_errors = False
            profile = profiles.from_username.return_value
            profile.userid = 101
            profile.username = "sample"
            profile.is_private = False
            profile.mediacount = 0

            rc = cli.main([
                "sample", "--include", "profile", "--comments", "--geotags",
                "--no-thumbnails", "--delay", "2.5", "--no-zip", "--output", directory,
            ])
            self.assertEqual(rc, 0)
            kwargs = backend.call_args.kwargs
            self.assertTrue(kwargs["download_comments"])
            self.assertTrue(kwargs["download_geotags"])
            self.assertFalse(kwargs["download_video_thumbnails"])
            self.assertTrue(callable(kwargs["rate_controller"]))


if __name__ == "__main__":
    unittest.main()
