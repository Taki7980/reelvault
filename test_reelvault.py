from contextlib import redirect_stderr, redirect_stdout
from datetime import datetime
import io
import json
import os
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import MagicMock, patch
from zipfile import ZipFile

from gallery_dl import dt as gdl_dt, formatter as gdl_formatter
from instaloader.exceptions import (
    LoginRequiredException,
    ProfileNotExistsException,
    QueryReturnedForbiddenException,
    TooManyRequestsException,
)
from instaloader.nodeiterator import NodeIterator

import instagram_archive as legacy
import reelvault as rv


def _make_mock_profile(
    *,
    userid=101,
    username="sample",
    full_name="Sample User",
    biography="Bio text",
    external_url="https://example.com",
    followers=500,
    followees=120,
    mediacount=2,
    igtvcount=0,
    is_private=False,
    followed_by_viewer=False,
    node=None,
    page_user=None,
):
    profile = MagicMock()
    profile.userid = userid
    profile.username = username
    profile.full_name = full_name
    profile.biography = biography
    profile.external_url = external_url
    profile.followers = followers
    profile.followees = followees
    profile.mediacount = mediacount
    profile.igtvcount = igtvcount
    profile.is_private = is_private
    profile.followed_by_viewer = followed_by_viewer
    profile._node = node if node is not None else {"is_verified": True, "has_clips": False}
    profile._page_user = page_user
    return profile


