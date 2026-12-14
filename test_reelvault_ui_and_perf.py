"""Regression tests for ReelVault v0.2.0 reliability, performance, UI, progress, and doctor."""

from contextlib import redirect_stderr, redirect_stdout
from datetime import datetime
import io
import json
import os
from pathlib import Path
import sqlite3
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import MagicMock, patch
from zipfile import ZipFile

from gallery_dl.extractor import instagram as gdl_ig
from gallery_dl.extractor.message import Message
from instaloader import Profile

import instagram_archive as legacy
import reelvault as rv
import reelvault_ui as ui_mod


class ReelVaultReliabilityAndUITests(unittest.TestCase):
    def test_lazy_imports_defer_heavy_modules_and_rich(self):
        repo_root = repr(str(Path(__file__).resolve().parent))
        code = (
            f"import sys; sys.path.insert(0, {repo_root}); "
            "import reelvault; "
            "blocked = [m for m in ('gallery_dl', 'yt_dlp', 'imageio_ffmpeg', 'instaloader', 'rich') if m in sys.modules]; "
            "assert not blocked, f'Eagerly imported: {blocked}'"
        )
        proc = subprocess.run([sys.executable, "-c", code], capture_output=True, text=True, check=False)
        self.assertEqual(proc.returncode, 0, msg=proc.stderr or proc.stdout)

    def test_dotted_usernames_do_not_collide_on_zip_creation_or_audit(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            f1 = root / "john.doe"
            f2 = root / "john.smith"
            (f1 / "01_posts" / "photos").mkdir(parents=True)
            (f2 / "01_posts" / "photos").mkdir(parents=True)
            (f1 / "01_posts" / "photos" / "2025-01-01_00-00-00_1.jpg").write_bytes(b"doe")
            (f2 / "01_posts" / "photos" / "2025-01-01_00-00-00_2.jpg").write_bytes(b"smith")

            z1 = rv.write_archive(f1)
            z2 = rv.write_archive(f2)

            self.assertEqual(z1.name, "john.doe.zip")
            self.assertEqual(z2.name, "john.smith.zip")
            self.assertTrue(z1.is_file())
            self.assertTrue(z2.is_file())

            with ZipFile(z1) as arc1, ZipFile(z2) as arc2:
                self.assertIn("john.doe/01_posts/photos/2025-01-01_00-00-00_1.jpg", arc1.namelist())
                self.assertIn("john.smith/01_posts/photos/2025-01-01_00-00-00_2.jpg", arc2.namelist())

            self.assertTrue(legacy.audit_archive_folder(f1, verify_json=False)["has_zip"])
            self.assertTrue(legacy.audit_archive_folder(f2, verify_json=False)["has_zip"])

    def test_resume_cursor_pins_to_earliest_failure_and_clears_on_page_one_failure(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            folder = root / "creator"
            args = rv.build_parser().parse_args(["creator", "--output", directory, "--retries", "0"])
            loader = rv._make_lookup_loader(args)
            try:
                profile_obj = Profile(loader.context, {"id": "77", "username": "creator", "is_private": False, "has_clips": False})
                summary = rv.ProfileSummary(
                    userid=77,
                    username="creator",
                    posts_count=rv.CountEstimate(3, "exact"),
                    reels_count=rv.CountEstimate(0, "exact"),
                    videos_count=rv.CountEstimate(0, "exact"),
                    profile_obj=profile_obj,
                )
                job_cls = rv._make_gallery_dl_job_class()

                # Case A: Item 1 succeeds at cursor_p1, Item 2 fails at cursor_p1, Item 3 advances _cursor to cursor_p3
                def run_mid_fail(*j_args, **j_kwargs):
                    job = job_cls(*j_args, **j_kwargs)
                    def _dl(url, js=job):
                        pf = js.pathfmt
                        Path(pf.realdirectory).mkdir(parents=True, exist_ok=True)
                        if "102" in url:
                            return False
                        Path(pf.temppath).write_bytes(b"ok")
                        return True
                    job.download = _dl
                    return job

                def items_mid_fail(extr_self):
                    items = [
                        ("101", "cursor_p1", datetime(2025, 1, 1)),
                        ("102", "cursor_p1", datetime(2025, 1, 2)),
                        ("103", "cursor_p3", datetime(2025, 1, 3)),
                    ]
                    for pk, cur, dt in items:
                        extr_self._cursor = cur
                        kw = {"post_id": pk, "post_shortcode": f"c{pk}", "post_date": dt, "date": dt, "username": "creator"}
                        yield Message.Directory, "", kw
                        yield Message.Url, f"https://offline.test/{pk}.jpg", {**kw, "media_id": pk, "extension": "jpg"}

                with (
                    patch.object(rv, "_make_gallery_dl_job_class", return_value=run_mid_fail),
                    patch.object(gdl_ig.InstagramPostsExtractor, "items", items_mid_fail),
                ):
                    with self.assertRaises(rv.ReelVaultError):
                        rv._archive_profile_hybrid(summary=summary, loader=loader, args=args, auth=rv.AuthConfig(), sections=["posts"])

                state = rv._load_resume_state(folder)
                self.assertEqual(state["cursors"]["posts"], "cursor_p1")

                # Case B: Failure on page 1 (_cursor is None) clears stale cursor rather than keeping old cursor
                def run_p1_fail(*j_args, **j_kwargs):
                    job = job_cls(*j_args, **j_kwargs)
                    job.download = lambda _u: False
                    return job

                def items_p1_fail(extr_self):
                    extr_self._cursor = None
                    kw = {"post_id": "201", "post_shortcode": "c201", "post_date": datetime(2025, 1, 1), "date": datetime(2025, 1, 1), "username": "creator"}
                    yield Message.Directory, "", kw
                    yield Message.Url, "https://offline.test/201.jpg", {**kw, "media_id": "201", "extension": "jpg"}
                    extr_self._cursor = "cursor_later"

                with (
                    patch.object(rv, "_make_gallery_dl_job_class", return_value=run_p1_fail),
                    patch.object(gdl_ig.InstagramPostsExtractor, "items", items_p1_fail),
                ):
                    with self.assertRaises(rv.ReelVaultError):
                        rv._archive_profile_hybrid(summary=summary, loader=loader, args=args, auth=rv.AuthConfig(), sections=["posts"])

                state2 = rv._load_resume_state(folder)
                self.assertNotIn("posts", state2.get("cursors", {}))
            finally:
                loader.close()

    def test_incomplete_carousel_recovers_missing_slide_without_redownloading_present_slides(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            folder = root / "creator"
            cdir = folder / "01_posts" / "carousels" / "2025-01-01_10-00-00_300"
            cdir.mkdir(parents=True)
            (cdir / "01.jpg").write_bytes(b"slide-1-ok")
            # SQLite DB claims 2 slides were downloaded for carousel 300, but slide 2 is missing!
            db_path = root / "creator.reelvault.sqlite3"
            conn = sqlite3.connect(db_path)
            conn.execute("CREATE TABLE archive (entry TEXT PRIMARY KEY)")
            conn.executemany(
                "INSERT INTO archive VALUES (?)",
                [("instagramposts_300_3001",), ("instagramposts_300_3002",)],
            )
            conn.commit()
            conn.close()

            reused_ids: set[str] = set()
            carousel_slides: dict[int, set[int]] = {}
            reconciled = rv._reconcile_section_resume_state(
                folder,
                "posts",
                db_path,
                {},
                flat_layout=False,
                valid_ids_out=reused_ids,
                carousel_slides_out=carousel_slides,
            )
            self.assertEqual(reconciled, 2)
            self.assertNotIn("300", reused_ids)
            self.assertEqual(carousel_slides.get(300), {1})

            job_cls = rv._make_gallery_dl_job_class()
            downloaded_urls: list[str] = []
            with (
                patch.object(rv, "_make_gallery_dl_job_class") as _,
            ):
                pass
            args = rv.build_parser().parse_args(["creator", "--output", directory, "--retries", "0"])
            loader = rv._make_lookup_loader(args)
            try:
                profile_obj = Profile(loader.context, {"id": "77", "username": "creator", "is_private": False, "has_clips": False})
                summary = rv.ProfileSummary(
                    userid=77, username="creator",
                    posts_count=rv.CountEstimate(1, "exact"),
                    reels_count=rv.CountEstimate(0, "exact"),
                    videos_count=rv.CountEstimate(1, "exact"),
                    profile_obj=profile_obj,
                )

                def fake_dl_job(*j_args, **j_kwargs):
                    job = job_cls(*j_args, **j_kwargs)
                    def _dl(url, js=job):
                        downloaded_urls.append(url)
                        Path(js.pathfmt.realdirectory).mkdir(parents=True, exist_ok=True)
                        Path(js.pathfmt.temppath).write_bytes(b"slide-2-ok")
                        return True
                    job.download = _dl
                    return job

                def fake_carousel_items(_extr):
                    kw_dir = {"post_id": "300", "post_shortcode": "c300", "post_date": datetime(2025, 1, 1, 10, 0, 0), "date": datetime(2025, 1, 1, 10, 0, 0), "username": "creator", "count": 2}
                    yield Message.Directory, "", kw_dir
                    yield Message.Url, "https://offline.test/300_1.jpg", {**kw_dir, "media_id": "3001", "sidecar_media_id": "300", "num": 1, "extension": "jpg"}
                    yield Message.Url, "https://offline.test/300_2.mp4", {**kw_dir, "media_id": "3002", "sidecar_media_id": "300", "num": 2, "extension": "mp4", "video_url": "https://offline.test/300_2.mp4"}

                with (
                    patch.object(rv, "_make_gallery_dl_job_class", return_value=fake_dl_job),
                    patch.object(gdl_ig.InstagramPostsExtractor, "items", fake_carousel_items),
                ):
                    rv._archive_profile_hybrid(summary=summary, loader=loader, args=args, auth=rv.AuthConfig(), sections=["posts"])

                # Slide 1 on disk was skipped; missing slide 2 was fetched!
                self.assertEqual(downloaded_urls, ["https://offline.test/300_2.mp4"])
                self.assertTrue((cdir / "02.mp4").is_file())
            finally:
                loader.close()

    def test_atomic_resume_state_and_malformed_cursor_resilience(self):
        with TemporaryDirectory() as directory:
            folder = Path(directory) / "alice"
            folder.mkdir()
            rv._save_resume_state(folder, {"cursors": {"posts": "c1"}})
            leftover_tmps = [p for p in Path(directory).iterdir() if p.name.endswith(".state.tmp")]
            self.assertEqual(leftover_tmps, [])

            # Malformed nested cursors are safely normalized
            rv._state_path_for(folder).write_text(
                json.dumps({"cursors": {"posts": "c1", "bad_int": 123, "empty": ""}}),
                encoding="utf-8",
            )
            loaded = rv._load_resume_state(folder)
            self.assertEqual(loaded["cursors"], {"posts": "c1"})

            rv._state_path_for(folder).write_text(json.dumps({"cursors": "corrupt"}), encoding="utf-8")
            self.assertEqual(rv._load_resume_state(folder)["cursors"], {})

    def test_audit_clean_temp_is_scoped_to_recognized_archives_only(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            # Unrelated download in output root must NOT be deleted
            unrelated = root / "browser_download.iso.part"
            unrelated.write_bytes(b"keep-me")
            unrelated_dir = root / "random_folder"
            unrelated_dir.mkdir()
            unrelated_nested = unrelated_dir / "movie.mp4.part"
            unrelated_nested.write_bytes(b"keep-me-too")

            # Recognized archive folder cleanup DOES remove leftover .part/.temp inside archive
            archive_posts = root / "alice" / "01_posts" / "photos"
            archive_posts.mkdir(parents=True)
            (archive_posts / "2025-01-01_00-00-00_1.jpg").write_bytes(b"ok")
            archive_part = archive_posts / "incomplete.mp4.part"
            archive_part.write_bytes(b"partial")

            with redirect_stdout(io.StringIO()):
                rc = rv.run_audit(root, clean_temp=True)

            self.assertEqual(rc, 0)
            self.assertFalse(archive_part.exists())
            self.assertTrue(unrelated.is_file())
            self.assertTrue(unrelated_nested.is_file())

    def test_forced_instaloader_engine_handles_reposts_cleanly(self):
        args_default = rv.build_parser().parse_args(["alice", "--engine", "instaloader"])
        sections_auth = rv.resolve_sections(args_default, is_auth=True, is_own_account=False)
        self.assertNotIn("reposts", sections_auth)

        args_explicit = rv.build_parser().parse_args(["alice", "--engine", "instaloader", "--include", "posts,reposts"])
        with self.assertRaises(rv.ReelVaultError) as ctx:
            rv.resolve_sections(args_explicit, is_auth=True)
        self.assertEqual(ctx.exception.category, "validation")

    def test_doctor_and_version_run_offline_and_never_leak_cookies(self):
        with TemporaryDirectory() as directory:
            cookie_file = Path(directory) / "cookies.txt"
            secret = "SUPER_SECRET_COOKIE_VAL_998877"
            cookie_file.write_text(
                f"# Netscape HTTP Cookie File\n.instagram.com\tTRUE\t/\tTRUE\t2147483647\tsessionid\t{secret}\n",
                encoding="utf-8",
            )
            out = io.StringIO()
            err = io.StringIO()
            with redirect_stdout(out), redirect_stderr(err):
                rc = rv.main(["--doctor", "--cookies-file", str(cookie_file), "--output", directory])
            self.assertEqual(rc, 0)
            combined = out.getvalue() + err.getvalue()
            self.assertIn("ReelVault", combined)
            self.assertIn("FFmpeg", combined)
            self.assertIn("sessionid=present", combined)
            self.assertNotIn(secret, combined)

            with self.assertRaises(SystemExit) as ver_exit:
                with redirect_stdout(io.StringIO()):
                    rv.main(["--version"])
            self.assertEqual(ver_exit.exception.code, 0)

    def test_ui_rich_rendering_no_color_and_cp1252_fallback(self):
        from rich.console import Console

        summary = rv.ProfileSummary(
            userid=42,
            username="alice",
            full_name="Alice",
            followers=1200,
            followees=80,
            is_verified=True,
            posts_count=rv.CountEstimate(36, "partial", "quick preview limit 36"),
            reels_count=rv.CountEstimate(5, "exact"),
            videos_count=rv.CountEstimate(10, "partial", "incl. 2 carousel video(s)"),
        )
        buf = io.StringIO()
        console = Console(file=buf, force_terminal=True, width=100, no_color=False)
        ui = ui_mod.ReelVaultUI(_console=console, _err_console=console, _force_rich=True)
        ui.render_profile_summary(summary, ["profile", "posts", "reels"], rv.format_profile_summary)
        rendered = buf.getvalue()
        self.assertIn("@alice", rendered)
        self.assertIn("1,200", rendered)
        self.assertIn("partial", rendered)

        ui.render_completion_summary(
            username="alice",
            stats={"total_media": 5, "total_bytes": 2048},
            elapsed=1.2,
            destination=Path("out/alice.zip"),
            no_zip=False,
            downloaded=4,
            skipped=1,
            plain_size_str="2.00 KB",
        )
        self.assertIn("Archived @alice", buf.getvalue())
        self.assertIn("4 new", buf.getvalue())

        # cp1252 encoding safety check
        cp_stream = io.TextIOWrapper(io.BytesIO(), encoding="cp1252")
        syms = ui_mod.detect_symbols(cp_stream)
        self.assertTrue(syms.use_ascii_box)
        self.assertEqual(syms.ok, "[OK]")

        # NO_COLOR check
        with patch.dict(os.environ, {"NO_COLOR": "1"}):
            self.assertTrue(ui_mod.is_color_disabled(False))

    def test_gallery_dl_progress_adapter_and_pre_expansion_reel_skip(self):
        out_buf = io.StringIO()
        err_buf = io.StringIO()
        ui = ui_mod.ReelVaultUI(verbose=False)
        with redirect_stdout(out_buf), redirect_stderr(err_buf):
            with ui.download_progress("creator", ["reels"]) as tracker:
                adapter = tracker.make_gdl_output("reels")
                adapter.start("D:/archives/creator/reels/2025-01-01_123.mp4")
                adapter.progress(1000, 500, 250)
                adapter.success("D:/archives/creator/reels/2025-01-01_123.mp4")
                adapter.skip("D:/archives/creator/reels/2025-01-01_999.mp4")
                self.assertEqual(tracker.downloaded, 1)
                self.assertEqual(tracker.skipped, 1)

        # In non-verbose mode, raw file paths are NOT spammed to stdout/stderr
        self.assertNotIn("2025-01-01_123.mp4", out_buf.getvalue() + err_buf.getvalue())

        # Verify pre-expansion Reels skip filter avoids api.media() for archived IDs
        with TemporaryDirectory() as directory:
            args = rv.build_parser().parse_args(["creator", "--output", directory])
            kv = rv._configure_gallery_dl(
                folder=Path(directory) / "creator",
                section="reels",
                args=args,
                auth=rv.AuthConfig(),
                archive_db=None,
                ffmpeg_exe=None,
            )
            from gallery_dl import config as gdl_config

            job_cls = rv._make_gallery_dl_job_class()
            reels_payload = [
                {"media": {"pk": "111", "code": "old_reel"}},
                {"media": {"pk": "222", "code": "new_reel"}},
            ]
            media_calls: list[str] = []

            def fake_media(self_api, code):
                media_calls.append(code)
                return [{
                    "pk": "222",
                    "code": code,
                    "media_type": 2,
                    "taken_at": 1735689600,
                    "caption": None,
                    "user": {"pk": "77", "username": "creator", "full_name": "Creator"},
                    "image_versions2": {"candidates": [{"url": "https://offline.test/222.jpg", "width": 1080, "height": 1920}]},
                    "video_versions": [{"url": "https://offline.test/222.mp4", "width": 1080, "height": 1920}],
                }]

            with gdl_config.apply(kv):
                with (
                    patch.object(gdl_ig.InstagramAPI, "user", return_value={"id": "77", "username": "creator"}),
                    patch.object(gdl_ig.InstagramAPI, "user_reels", return_value=iter(reels_payload)),
                    patch.object(gdl_ig.InstagramAPI, "media", fake_media),
                ):
                    job = job_cls("https://www.instagram.com/creator/reels/", skip_ids={111})
                    job.download = lambda _u: False  # keep offline
                    job.run()

            # Only the NEW reel (222) called api.media(); archived reel (111) skipped before api.media()!
            self.assertEqual(media_calls, ["new_reel"])

    def test_write_archive_progress_callback_and_single_media_post_reuse(self):
        with TemporaryDirectory() as directory:
            folder = Path(directory) / "sample"
            folder.mkdir()
            (folder / "a.jpg").write_bytes(b"A" * 4096)
            (folder / "b.mp4").write_bytes(b"B" * 8192)
            seen: list[tuple[str, int, int, int]] = []
            zpath = rv.write_archive(folder, progress_cb=lambda f, c, d, t: seen.append((f, c, d, t)))
            self.assertTrue(zpath.is_file())
            self.assertGreaterEqual(len(seen), 2)
            self.assertEqual(seen[-1][2], 4096 + 8192)
            self.assertEqual(seen[-1][3], 4096 + 8192)

        # Single media download fetches Post.from_shortcode ONCE (reused via post_obj)
        with (
            TemporaryDirectory() as directory,
            patch.object(rv, "resolve_auth", return_value=rv.AuthConfig()),
            patch.object(rv, "_make_lookup_loader") as make_loader,
            patch.object(rv, "_apply_auth_to_loader", side_effect=lambda _l, a: a),
            patch.object(rv, "Post") as rv_post_cls,
            patch.object(legacy, "Post") as leg_post_cls,
        ):
            loader = make_loader.return_value.__enter__.return_value
            loader.context.has_stored_errors = False
            loader.context.error_log = []
            fake_post = MagicMock()
            fake_post.shortcode = "D_abc123"
            fake_post.mediaid = 999111
            fake_post.is_video = False
            fake_post.typename = "GraphImage"
            fake_post.date_utc = datetime(2025, 1, 1)
            fake_post.owner_username = "creator"
            rv_post_cls.from_shortcode.return_value = fake_post

            with redirect_stdout(io.StringIO()):
                rc = rv.main(["https://www.instagram.com/p/D_abc123/", "--output", directory, "--no-zip"])

            self.assertEqual(rc, 0)
            rv_post_cls.from_shortcode.assert_called_once()
            leg_post_cls.from_shortcode.assert_not_called()

    def test_direct_non_interactive_download_skips_preview_inventory_and_duplicate_info(self):
        with (
            TemporaryDirectory() as directory,
            patch.object(rv, "resolve_auth", return_value=rv.AuthConfig()),
            patch.object(rv, "_make_lookup_loader") as make_loader,
            patch.object(rv, "_apply_auth_to_loader", side_effect=lambda _l, a: a),
            patch.object(rv, "Profile") as profiles_cls,
            patch.object(rv, "scan_profile_inventory_gallery_dl") as scan_mock,
            patch.object(rv, "_archive_profile_hybrid", return_value=Path(directory) / "alice.zip"),
        ):
            loader = make_loader.return_value.__enter__.return_value
            loader.context.error_log = []
            loader._reelvault_engine = "auto"
            loader._reelvault_delay = 0.0
            loader._reelvault_full_preview = False
            loader._reelvault_skip_inventory = False
            prof = MagicMock()
            prof.userid = 42
            prof.username = "alice"
            prof.is_private = False
            prof._node = {"is_verified": False, "media_count": 10}
            profiles_cls.from_username.return_value = prof

            with redirect_stdout(io.StringIO()):
                rc = rv.main(["alice", "--output", directory])
            self.assertEqual(rc, 0)
            scan_mock.assert_not_called()

    def test_audit_ignores_generic_docs_index_and_non_archive_dirs(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            docs_dir = root / "docs"
            docs_dir.mkdir()
            (docs_dir / "INDEX.md").write_text("# My Project Docs\n", encoding="utf-8")
            part = docs_dir / "browser.iso.part"
            part.write_bytes(b"download-in-progress")

            plain_posts = root / "notes" / "posts"
            plain_posts.mkdir(parents=True)
            nested_part = plain_posts / "draft.part"
            nested_part.write_bytes(b"keep-draft")

            with redirect_stdout(io.StringIO()):
                rc = rv.run_audit(root, clean_temp=True)
            self.assertEqual(rc, 0)
            self.assertTrue(part.is_file())
            self.assertTrue(nested_part.is_file())

    def test_preview_image_does_not_mask_missing_video_or_pollute_photos(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            folder = root / "creator"
            (folder / "posts").mkdir(parents=True)
            # Single-video post where only preview JPEG survived (missing .mp4)
            (folder / "posts" / "2025-01-01_00-00-00_555p.jpg").write_bytes(b"thumb")
            # Carousel where slide 1 is photo and slide 2 video is missing (only 2p.jpg survived)
            (folder / "posts" / "2025-01-01_00-00-00_300_1.jpg").write_bytes(b"slide1")
            (folder / "posts" / "2025-01-01_00-00-00_300_2p.jpg").write_bytes(b"slide2thumb")

            legacy.organize_archive(folder)
            self.assertTrue((folder / "01_posts" / "thumbnails" / "2025-01-01_00-00-00_555p.jpg").is_file())
            self.assertFalse((folder / "01_posts" / "photos" / "2025-01-01_00-00-00_555p.jpg").exists())
            self.assertTrue((folder / "01_posts" / "thumbnails" / "2025-01-01_00-00-00_300_02.jpg").is_file())
            self.assertFalse((folder / "01_posts" / "carousels" / "2025-01-01_00-00-00_300" / "02.jpg").exists())

            c_slides: dict[int, set[int]] = {}
            c_vid_slides: dict[int, set[int]] = {}
            v_ids: set[int] = set()
            valid, _ = rv._collect_valid_media_ids_for_section(
                folder,
                "posts",
                carousel_slides_out=c_slides,
                carousel_video_slides_out=c_vid_slides,
                video_ids_out=v_ids,
            )
            self.assertNotIn("555", valid)
            self.assertEqual(legacy.collect_existing_media_ids(folder / "01_posts"), {300})
            self.assertEqual(c_slides.get(300), {1})
            self.assertEqual(c_vid_slides.get(300), None)
            self.assertNotIn(555, v_ids)

            job_cls = rv._make_gallery_dl_job_class()
            downloaded: list[str] = []
            from gallery_dl import config as gdl_config

            kv = rv._configure_gallery_dl(
                folder=folder,
                section="posts",
                args=rv.build_parser().parse_args(["creator", "--output", directory]),
                auth=rv.AuthConfig(),
                archive_db=None,
                ffmpeg_exe=None,
            )

            def fake_dl_job(*j_args, **j_kwargs):
                job = job_cls(*j_args, **j_kwargs)
                def _dl(url, js=job):
                    downloaded.append(url)
                    Path(js.pathfmt.realdirectory).mkdir(parents=True, exist_ok=True)
                    Path(js.pathfmt.temppath).write_bytes(b"video-data")
                    return True
                job.download = _dl
                return job

            def fake_items(_extr):
                kw555 = {"post_id": "555", "post_shortcode": "p555", "post_date": datetime(2025, 1, 1), "date": datetime(2025, 1, 1), "username": "creator", "count": 1}
                yield Message.Directory, "", kw555
                yield Message.Url, "https://offline.test/555.mp4", {**kw555, "media_id": "555", "extension": "mp4", "video_url": "https://offline.test/555.mp4"}
                kw300 = {"post_id": "300", "post_shortcode": "p300", "post_date": datetime(2025, 1, 1), "date": datetime(2025, 1, 1), "username": "creator", "count": 2}
                yield Message.Directory, "", kw300
                yield Message.Url, "https://offline.test/300_1.jpg", {**kw300, "media_id": "3001", "sidecar_media_id": "300", "num": 1, "extension": "jpg"}
                yield Message.Url, "https://offline.test/300_2.mp4", {**kw300, "media_id": "3002", "sidecar_media_id": "300", "num": 2, "extension": "mp4", "video_url": "https://offline.test/300_2.mp4"}

            with (
                gdl_config.apply(kv),
                patch.object(gdl_ig.InstagramPostsExtractor, "items", fake_items),
            ):
                tok_s = rv._ACTIVE_CAROUSEL_SLIDES.set(c_slides)
                tok_vs = rv._ACTIVE_CAROUSEL_VIDEO_SLIDES.set(c_vid_slides)
                tok_v = rv._ACTIVE_VIDEO_MEDIA_IDS.set(v_ids)
                try:
                    job = fake_dl_job("https://www.instagram.com/creator/posts/", skip_ids={300, 555})
                    rc = job.run()
                finally:
                    rv._ACTIVE_VIDEO_MEDIA_IDS.reset(tok_v)
                    rv._ACTIVE_CAROUSEL_VIDEO_SLIDES.reset(tok_vs)
                    rv._ACTIVE_CAROUSEL_SLIDES.reset(tok_s)
            self.assertEqual(rc, 0)
            self.assertEqual(downloaded, ["https://offline.test/555.mp4", "https://offline.test/300_2.mp4"])

    def test_dedupe_reels_reconciles_unprefixed_carousel_rows(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            folder = root / "creator"
            cdir = folder / "01_posts" / "carousels" / "2025-01-01_00-00-00_400"
            cdir.mkdir(parents=True)
            (cdir / "01.jpg").write_bytes(b"slide-1")

            db_path = root / "creator.reelvault.sqlite3"
            conn = sqlite3.connect(db_path)
            conn.execute("CREATE TABLE archive (entry TEXT PRIMARY KEY)")
            conn.executemany(
                "INSERT INTO archive (entry) VALUES (?)",
                [("instagram400_4001",), ("instagram400_4002",)],
            )
            conn.commit()
            conn.close()

            valid_ids: set[str] = set()
            c_slides: dict[int, set[int]] = {}
            reconciled = rv._reconcile_section_resume_state(
                folder,
                "posts",
                db_path,
                {},
                dedupe_reels=True,
                valid_ids_out=valid_ids,
                carousel_slides_out=c_slides,
            )
            self.assertEqual(reconciled, 2)
            self.assertNotIn("400", valid_ids)
            conn = sqlite3.connect(db_path)
            remaining = conn.execute("SELECT entry FROM archive").fetchall()
            conn.close()
            self.assertEqual(remaining, [])

    def test_real_gallery_dl_stop_extraction_on_fast_update_since_and_max_count(self):
        from gallery_dl import config as gdl_config

        with TemporaryDirectory() as directory:
            folder = Path(directory) / "creator"
            folder.mkdir()
            job_cls = rv._make_gallery_dl_job_class()

            def _run_case(*, fast_update=False, since_dt=None, max_count=None, skip_ids=None):
                kv = rv._configure_gallery_dl(
                    folder=folder,
                    section="posts",
                    args=rv.build_parser().parse_args(["creator", "--output", directory]),
                    auth=rv.AuthConfig(),
                    archive_db=None,
                    ffmpeg_exe=None,
                )
                def fake_items(_extr):
                    for idx, dt in enumerate((datetime(2025, 2, 1), datetime(2024, 1, 1)), start=1):
                        kw = {"post_id": str(100 + idx), "post_shortcode": f"p{idx}", "post_date": dt, "date": dt, "username": "creator", "count": 1}
                        yield Message.Directory, "", kw
                        yield Message.Url, f"https://offline.test/{idx}.jpg", {**kw, "media_id": str(100 + idx), "extension": "jpg"}
                with gdl_config.apply(kv), patch.object(gdl_ig.InstagramPostsExtractor, "items", fake_items):
                    job = job_cls(
                        "https://www.instagram.com/creator/posts/",
                        fast_update=fast_update,
                        since_dt=since_dt,
                        max_count=max_count,
                        skip_ids=skip_ids,
                    )
                    job.download = lambda _u, js=job: (
                        Path(js.pathfmt.realdirectory).mkdir(parents=True, exist_ok=True)
                        or Path(js.pathfmt.temppath).write_bytes(b"ok") is None
                        or True
                    )
                    rc = job.run()
                return rc, job.stopped_early

            rc1, stopped1 = _run_case(fast_update=True, skip_ids={101})
            self.assertEqual(rc1, 0)
            self.assertTrue(stopped1)

            rc2, stopped2 = _run_case(since_dt=datetime(2025, 1, 1))
            self.assertEqual(rc2, 0)
            self.assertTrue(stopped2)

            rc3, stopped3 = _run_case(max_count=1)
            self.assertEqual(rc3, 0)
            self.assertTrue(stopped3)

    def test_cold_start_malformed_cookie_file_no_nameerror_and_redacts_secret(self):
        with TemporaryDirectory() as directory:
            bad_cookie = Path(directory) / "bad_cookies.txt"
            bad_cookie.write_text("CORRUPT_LINE SECRET_TOKEN_XYZ_999\n", encoding="utf-8")
            repo_root = repr(str(Path(__file__).resolve().parent))
            code = (
                f"import sys; sys.path.insert(0, {repo_root}); "
                "import reelvault as rv; "
                f"raise SystemExit(rv.main(['@alice', '--cookies-file', {repr(str(bad_cookie))}, '--dry-run']))"
            )
            proc = subprocess.run([sys.executable, "-c", code], capture_output=True, text=True, check=False)
            combined = proc.stdout + "\n" + proc.stderr
            self.assertNotEqual(proc.returncode, 0)
            self.assertNotIn("NameError", combined)
            self.assertNotIn("SECRET_TOKEN_XYZ_999", combined)
            self.assertIn("invalid Netscape cookie format", combined)

    def test_null_cursors_resume_state_and_atomic_write_cleanup(self):
        with TemporaryDirectory() as directory:
            folder = Path(directory) / "alice"
            (folder / "01_posts").mkdir(parents=True)
            rv._state_path_for(folder).write_text('{"cursors": null}', encoding="utf-8")
            loaded = rv._load_resume_state(folder)
            self.assertEqual(loaded["cursors"], {})

            # Simulate passing unnormalized state directly into _reconcile_section_resume_state
            raw_state = {"cursors": None}
            rv._reconcile_section_resume_state(folder, "posts", None, raw_state)
            self.assertEqual(raw_state["cursors"], {})

            with patch.object(rv.json, "dump", side_effect=TypeError("cannot serialize")):
                with self.assertRaises(TypeError):
                    rv._save_resume_state(folder, {"cursors": {"posts": object()}})
            leftover = [p for p in Path(directory).iterdir() if p.name.endswith(".state.tmp")]
            self.assertEqual(leftover, [])

    def test_quick_preview_exact_page_count_with_real_pagination_graphql(self):
        page_requests = {"posts": 0, "reels": 0}

        def make_resp(page_idx: int, is_reels: bool) -> MagicMock:
            nodes = []
            start = page_idx * 12
            for i in range(12):
                pk = str((2000 if is_reels else 1000) + start + i)
                if is_reels:
                    nodes.append({"node": {"media": {"pk": pk, "code": f"r{pk}", "media_type": 2}}})
                else:
                    nodes.append({"node": {"pk": pk, "code": f"p{pk}", "media_type": 1}})
            has_next = page_idx < 3
            payload = {
                "data": {
                    "xdt_api__v1__feed": {
                        "edges": nodes,
                        "page_info": {"has_next_page": has_next, "end_cursor": f"c_{page_idx + 1}" if has_next else None},
                    }
                }
            }
            resp = MagicMock()
            resp.text = json.dumps(payload)
            return resp

        from gallery_dl import exception as gdl_exc

        class FakeExtractor:
            root = "https://www.instagram.com"
            csrf_token = "csrf"
            exc = gdl_exc
            _cursor = None
            _update_cursor = gdl_ig.InstagramExtractor._update_cursor
            _init_cursor = gdl_ig.InstagramExtractor._init_cursor

            def __init__(self):
                self._cfg = {"cursor": True}

            def config(self, key, default=None):
                return self._cfg.get(key, default)

            def sleep(self, *_a, **_kw):
                return None

            class log:
                @staticmethod
                def debug(*_a, **_kw):
                    pass

            def request(self, _url, *, method="POST", headers=None, data=None):
                opname = data.get("fb_api_req_friendly_name", "")
                if "Reels" in opname:
                    idx = page_requests["reels"]
                    page_requests["reels"] += 1
                    return make_resp(idx, True)
                idx = page_requests["posts"]
                page_requests["posts"] += 1
                return make_resp(idx, False)

        fake_extr = FakeExtractor()
        fake_api = gdl_ig.InstagramAPI(fake_extr)
        fake_api._prepare_graphql = lambda opname, variables, fieldname, path="": (
            {"X-CSRFToken": "csrf"},
            {"fb_api_req_friendly_name": opname, "variables": json.dumps(variables), "doc_id": "1"},
        )
        fake_api._load_graphql = lambda text, _field: json.loads(text)["data"]["xdt_api__v1__feed"]
        fake_api.user = lambda _h, check_private=True: {"pk": "77", "id": "77", "username": "creator", "media_count": 48, "has_clips": True}
        fake_extr.api = fake_api
        fake_extr.initialize = lambda: None

        with TemporaryDirectory() as tmpdir, patch.object(rv, "_get_gdl_cache_file", return_value=str(Path(tmpdir) / "gdl.sqlite3")):
            from gallery_dl import extractor as gdl_extractor
            with patch.object(gdl_extractor, "find", return_value=fake_extr):
                _, posts_c, reels_c, _, _ = rv.scan_profile_inventory_gallery_dl(
                    "creator",
                    rv.AuthConfig(),
                    max_items=rv.QUICK_PREVIEW_MAX_ITEMS,
                )
        self.assertEqual(posts_c.value, 36)
        self.assertEqual(posts_c.precision, "partial")
        self.assertEqual(reels_c.value, 36)
        self.assertEqual(reels_c.precision, "partial")
        self.assertEqual(page_requests["posts"], 3)
        self.assertEqual(page_requests["reels"], 3)

    def test_unreadable_archive_path_fails_audit_and_write_archive(self):
        with TemporaryDirectory() as directory:
            folder = Path(directory) / "creator"
            posts = folder / "01_posts"
            locked = posts / "locked_subdir"
            locked.mkdir(parents=True)
            (posts / "2025-01-01_00-00-00_1.jpg").write_bytes(b"ok")

            orig_scandir = legacy.os.scandir

            def flaky_scandir(target):
                if Path(target).name == "locked_subdir":
                    raise PermissionError(13, "Permission denied", str(target))
                return orig_scandir(target)

            with patch.object(legacy.os, "scandir", side_effect=flaky_scandir):
                report = legacy.audit_archive_folder(folder)
                self.assertFalse(report["healthy"])
                self.assertTrue(report["unreadable_paths"])

                with self.assertRaises(PermissionError):
                    legacy.write_archive(folder)
                self.assertFalse(legacy.zip_path_for(folder).exists())

    def test_rich_markup_escape_in_doctor_and_profile_summary(self):
        from rich.console import Console

        con = Console(record=True, force_terminal=True, width=120)
        ui = ui_mod.ReelVaultUI(_console=con, _force_rich=True)
        checks = [
            ui_mod.DoctorCheck(
                name="browser-cookie3",
                status="INFO",
                detail="not installed",
                hint='Optional Chromium cookies: pip install "reelvault[browser-cookies]"',
            )
        ]
        ui.render_doctor_report(checks)
        summary = rv.ProfileSummary(
            userid=123,
            username="creator",
            full_name="Test [Creator]",
            biography="Links [here] & [there]",
            posts_count=rv.CountEstimate(5, "exact"),
        )
        ui.render_profile_summary(summary, ["posts"], rv.format_profile_summary)
        ui.render_completion_summary(
            username="creator",
            stats={"total_media": 2, "total_bytes": 2048, "sections": {}},
            elapsed=1.0,
            destination=Path("creator.zip"),
            no_zip=False,
            plain_size_str="",
        )
        out = con.export_text()
        normalized = " ".join(out.split())
        self.assertIn('pip install "reelvault[browser-cookies]"', normalized)
        self.assertIn("[here]", out)
        self.assertIn("(2.0 KB)", out)
        self.assertNotIn("()", out)


if __name__ == "__main__":
    unittest.main()
