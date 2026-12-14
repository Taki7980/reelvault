"""Offline production integration tests for ReelVault preview pagination, config/FFmpeg, and SQLite resume."""

from contextlib import redirect_stderr, redirect_stdout
from datetime import datetime
import io
import json
import logging
import os
from pathlib import Path
import sqlite3
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import Mock, patch

from gallery_dl import config as gdl_config, exception as gdl_exc, extractor as gdl_extractor
from gallery_dl.downloader import ytdl as gdl_ytdl_dl
from gallery_dl.extractor import instagram as gdl_ig
from gallery_dl.extractor.message import Message
from instaloader import Profile
import yt_dlp

import reelvault as rv


def _make_feed_post(pk: str, code: str, *, media_type: int = 1, carousel_slides: list[dict] | None = None) -> dict:
    node: dict = {
        "pk": pk,
        "code": code,
        "media_type": media_type,
        "taken_at": 1735689600,
        "user": {"pk": "77", "username": "creator", "full_name": "Creator"},
        "caption": {"text": f"caption {code}"},
        "image_versions2": {"candidates": [{"url": f"https://offline.test/{code}.jpg", "width": 1080, "height": 1080}]},
    }
    if media_type == 2:
        node["video_versions"] = [{"url": f"https://offline.test/{code}.mp4", "width": 1080, "height": 1920}]
    if carousel_slides is not None:
        node["media_type"] = 8
        node["carousel_media"] = carousel_slides
    return node


def _make_reel_wrapper(pk: str, code: str) -> dict:
    return {
        "media": _make_feed_post(pk, code, media_type=2),
    }