class ReelVaultTests(unittest.TestCase):
    def test_interactive_no_args_prompts_target_first_then_lookup_then_destination(self):
        with (
            TemporaryDirectory() as directory,
            patch.object(rv, "resolve_auth", return_value=rv.AuthConfig()),
            patch.object(rv, "_make_lookup_loader") as make_loader,
            patch.object(rv, "Profile") as profiles_cls,
            patch.object(rv, "_archive_profile_hybrid") as hybrid,
            patch("builtins.input", side_effect=["https://www.instagram.com/Alice/?igsh=1", directory]) as prompt,
        ):
            loader = make_loader.return_value.__enter__.return_value
            loader.context.error_log = []
            profiles_cls.from_username.return_value = _make_mock_profile(
                userid=42,
                username="alice",
                mediacount=2,
                node={
                    "is_verified": True,
                    "has_clips": False,
                    "edge_owner_to_timeline_media": {
                        "count": 2,
                        "page_info": {"has_next_page": False},
                        "edges": [
                            {"node": {"id": "1", "__typename": "GraphImage", "is_video": False}},
                            {
                                "node": {
                                    "id": "2",
                                    "__typename": "GraphSidecar",
                                    "edge_sidecar_to_children": {
                                        "edges": [
                                            {"node": {"is_video": False}},
                                            {"node": {"is_video": True}},
                                        ]
                                    },
                                }
                            },
                        ],
                    },
                },
            )
            hybrid.return_value = Path(directory) / "alice.zip"
            buf = io.StringIO()
            with redirect_stdout(buf):
                rc = rv.main([])

            self.assertEqual(rc, 0)
            # Prompt order: target FIRST, destination SECOND
            self.assertIn("Instagram URL", prompt.call_args_list[0].args[0])
            self.assertIn("Destination folder", prompt.call_args_list[1].args[0])
            output = buf.getvalue()
            self.assertIn("Profile: @alice [verified]", output)
            self.assertIn("Posts: 2", output)
            self.assertIn("Reels tab: 0", output)
            self.assertIn("Videos (incl. carousel): 1 (incl. 1 carousel video(s))", output)
            hybrid.assert_called_once()
            self.assertEqual(hybrid.call_args.kwargs["args"].output, Path(directory).resolve())

    def test_interactive_stops_before_destination_when_profile_not_found_or_blocked(self):
        cases = [
            ("not_found", ProfileNotExistsException("Profile missing does not exist."), []),
            ("blocked", QueryReturnedForbiddenException("403 Forbidden challenge_required"), []),
            ("blocked", ProfileNotExistsException("Profile x does not exist."), ["HTTP 403 challenge"]),
            ("auth_required", LoginRequiredException("Login required"), []),
            ("rate_limited", TooManyRequestsException("429 Too Many Requests"), []),
        ]
        for expected_cat, exc, err_log in cases:
            with (
                self.subTest(expected_cat=expected_cat, exc=type(exc).__name__),
                patch.object(rv, "resolve_auth", return_value=rv.AuthConfig()),
                patch.object(rv, "_make_lookup_loader") as make_loader,
                patch.object(rv, "Profile") as profiles_cls,
                patch.object(rv.time, "sleep"),
                patch("builtins.input", side_effect=["@target"]) as prompt,
            ):
                loader = make_loader.return_value.__enter__.return_value
                loader.context.error_log = list(err_log)
                profiles_cls.from_username.side_effect = exc
                err_buf = io.StringIO()
                with redirect_stderr(err_buf):
                    rc = rv.main([])
                self.assertEqual(rc, 1)
                self.assertEqual(prompt.call_count, 1)  # Never reached destination prompt
                self.assertIn(f"[{expected_cat}]", err_buf.getvalue())

    def test_private_profile_displays_details_and_stops_before_destination(self):
        with (
            patch.object(rv, "resolve_auth", return_value=rv.AuthConfig()),
            patch.object(rv, "_make_lookup_loader") as make_loader,
            patch.object(rv, "Profile") as profiles_cls,
            patch("builtins.input", side_effect=["@secret"]) as prompt,
        ):
            loader = make_loader.return_value.__enter__.return_value
            loader.context.error_log = []
            profiles_cls.from_username.return_value = _make_mock_profile(
                username="secret",
                is_private=True,
                mediacount=15,
                node={"is_verified": False},
            )
            out_buf = io.StringIO()
            err_buf = io.StringIO()
            with redirect_stdout(out_buf), redirect_stderr(err_buf):
                rc = rv.main([])
            self.assertEqual(rc, 1)
            self.assertEqual(prompt.call_count, 1)
            self.assertIn("Visibility: Private (access restricted)", out_buf.getvalue())
            self.assertIn("Reels tab: unknown (private profile)", out_buf.getvalue())
            self.assertIn("[private]", err_buf.getvalue())

    def test_destination_validation_rejects_bad_paths(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            existing_file = root / "not_a_dir.txt"
            existing_file.write_text("hi", encoding="utf-8")

            with self.assertRaises(rv.ReelVaultError) as ctx_file:
                rv.validate_destination(str(existing_file))
            self.assertEqual(ctx_file.exception.category, "validation")

            with self.assertRaises(rv.ReelVaultError):
                rv.validate_destination("D:\\Bad<Path>\\Out")

            with self.assertRaises(rv.ReelVaultError):
                rv.validate_destination("D:\\Bad:Colon\\Out")

            valid = rv.validate_destination(f'"{root / "new_dest"}"')
            self.assertEqual(valid, (root / "new_dest").resolve())

    def test_counts_partial_on_large_profile_without_expensive_scan(self):
        with (
            patch.object(rv, "resolve_auth", return_value=rv.AuthConfig()),
            patch.object(rv, "_make_lookup_loader") as make_loader,
            patch.object(rv, "Profile") as profiles_cls,
        ):
            loader = make_loader.return_value.__enter__.return_value
            loader.context.error_log = []

            # Simulate NodeIterator with 1 page of 12 posts and has_next_page=True (no per-item calls).
            first_posts_page = {
                "edges": [
                    {"node": {"id": str(i), "__typename": "GraphVideo" if i % 3 == 0 else "GraphImage", "is_video": i % 3 == 0}}
                    for i in range(12)
                ],
                "page_info": {"has_next_page": True, "end_cursor": "cursor_2"},
            }
            first_reels_page = {
                "edges": [
                    {"node": {"media": {"pk": "9001", "code": "reel1", "media_type": 2}}},
                    {"node": {"media": {"pk": "0", "code": "reel0", "media_type": 2}}},
                ],
                "page_info": {"has_next_page": True, "end_cursor": "rcursor_2"},
            }
            profile = _make_mock_profile(
                username="creator",
                mediacount=450,
                node={"is_verified": False, "has_clips": True},
            )
            profile.get_posts.return_value = NodeIterator(
                loader.context, "q1", lambda r: r, lambda n: (_ for _ in ()).throw(AssertionError("Should not wrap nodes")),
                first_data=first_posts_page,
            )
            profile.get_reels.return_value = NodeIterator(
                loader.context, "q2", lambda r: r, lambda n: (_ for _ in ()).throw(AssertionError("Should not wrap reels")),
                first_data=first_reels_page,
            )
            profiles_cls.from_username.return_value = profile

            buf = io.StringIO()
            with redirect_stdout(buf):
                rc = rv.main(["--dry-run", "creator", "--no-cookies"])
            self.assertEqual(rc, 0)
            out = buf.getvalue()
            self.assertIn("Posts: 450", out)
            self.assertIn("Reels tab: 2+ (partial", out)
            self.assertIn("Videos (incl. carousel): 5+ (partial", out)
            self.assertIn("full scan skipped", out)

    def test_sections_exclude_tagged_by_default_and_include_reposts(self):
        args = rv.build_parser().parse_args(["sample"])
        self.assertEqual(rv.resolve_sections(args, is_auth=False), ["profile", "posts", "reels"])
        self.assertEqual(
            rv.resolve_sections(args, is_auth=True, is_own_account=False),
            ["profile", "posts", "reels", "stories", "highlights", "reposts"],
        )
        self.assertNotIn("tagged", rv.resolve_sections(args, is_auth=True, is_own_account=True))
        self.assertIn("saved", rv.resolve_sections(args, is_auth=True, is_own_account=True))

        args_tagged = rv.build_parser().parse_args(["sample", "--include", "posts,tagged"])
        self.assertEqual(rv.resolve_sections(args_tagged, is_auth=True), ["posts", "tagged"])

    def test_ffmpeg_from_imageio_and_gallery_dl_formatters_and_config(self):
        ffmpeg_exe = rv.get_ffmpeg_exe()
        self.assertIsNotNone(ffmpeg_exe)
        self.assertTrue(Path(ffmpeg_exe).is_file())

        # Verify gallery-dl formatter handles NullDatetime without Windows [Invalid DateTime]
        null_dt = gdl_dt.parse_ts(None)
        real_dt = datetime(2025, 2, 3, 4, 5, 6)
        f_avatar = gdl_formatter.parse(rv.GDL_AVATAR_FILENAME_FMT)
        self.assertEqual(
            f_avatar.format_map({"date": null_dt, "extension": "jpg"}),
            "profile_UTC_profile_pic.jpg",
        )
        f_media = gdl_formatter.parse(rv.GDL_MEDIA_FILENAME_FMT)
        self.assertEqual(
            f_media.format_map({"post_date": real_dt, "post_id": "555", "sidecar_media_id": "555", "num": 3, "extension": "mp4"}),
            "2025-02-03_04-05-06_555_3.mp4",
        )
        self.assertEqual(
            f_media.format_map({"post_date": real_dt, "post_id": "555", "num": 1, "extension": "jpg"}),
            "2025-02-03_04-05-06_555.jpg",
        )

        # Verify gallery-dl config passes cookies in memory, disables cookies-update, and configures ffmpeg_location
        with TemporaryDirectory() as directory:
            args = rv.build_parser().parse_args(["sample", "--output", directory])
            auth = rv.AuthConfig(cookies_dict={"sessionid": "secret_val"})
            kv = rv._configure_gallery_dl(
                folder=Path(directory) / "sample",
                section="posts",
                args=args,
                auth=auth,
                archive_db=Path(directory) / "sample.reelvault.sqlite3",
                ffmpeg_exe=ffmpeg_exe,
            )
            kv_dict = {(path, key): val for path, key, val in kv}
            self.assertFalse(kv_dict[(("extractor", "instagram"), "cookies-update")])
            self.assertEqual(kv_dict[(("extractor", "instagram"), "cookies")], {"sessionid": "secret_val"})
            self.assertEqual(kv_dict[(("downloader", "ytdl"), "raw-options")]["ffmpeg_location"], ffmpeg_exe)
            self.assertTrue(kv_dict[(("extractor", "instagram"), "videos")])

    def test_hybrid_archive_organizes_gallery_dl_sections_and_zip_skips_partial(self):
        with (
            TemporaryDirectory() as directory,
            patch.object(rv, "resolve_auth") as mock_auth,
            patch.object(rv, "_make_lookup_loader") as make_loader,
            patch.object(rv, "_apply_auth_to_loader") as apply_auth,
            patch.object(rv, "Profile") as profiles_cls,
            patch.object(rv, "_run_gallery_dl_info") as gdl_info,
            patch.object(rv, "_run_gallery_dl_section") as gdl_sec,
        ):
            root = Path(directory)
            auth = rv.AuthConfig(username="reader", cookies_dict={"sessionid": "tok"})
            mock_auth.return_value = auth
            apply_auth.return_value = auth
            loader = make_loader.return_value.__enter__.return_value
            loader.context.error_log = []
            loader.context.has_stored_errors = False

            profile = _make_mock_profile(
                userid=77,
                username="creator",
                mediacount=1,
                node={"is_verified": False, "has_clips": False},
            )
            profiles_cls.from_username.return_value = profile

            gdl_info.return_value = {"username": "creator", "id": "77", "full_name": "Creator", "biography": "Hi"}

            def fake_gdl_section(*, username, section, folder, args, auth, archive_db, ffmpeg_exe, skip_ids=None, state_cursor=None):
                if section == "profile":
                    (folder / "profile").mkdir(parents=True, exist_ok=True)
                    (folder / "profile" / "profile_UTC_profile_pic.jpg").write_bytes(b"avatar")
                elif section == "posts":
                    (folder / "posts").mkdir(parents=True, exist_ok=True)
                    (folder / "posts" / "2025-01-01_10-00-00_111.jpg").write_bytes(b"photo")
                    (folder / "posts" / "2025-01-01_10-00-00_111.jpg.json").write_text("{}", encoding="utf-8")
                    (folder / "posts" / "incomplete.mp4.part").write_bytes(b"partial")
                elif section == "reels":
                    (folder / "reels").mkdir(parents=True, exist_ok=True)
                    (folder / "reels" / "2025-01-02_10-00-00_222.mp4").write_bytes(b"reel")
                elif section == "stories":
                    (folder / "stories").mkdir(parents=True, exist_ok=True)
                    (folder / "stories" / "2025-01-03_10-00-00_333.jpg").write_bytes(b"story")
                elif section == "highlights":
                    hl = folder / "highlights" / "900"
                    hl.mkdir(parents=True, exist_ok=True)
                    (hl / "title.txt").write_text("Travel", encoding="utf-8")
                    (hl / "2025-01-04_10-00-00_444.mp4").write_bytes(b"hlvid")
                elif section == "reposts":
                    (folder / "reposts").mkdir(parents=True, exist_ok=True)
                    (folder / "reposts" / "2025-01-05_10-00-00_555_1.jpg").write_bytes(b"rep1")
                    (folder / "reposts" / "2025-01-05_10-00-00_555_2.mp4").write_bytes(b"rep2")
                return 0, None

            gdl_sec.side_effect = fake_gdl_section

            rc = rv.main(["creator", "--output", directory, "--manifest"])
            self.assertEqual(rc, 0)

            called_sections = [call.kwargs["section"] for call in gdl_sec.call_args_list]
            self.assertEqual(called_sections, ["profile", "posts", "reels", "stories", "highlights", "reposts"])
            self.assertNotIn("tagged", called_sections)

            prof_dir = root / "creator"
            self.assertTrue((prof_dir / "00_profile" / "profile_info.txt").is_file())
            self.assertTrue((prof_dir / "01_posts" / "photos" / "2025-01-01_10-00-00_111.jpg").is_file())
            self.assertTrue((prof_dir / "02_reels" / "videos" / "2025-01-02_10-00-00_222.mp4").is_file())
            self.assertTrue((prof_dir / "03_stories" / "photos" / "2025-01-03_10-00-00_333.jpg").is_file())
            self.assertTrue((prof_dir / "04_highlights" / "01_Travel_900" / "videos" / "2025-01-04_10-00-00_444.mp4").is_file())
            self.assertTrue((prof_dir / "08_reposts" / "carousels" / "2025-01-05_10-00-00_555" / "01.jpg").is_file())
            self.assertTrue((prof_dir / "08_reposts" / "carousels" / "2025-01-05_10-00-00_555" / "02.mp4").is_file())

            with ZipFile(root / "creator.zip") as zf:
                names = zf.namelist()
                self.assertIn("creator/08_reposts/carousels/2025-01-05_10-00-00_555/02.mp4", names)
                self.assertFalse(any(n.endswith(".part") for n in names))

            manifest = json.loads((root / "creator.manifest.json").read_text(encoding="utf-8"))
            self.assertTrue(manifest["complete"])
            self.assertEqual(manifest["tool"], "reelvault")

    def test_retries_on_transient_only_and_stops_immediately_on_restriction(self):
        attempts = {"n": 0}

        def flaky():
            attempts["n"] += 1
            if attempts["n"] < 3:
                raise rv.ReelVaultError("transient", "503 temporarily unavailable")
            return "ok"

        with patch.object(rv.time, "sleep") as sleep_mock:
            self.assertEqual(rv._run_with_bounded_retries(flaky, retries=3, retry_wait=2.0, label="t"), "ok")
        self.assertEqual(attempts["n"], 3)
        self.assertEqual(sleep_mock.call_count, 2)

        # Restriction must NOT retry or sleep
        blocked_attempts = {"n": 0}

        def blocked():
            blocked_attempts["n"] += 1
            raise rv.ReelVaultError("blocked", "HTTP redirect to challenge page")

        with patch.object(rv.time, "sleep") as sleep_mock, self.assertRaises(rv.ReelVaultError) as ctx:
            rv._run_with_bounded_retries(blocked, retries=4, retry_wait=5.0, label="b")
        self.assertEqual(ctx.exception.category, "blocked")
        self.assertEqual(blocked_attempts["n"], 1)
        sleep_mock.assert_not_called()

    def test_cookies_never_printed_or_copied(self):
        with TemporaryDirectory() as directory:
            cookie_file = Path(directory) / "cookies.txt"
            cookie_file.write_text(
                "# Netscape HTTP Cookie File\n"
                ".instagram.com\tTRUE\t/\tTRUE\t2147483647\tsessionid\tSUPER_SECRET_TOKEN_XYZ\n",
                encoding="utf-8",
            )
            args = rv.build_parser().parse_args(["--cookies-file", str(cookie_file), "sample"])
            buf = io.StringIO()
            err = io.StringIO()
            with redirect_stdout(buf), redirect_stderr(err):
                auth = rv.resolve_auth(args)
            self.assertEqual(auth.cookies_dict, {"sessionid": "SUPER_SECRET_TOKEN_XYZ"})
            self.assertNotIn("SUPER_SECRET_TOKEN_XYZ", buf.getvalue() + err.getvalue())
            self.assertNotIn("SUPER_SECRET_TOKEN_XYZ", auth.source_label)
            self.assertEqual(list(Path(directory).iterdir()), [cookie_file])

    def test_legacy_subcommand_delegates_to_instagram_archive(self):
        with patch.object(legacy, "main", return_value=0) as legacy_main:
            rc = rv.main(["legacy", "@sample", "--no-zip", "--output", "out"])
        self.assertEqual(rc, 0)
        legacy_main.assert_called_once_with(["@sample", "--no-zip", "--output", "out"])

    def test_resolve_auth_portability_and_precedence(self):
        self.assertIsNone(rv.DEFAULT_COOKIES_FILE)

        with TemporaryDirectory() as directory:
            root = Path(directory)
            env_cookie = root / "env_cookies.txt"
            env_cookie.write_text(
                "# Netscape HTTP Cookie File\n"
                ".instagram.com\tTRUE\t/\tTRUE\t2147483647\tsessionid\tENV_SECRET_TOKEN\n",
                encoding="utf-8",
            )
            explicit_cookie = root / "explicit_cookies.txt"
            explicit_cookie.write_text(
                "# Netscape HTTP Cookie File\n"
                ".instagram.com\tTRUE\t/\tTRUE\t2147483647\tsessionid\tEXPLICIT_SECRET_TOKEN\n",
                encoding="utf-8",
            )
            missing_cookie = root / "missing_cookies.txt"

            with patch.dict(os.environ, {}, clear=True):
                auth_none = rv.resolve_auth(rv.build_parser().parse_args(["sample"]))
                self.assertFalse(auth_none.is_authenticated)
                self.assertIsNone(auth_none.cookies_dict)

            with patch.dict(os.environ, {"REELVAULT_COOKIES_FILE": str(env_cookie)}, clear=True):
                buf = io.StringIO()
                err = io.StringIO()
                with redirect_stdout(buf), redirect_stderr(err):
                    auth_env = rv.resolve_auth(rv.build_parser().parse_args(["sample"]))
                self.assertTrue(auth_env.auto_cookies)
                self.assertEqual(auth_env.cookies_file, env_cookie)
                self.assertEqual(auth_env.cookies_dict, {"sessionid": "ENV_SECRET_TOKEN"})
                self.assertNotIn("ENV_SECRET_TOKEN", buf.getvalue() + err.getvalue() + auth_env.source_label)

                auth_no_cookies = rv.resolve_auth(rv.build_parser().parse_args(["sample", "--no-cookies"]))
                self.assertFalse(auth_no_cookies.is_authenticated)
                self.assertIsNone(auth_no_cookies.cookies_dict)

                auth_explicit_file = rv.resolve_auth(
                    rv.build_parser().parse_args(["sample", "--cookies-file", str(explicit_cookie)])
                )
                self.assertFalse(auth_explicit_file.auto_cookies)
                self.assertEqual(auth_explicit_file.cookies_file, explicit_cookie)
                self.assertEqual(auth_explicit_file.cookies_dict, {"sessionid": "EXPLICIT_SECRET_TOKEN"})

                with self.assertRaises(rv.ReelVaultError) as missing_err:
                    rv.resolve_auth(rv.build_parser().parse_args(["sample", "--cookies-file", str(missing_cookie)]))
                self.assertEqual(missing_err.exception.category, "validation")

                with patch.object(legacy, "load_cookies_from_browser", return_value={"sessionid": "BROWSER_TOK"}) as browser_mock:
                    auth_browser = rv.resolve_auth(
                        rv.build_parser().parse_args(["sample", "--cookies-from-browser", "firefox"])
                    )
                browser_mock.assert_called_once_with("firefox")
                self.assertFalse(auth_browser.auto_cookies)
                self.assertEqual(auth_browser.cookies_from_browser, "firefox")
                self.assertEqual(auth_browser.cookies_dict, {"sessionid": "BROWSER_TOK"})

                auth_login = rv.resolve_auth(rv.build_parser().parse_args(["sample", "--login", "myuser"]))
                self.assertEqual(auth_login.username, "myuser")
                self.assertIsNone(auth_login.cookies_dict)
                self.assertFalse(auth_login.auto_cookies)

            with patch.dict(os.environ, {"REELVAULT_COOKIES_FILE": str(missing_cookie)}, clear=True):
                auth_missing_env = rv.resolve_auth(rv.build_parser().parse_args(["sample"]))
                self.assertFalse(auth_missing_env.is_authenticated)

            with patch.dict(os.environ, {"REELVAULT_COOKIES_FILE": "   "}, clear=True):
                auth_blank_env = rv.resolve_auth(rv.build_parser().parse_args(["sample"]))
                self.assertFalse(auth_blank_env.is_authenticated)

            with patch.dict(os.environ, {}, clear=True):
                auth_param = rv.resolve_auth(
                    rv.build_parser().parse_args(["sample"]),
                    default_cookies_file=explicit_cookie,
                )
                self.assertTrue(auth_param.auto_cookies)
                self.assertEqual(auth_param.cookies_file, explicit_cookie)

                auth_param_disabled = rv.resolve_auth(
                    rv.build_parser().parse_args(["sample", "--no-cookies"]),
                    default_cookies_file=explicit_cookie,
                )
                self.assertFalse(auth_param_disabled.is_authenticated)

    def test_cli_entrypoint_help_and_module(self):
        py = sys.executable
        repo_dir = str(Path(rv.__file__).resolve().parent)
        for cmd in (
            [py, str(Path(rv.__file__)), "--help"],
            [py, "-m", "reelvault", "--help"],
        ):
            proc = subprocess.run(
                cmd,
                cwd=repo_dir,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(proc.returncode, 0)
            self.assertIn("ReelVault", proc.stdout)
            self.assertIn("reelvault legacy", proc.stdout)


if __name__ == "__main__":
    unittest.main()