class ReelVaultIntegrationTests(unittest.TestCase):
    def test_lazy_imports_defer_heavy_modules_on_import(self):
        repo_root = repr(str(Path(__file__).resolve().parent))
        code = (
            f"import sys; sys.path.insert(0, {repo_root}); "
            "import reelvault; "
            "blocked = [m for m in ('gallery_dl', 'yt_dlp', 'imageio_ffmpeg') if m in sys.modules]; "
            "assert not blocked, f'Eagerly imported: {blocked}'"
        )
        proc = subprocess.run([sys.executable, "-c", code], capture_output=True, text=True, check=False)
        self.assertEqual(proc.returncode, 0, msg=proc.stderr or proc.stdout)

    def test_gallery_dl_paginated_preview_uses_raw_pages_dedupes_and_separates_reported_count(self):
        page1_feed = {
            "edges": [
                {"node": _make_feed_post("101", "p101", media_type=1)},
                {"node": _make_feed_post("102", "p102", media_type=2)},
                {
                    "node": _make_feed_post(
                        "103",
                        "p103",
                        media_type=8,
                        carousel_slides=[
                            {"pk": "1031", "media_type": 1},
                            {"pk": "1032", "media_type": 2, "video_versions": [{"url": "https://offline.test/s2.mp4"}]},
                            {"pk": "1033", "media_type": 2, "video_versions": [{"url": "https://offline.test/s3.mp4"}]},
                        ],
                    )
                },
                {"node": _make_feed_post("201", "r201", media_type=2)},  # overlaps with Reels tab
            ],
            "page_info": {"has_next_page": True, "end_cursor": "feed_c2"},
        }
        page2_feed = {
            "edges": [
                {"node": _make_feed_post("104", "p104", media_type=1)},
                {"node": _make_feed_post("105", "p105", media_type=2)},
            ],
            "page_info": {"has_next_page": False, "end_cursor": None},
        }
        page1_reels = {
            "edges": [
                {"node": _make_reel_wrapper("201", "r201")},  # overlaps with grid
                {"node": _make_reel_wrapper("202", "r202")},
            ],
            "page_info": {"has_next_page": True, "end_cursor": "reels_c2"},
        }
        page2_reels = {
            "edges": [
                {"node": _make_reel_wrapper("203", "r203")},
            ],
            "page_info": {"has_next_page": False, "end_cursor": None},
        }

        def fake_graphql_pagination(api_self, opname, variables, fieldname, path=""):
            if opname == "PolarisProfilePostsTabContentQuery_connection":
                pages = (page1_feed, page2_feed)
            elif opname == "PolarisProfileReelsTabContentQuery_connection":
                pages = (page1_reels, page2_reels)
            else:
                raise AssertionError(f"Unexpected opname: {opname}")
            for idx, page in enumerate(pages):
                for edge in page["edges"]:
                    yield edge["node"]
                if not page["page_info"]["has_next_page"]:
                    break
                if idx == 0:
                    api_self.extractor.sleep(0.0, "request")

        user_meta = {
            "pk": "77",
            "id": "77",
            "username": "creator",
            "media_count": 99,  # intentionally differs from scanned 6 grid posts
            "is_private": False,
            "has_clips": True,
        }

        progress_msgs: list[str] = []
        with TemporaryDirectory() as tmpdir:
            old_cwd = Path.cwd()
            os.chdir(tmpdir)
            try:
                with (
                    patch.object(gdl_ig.InstagramAPI, "user", return_value=user_meta),
                    patch.object(gdl_ig.InstagramAPI, "_pagination_graphql", fake_graphql_pagination),
                    patch.object(gdl_ig.InstagramAPI, "media", side_effect=AssertionError("Must not call api.media()")),
                    patch.object(gdl_extractor.common.Extractor, "sleep") as sleep_mock,
                ):
                    reported, posts, reels, videos, meta = rv.scan_profile_inventory_gallery_dl(
                        "creator",
                        rv.AuthConfig(),
                        max_items=rv.QUICK_PREVIEW_MAX_ITEMS,
                        delay=1.5,
                        progress_cb=progress_msgs.append,
                    )
                self.assertEqual(list(Path(tmpdir).iterdir()), [])
            finally:
                os.chdir(old_cwd)

        self.assertEqual(meta["username"], "creator")
        self.assertEqual(reported.value, 99)
        self.assertEqual(reported.precision, "exact")
        self.assertEqual(posts.value, 6)
        self.assertEqual(posts.precision, "exact")
        self.assertEqual(reels.value, 3)
        self.assertEqual(reels.precision, "exact")
        # 1 (p102) + 2 (p103 carousel) + 1 (r201) + 1 (p105) + 2 reels-only (r202, r203) = 7
        self.assertEqual(videos.value, 7)
        self.assertEqual(videos.precision, "exact")
        self.assertIn("2 carousel video(s)", videos.note)
        self.assertTrue(any("grid posts" in m for m in progress_msgs))
        self.assertTrue(any("Reels tab" in m for m in progress_msgs))
        self.assertGreaterEqual(sleep_mock.call_count, 2)

    def test_lookup_profile_with_loader_wires_real_profile_to_gallery_dl_and_respects_engine(self):
        raw_node = {
            "id": "77",
            "username": "creator",
            "full_name": "Creator Name",
            "biography": "Bio",
            "is_private": False,
            "is_verified": True,
            "edge_owner_to_timeline_media": {"count": 42},
            "edge_followed_by": {"count": 100},
            "edge_follow": {"count": 10},
            "edge_felix_video_timeline": {"count": 0},
            "has_clips": True,
        }
        with patch.object(rv, "_make_lookup_loader") as _:
            pass
        loader = rv._make_lookup_loader(rv.build_parser().parse_args(["creator", "--delay", "2.0"]))
        try:
            real_profile = Profile(loader.context, raw_node)
            fake_gdl_result = (
                rv.CountEstimate(42, "exact"),
                rv.CountEstimate(40, "exact"),
                rv.CountEstimate(12, "exact"),
                rv.CountEstimate(18, "exact", "incl. 3 carousel video(s)"),
                {"username": "creator"},
            )
            with (
                patch.object(rv.Profile, "from_username", return_value=real_profile),
                patch.object(rv, "scan_profile_inventory_gallery_dl", return_value=fake_gdl_result) as scan_mock,
            ):
                summary = rv.lookup_profile_with_loader(loader, "creator", rv.AuthConfig())

            scan_mock.assert_called_once()
            self.assertEqual(scan_mock.call_args.kwargs["max_items"], rv.QUICK_PREVIEW_MAX_ITEMS)
            self.assertEqual(scan_mock.call_args.kwargs["delay"], 2.0)
            self.assertEqual(summary.reported_posts_count.value, 42)
            self.assertEqual(summary.posts_count.value, 40)
            self.assertEqual(summary.reels_count.value, 12)
            self.assertEqual(summary.videos_count.value, 18)

            rendered = rv.format_profile_summary(summary)
            self.assertIn("Instagram reported posts: 42", rendered)
            self.assertIn("Posts: 40", rendered)
        finally:
            loader.close()

    def test_large_profile_quick_preview_and_interactive_full_scan_choice(self):
        many_posts = [_make_feed_post(str(i), f"p{i}", media_type=2 if i % 2 == 0 else 1) for i in range(50)]
        many_reels = [_make_reel_wrapper(str(1000 + i), f"r{i}") for i in range(20)]
        user_meta = {"pk": "77", "id": "77", "username": "bigcreator", "media_count": 50, "is_private": False, "has_clips": True}

        with (
            patch.object(gdl_ig.InstagramAPI, "user", return_value=user_meta),
            patch.object(gdl_ig.InstagramAPI, "user_feed", side_effect=lambda *_a: iter(many_posts)),
            patch.object(gdl_ig.InstagramAPI, "user_reels", side_effect=lambda *_a: iter(many_reels)),
        ):
            reported, posts, reels, videos, _ = rv.scan_profile_inventory_gallery_dl(
                "bigcreator",
                rv.AuthConfig(),
                max_items=rv.QUICK_PREVIEW_MAX_ITEMS,
            )

        self.assertEqual(reported.value, 50)
        self.assertEqual(posts.value, 36)
        self.assertEqual(posts.precision, "partial")
        self.assertEqual(reels.value, 20)
        self.assertEqual(reels.precision, "exact")
        self.assertEqual(videos.precision, "partial")

        # Interactive flow: target -> quick preview (partial) -> user chooses 'y' -> full scan -> destination
        quick_summary = rv.ProfileSummary(
            userid=77,
            username="bigcreator",
            posts_count=posts,
            reels_count=reels,
            videos_count=videos,
            reported_posts_count=reported,
            profile_obj=object(),
        )
        full_summary = rv.ProfileSummary(
            userid=77,
            username="bigcreator",
            posts_count=rv.CountEstimate(50, "exact"),
            reels_count=rv.CountEstimate(20, "exact"),
            videos_count=rv.CountEstimate(45, "exact"),
            reported_posts_count=reported,
            profile_obj=quick_summary.profile_obj,
        )

        with TemporaryDirectory() as tmpdir:
            out = io.StringIO()
            with (
                patch.object(rv, "resolve_auth", return_value=rv.AuthConfig()),
                patch.object(rv, "_make_lookup_loader") as make_loader,
                patch.object(rv, "_apply_auth_to_loader", side_effect=lambda _l, a: a),
                patch.object(rv, "lookup_profile_with_loader", return_value=quick_summary),
                patch.object(rv, "rescan_profile_counts_full", return_value=full_summary) as full_rescan,
                patch.object(rv, "_archive_profile_hybrid", return_value=Path(tmpdir) / "bigcreator.zip") as archive_mock,
                patch("sys.stdin.isatty", return_value=True),
                patch("builtins.input", side_effect=["@bigcreator", "y", tmpdir]) as input_mock,
                redirect_stdout(out),
            ):
                rc = rv.main([])

        self.assertEqual(rc, 0)
        full_rescan.assert_called_once()
        archive_mock.assert_called_once()
        prompts = [c.args[0] for c in input_mock.call_args_list]
        self.assertIn("Instagram URL", prompts[0])
        self.assertIn("full paginated scan", prompts[1].lower())
        self.assertIn("Destination folder", prompts[2])
        self.assertIn("Posts: 50", out.getvalue())

    def test_access_blocks_and_auth_failures_never_treated_as_empty_or_bypassed(self):
        user_meta = {"pk": "77", "id": "77", "username": "gated", "media_count": 120, "is_private": False, "has_clips": True}

        # 1. Challenge/403 during user_feed raises ReelVaultError("blocked")
        with (
            patch.object(gdl_ig.InstagramAPI, "user", return_value=user_meta),
            patch.object(gdl_ig.InstagramAPI, "user_feed", side_effect=gdl_exc.ChallengeError("challenge", Mock(status_code=403, reason="Forbidden", url="https://www.instagram.com/challenge/"))),
        ):
            with self.assertRaises(rv.ReelVaultError) as ctx:
                rv.scan_profile_inventory_gallery_dl("gated", rv.AuthConfig())
        self.assertEqual(ctx.exception.category, "blocked")

        # 2. Reels tab login requirement is labeled unknown (not 0), and unauth 0-item grid with media_count>0 is unknown
        with (
            patch.object(gdl_ig.InstagramAPI, "user", return_value=user_meta),
            patch.object(gdl_ig.InstagramAPI, "user_feed", return_value=iter(())),
            patch.object(gdl_ig.InstagramAPI, "user_reels", side_effect=gdl_exc.AuthRequired("cookies", "Reels")),
        ):
            reported, posts, reels, videos, _ = rv.scan_profile_inventory_gallery_dl("gated", rv.AuthConfig())
        self.assertEqual(reported.value, 120)
        self.assertEqual(posts.precision, "unknown")
        self.assertIsNone(posts.value)
        self.assertEqual(reels.precision, "unknown")
        self.assertIsNone(reels.value)
        self.assertEqual(videos.precision, "unknown")

        # 3. Rate limit mid-pagination preserves partial count and marks incomplete
        def partial_then_429(_handle):
            yield _make_feed_post("1", "c1", media_type=2)
            yield _make_feed_post("2", "c2", media_type=1)
            raise gdl_exc.HttpError("429 Too Many Requests", Mock(status_code=429, reason="Too Many Requests", url="https://www.instagram.com/graphql/query"))

        with (
            patch.object(gdl_ig.InstagramAPI, "user", return_value=user_meta),
            patch.object(gdl_ig.InstagramAPI, "user_feed", side_effect=partial_then_429),
            patch.object(gdl_ig.InstagramAPI, "user_reels", side_effect=gdl_exc.AuthRequired("cookies", "Reels")),
        ):
            _, posts_p, reels_p, videos_p, _ = rv.scan_profile_inventory_gallery_dl("gated", rv.AuthConfig())
        self.assertEqual(posts_p.value, 2)
        self.assertEqual(posts_p.precision, "partial")
        self.assertIn("rate_limited", posts_p.note)
        self.assertEqual(reels_p.precision, "unknown")
        self.assertEqual(videos_p.precision, "partial")

    def test_gallery_dl_config_ytdl_ffmpeg_and_logger_capture_offline(self):
        ffmpeg_exe = rv.get_ffmpeg_exe()
        self.assertIsNotNone(ffmpeg_exe)

        with TemporaryDirectory() as directory:
            root = Path(directory)
            folder = root / "alice"
            archive_db = root / "alice.reelvault.sqlite3"
            args = rv.build_parser().parse_args(["alice", "--output", directory])
            auth = rv.AuthConfig(cookies_from_browser="firefox")

            kv = rv._configure_gallery_dl(
                folder=folder,
                section="posts",
                args=args,
                auth=auth,
                archive_db=archive_db,
                ffmpeg_exe=ffmpeg_exe,
            )
            kv_map = {(path, key): val for path, key, val in kv}
            self.assertEqual(kv_map[(("extractor", "instagram"), "cookies")], ["firefox"])
            self.assertEqual(kv_map[(("extractor", "instagram"), "archive-format")], "{subcategory}_{post_id}_{media_id}")
            self.assertTrue(kv_map[(("extractor", "instagram"), "videos")])

            # Verify fallback when no ffmpeg is present anywhere
            with patch.object(rv.shutil, "which", return_value=None):
                kv_no_ff = rv._configure_gallery_dl(
                    folder=folder,
                    section="posts",
                    args=args,
                    auth=rv.AuthConfig(),
                    archive_db=archive_db,
                    ffmpeg_exe=None,
                )
            kv_no_ff_map = {(path, key): val for path, key, val in kv_no_ff}
            self.assertEqual(kv_no_ff_map[(("extractor", "instagram"), "videos")], "merged")

            # Instantiate real gallery-dl DownloadJob + YoutubeDLDownloader offline
            job_cls = rv._make_gallery_dl_job_class()
            with gdl_config.apply(kv):
                job = job_cls("https://www.instagram.com/alice/posts/")
                job._init()
                job.initialize({"username": "alice", "post_id": "1", "post_date": datetime(2025, 1, 1)})
                try:
                    dl = job.get_downloader("ytdl")
                    self.assertIsInstance(dl, gdl_ytdl_dl.YoutubeDLDownloader)
                    module = gdl_ytdl_dl.ytdl.import_module(dl.config("module"))
                    ydl = gdl_ytdl_dl.ytdl.construct_YoutubeDL(module, dl, dl.ytdl_opts)
                    self.assertEqual(ydl.params["ffmpeg_location"], ffmpeg_exe)
                    self.assertTrue(yt_dlp.postprocessor.FFmpegPostProcessor(ydl).available)
                finally:
                    if job.archive is not None:
                        job.archive.close()

        # Verify _capture_gallery_dl_logs captures instagram and download loggers
        with rv._capture_gallery_dl_logs() as captured:
            logging.getLogger("instagram").warning("HTTP redirect to challenge page")
            logging.getLogger("download").error("Failed to download item")
        self.assertEqual(len(captured), 2)
        self.assertEqual(rv.classify_error_message(" ; ".join(captured)), "blocked")

    def test_sqlite_resume_reconciles_missing_files_stale_db_and_preserves_partial_runs(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            folder = root / "creator"
            archive_db = root / "creator.reelvault.sqlite3"
            args = rv.build_parser().parse_args(["creator", "--output", directory, "--manifest", "--retries", "0"])
            auth = rv.AuthConfig()

            profile_node = {
                "id": "77",
                "username": "creator",
                "full_name": "Creator",
                "is_private": False,
                "has_clips": False,
                "edge_owner_to_timeline_media": {"count": 2, "page_info": {"has_next_page": False}, "edges": []},
            }
            loader = rv._make_lookup_loader(args)
            try:
                profile_obj = Profile(loader.context, profile_node)
                summary = rv.ProfileSummary(
                    userid=77,
                    username="creator",
                    posts_count=rv.CountEstimate(2, "exact"),
                    reels_count=rv.CountEstimate(0, "exact"),
                    videos_count=rv.CountEstimate(1, "exact"),
                    reported_posts_count=rv.CountEstimate(2, "exact"),
                    profile_obj=profile_obj,
                )

                def _make_fake_download(fail_on_102: bool):
                    def _fake_download(job_self, url):
                        pf = job_self.pathfmt
                        Path(pf.realdirectory).mkdir(parents=True, exist_ok=True)
                        if "102" in url and fail_on_102:
                            # Simulate incomplete .part file + failed download
                            part_path = Path(pf.realdirectory) / (Path(pf.filename).name + ".part")
                            part_path.write_bytes(b"incomplete")
                            return False
                        Path(pf.temppath).write_bytes(b"valid-media-bytes")
                        return True
                    return _fake_download

                def _make_fake_items(extr_self, posts_payload):
                    extr_self.log = extr_self.log
                    for post in posts_payload:
                        extr_self._cursor = f"cursor_after_{post['pk']}"
                        kw_dir = {
                            "post_id": post["pk"],
                            "post_shortcode": post["code"],
                            "post_date": post["date"],
                            "date": post["date"],
                            "username": "creator",
                        }
                        yield Message.Directory, "", kw_dir
                        kw_url = {
                            **kw_dir,
                            "media_id": post["pk"],
                            "extension": post["ext"],
                            "video_url": f"https://offline.test/{post['pk']}.mp4" if post["ext"] == "mp4" else None,
                        }
                        yield Message.Url, f"https://offline.test/{post['pk']}.{post['ext']}", kw_url

                items_data = [
                    {"pk": "101", "code": "c101", "ext": "jpg", "date": datetime(2025, 1, 1, 10, 0, 0)},
                    {"pk": "102", "code": "c102", "ext": "mp4", "date": datetime(2025, 1, 2, 10, 0, 0)},
                ]

                job_cls = rv._make_gallery_dl_job_class()

                # Run 1: 101 succeeds, 102 fails -> partial run!
                def run1_job(*j_args, **j_kwargs):
                    job = job_cls(*j_args, **j_kwargs)
                    job.download = lambda u, js=job: _make_fake_download(True)(js, u)
                    return job

                with (
                    patch.object(rv, "_make_gallery_dl_job_class", return_value=run1_job),
                    patch.object(rv, "_run_gallery_dl_info", return_value={"username": "creator", "id": "77"}),
                    patch.object(gdl_ig.InstagramPostsExtractor, "items", lambda self: _make_fake_items(self, items_data)),
                    patch.object(gdl_ig.InstagramAvatarExtractor, "items", lambda self: iter(())),
                    patch.object(gdl_ig.InstagramReelsExtractor, "items", lambda self: iter(())),
                ):
                    with self.assertRaises(rv.ReelVaultError) as err_ctx:
                        rv._archive_profile_hybrid(
                            summary=summary,
                            loader=loader,
                            args=args,
                            auth=rv.AuthConfig(),
                            sections=["posts"],
                        )
                self.assertEqual(err_ctx.exception.category, "transient")
                # Partial run MUST NOT create a zip, MUST mark manifest incomplete, MUST save cursor and keep .part in posts/
                self.assertFalse((root / "creator.zip").exists())
                manifest = json.loads((root / "creator.manifest.json").read_text(encoding="utf-8"))
                self.assertFalse(manifest["complete"])
                state = rv._load_resume_state(folder)
                self.assertEqual(state["cursors"]["posts"], "cursor_after_102")
                self.assertTrue((folder / "01_posts" / "photos" / "2025-01-01_10-00-00_101.jpg").is_file())
                self.assertTrue((folder / "posts" / "2025-01-02_10-00-00_102.mp4.part").is_file())
                self.assertFalse((folder / "01_posts" / "metadata" / "2025-01-02_10-00-00_102.mp4.part").exists())

                # Verify SQLite DB has 101 only (not failed 102)
                conn = sqlite3.connect(archive_db)
                try:
                    rows = {r[0] for r in conn.execute("SELECT entry FROM archive").fetchall()}
                finally:
                    conn.close()
                self.assertIn("instagramposts_101_101", rows)
                self.assertNotIn("instagramposts_102_102", rows)

                # Now simulate stale DB: replace 101 with a 0-byte corrupt file while instagramposts_101_101 remains in SQLite DB
                p101 = folder / "01_posts" / "photos" / "2025-01-01_10-00-00_101.jpg"
                p101.write_bytes(b"")
                (folder / "posts" / "2025-01-02_10-00-00_102.mp4.part").unlink()

                # Run 2: reconcile detects 0-byte/missing 101, deletes stale SQLite entry, invalidates stale cursor,
                # and re-downloads BOTH 101 and 102!
                def run2_job(*j_args, **j_kwargs):
                    job = job_cls(*j_args, **j_kwargs)
                    job.download = lambda u, js=job: _make_fake_download(False)(js, u)
                    return job

                with (
                    patch.object(rv, "_make_gallery_dl_job_class", return_value=run2_job),
                    patch.object(rv, "_run_gallery_dl_info", return_value={"username": "creator", "id": "77"}),
                    patch.object(gdl_ig.InstagramPostsExtractor, "items", lambda self: _make_fake_items(self, items_data)),
                ):
                    dest_zip = rv._archive_profile_hybrid(
                        summary=summary,
                        loader=loader,
                        args=args,
                        auth=rv.AuthConfig(),
                        sections=["posts"],
                    )

                self.assertEqual(dest_zip, root / "creator.zip")
                self.assertTrue(dest_zip.is_file())
                self.assertTrue((folder / "01_posts" / "photos" / "2025-01-01_10-00-00_101.jpg").is_file())
                self.assertGreater((folder / "01_posts" / "photos" / "2025-01-01_10-00-00_101.jpg").stat().st_size, 0)
                self.assertTrue((folder / "01_posts" / "videos" / "2025-01-02_10-00-00_102.mp4").is_file())
                manifest2 = json.loads((root / "creator.manifest.json").read_text(encoding="utf-8"))
                self.assertTrue(manifest2["complete"])
                self.assertFalse(rv._state_path_for(folder).exists())
            finally:
                loader.close()

    def test_keyboard_interrupt_preserves_cursor_and_marks_manifest_incomplete(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            folder = root / "creator"
            args = rv.build_parser().parse_args(["creator", "--output", directory, "--manifest", "--retries", "0"])
            loader = rv._make_lookup_loader(args)
            try:
                profile_obj = Profile(
                    loader.context,
                    {"id": "77", "username": "creator", "is_private": False, "has_clips": False},
                )
                summary = rv.ProfileSummary(
                    userid=77,
                    username="creator",
                    posts_count=rv.CountEstimate(2, "exact"),
                    reels_count=rv.CountEstimate(0, "exact"),
                    videos_count=rv.CountEstimate(0, "exact"),
                    reported_posts_count=rv.CountEstimate(2, "exact"),
                    profile_obj=profile_obj,
                )
                job_cls = rv._make_gallery_dl_job_class()

                def interrupt_items(extr_self):
                    extr_self._cursor = "cursor_interrupt_1"
                    yield Message.Directory, "", {"post_id": "201", "post_shortcode": "c201", "post_date": datetime(2025, 1, 1), "date": datetime(2025, 1, 1), "username": "creator"}
                    raise KeyboardInterrupt()

                with (
                    patch.object(rv, "_make_gallery_dl_job_class", return_value=job_cls),
                    patch.object(gdl_ig.InstagramPostsExtractor, "items", interrupt_items),
                ):
                    with self.assertRaises(KeyboardInterrupt):
                        rv._archive_profile_hybrid(
                            summary=summary,
                            loader=loader,
                            args=args,
                            auth=rv.AuthConfig(),
                            sections=["posts"],
                        )

                self.assertFalse((root / "creator.zip").exists())
                state = rv._load_resume_state(folder)
                self.assertEqual(state["cursors"]["posts"], "cursor_interrupt_1")
                manifest = json.loads((root / "creator.manifest.json").read_text(encoding="utf-8"))
                self.assertFalse(manifest["complete"])
                self.assertEqual(manifest["error"], "KeyboardInterrupt")
            finally:
                loader.close()


if __name__ == "__main__":
    unittest.main()
