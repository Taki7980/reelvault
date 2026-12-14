"""Offline CLI regressions that exercise ReelVault's production entry points."""

from contextlib import redirect_stderr, redirect_stdout
import io
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch
from zipfile import ZipFile

import reelvault as rv


class ReelVaultCLIRegressionTests(unittest.TestCase):
    def test_parser_accepts_profile_url_handle_and_numeric_id(self):
        url_target = rv.build_parser().parse_args(["https://www.instagram.com/Alice/?igsh=ignored"]).targets[0]
        handle_target = rv.build_parser().parse_args(["@alice_2"]).targets[0]
        id_target = rv.build_parser().parse_args(["123456"]).targets[0]

        self.assertEqual(url_target, "alice")
        self.assertEqual(handle_target, "alice_2")
        self.assertEqual(id_target, 123456)

    def test_numeric_id_requires_auth_before_loader_or_destination(self):
        with patch.object(rv, "_make_lookup_loader") as make_loader:
            err = io.StringIO()
            with redirect_stderr(err):
                code = rv.main(["123456", "--output", "unused", "--no-cookies"])

        self.assertEqual(code, 1)
        self.assertIn("Numeric profile ID lookup requires authentication", err.getvalue())
        make_loader.assert_not_called()

    def test_interactive_lookup_precedes_destination_prompt(self):
        order = []
        profile_summary = rv.ProfileSummary(
            userid=7,
            username="alice",
            posts_count=rv.CountEstimate(0, "exact"),
            reels_count=rv.CountEstimate(0, "exact"),
            videos_count=rv.CountEstimate(0, "exact"),
        )

        class LoaderContext:
            def __enter__(self):
                return self

            def __exit__(self, *exc_info):
                return False

        with (
            patch.object(rv, "resolve_auth", return_value=rv.AuthConfig()),
            patch.object(rv, "_make_lookup_loader", side_effect=lambda _args: (order.append("loader"), LoaderContext())[1]),
            patch.object(rv, "_apply_auth_to_loader", side_effect=lambda loader, auth: auth),
            patch.object(rv, "_prompt_target_interactive", side_effect=lambda: (order.append("target"), "alice")[1]),
            patch.object(rv, "lookup_profile_with_loader", side_effect=lambda *_args: (order.append("lookup"), profile_summary)[1]),
            patch.object(rv, "_prompt_destination_interactive", side_effect=lambda: (order.append("destination"), Path("out"))[1]),
            patch.object(rv, "_archive_profile_hybrid", return_value=Path("out/alice.zip")),
            patch("sys.stdin.isatty", return_value=True),
            redirect_stdout(io.StringIO()),
        ):
            self.assertEqual(rv.main([]), 0)

        self.assertLess(order.index("lookup"), order.index("destination"))

    def test_invalid_target_fails_before_loader(self):
        with patch.object(rv, "_make_lookup_loader") as make_loader:
            err = io.StringIO()
            with redirect_stderr(err), self.assertRaises(SystemExit) as exit_code:
                rv.main(["https://example.com/alice", "--output", "unused"])

        self.assertEqual(exit_code.exception.code, 2)
        self.assertIn("Use a valid Instagram link", err.getvalue())
        make_loader.assert_not_called()

    def test_blocked_and_private_lookup_failures_are_reported_without_archive(self):
        private_summary = rv.ProfileSummary(
            userid=8,
            username="private_user",
            is_private=True,
            is_accessible=False,
            posts_count=rv.CountEstimate(0, "unknown", "private profile"),
            reels_count=rv.CountEstimate(0, "unknown", "private profile"),
            videos_count=rv.CountEstimate(0, "unknown", "private profile"),
        )
        cases = (
            ("blocked", rv.ReelVaultError("blocked", "challenge required"), "[blocked]"),
            ("private", private_summary, "[private]"),
        )
        for name, lookup_result, expected_error in cases:
            with (
                self.subTest(name=name),
                patch.object(rv, "resolve_auth", return_value=rv.AuthConfig()),
                patch.object(rv, "_make_lookup_loader") as make_loader,
                patch.object(rv, "_apply_auth_to_loader", side_effect=lambda _loader, auth: auth),
                patch.object(rv, "lookup_profile_with_loader", side_effect=lookup_result if isinstance(lookup_result, Exception) else None, return_value=None if isinstance(lookup_result, Exception) else lookup_result),
                patch.object(rv, "_archive_profile_hybrid") as archive,
            ):
                make_loader.return_value.__enter__.return_value.context.error_log = []
                err = io.StringIO()
                with redirect_stderr(err), redirect_stdout(io.StringIO()):
                    code = rv.main(["private_user" if name == "private" else "alice", "--no-cookies", "--output", "unused"])

                self.assertEqual(code, 1)
                self.assertIn(expected_error, err.getvalue())
                archive.assert_not_called()

    def test_resume_state_round_trips_cursors(self):
        with TemporaryDirectory() as directory:
            folder = Path(directory) / "alice"
            folder.mkdir()
            state = {"cursors": {"posts": "cursor-2", "reels": "cursor-r"}}

            rv._save_resume_state(folder, state)

            self.assertEqual(rv._load_resume_state(folder), state)
            self.assertEqual(json.loads(rv._state_path_for(folder).read_text(encoding="utf-8")), state)
            rv._clear_resume_state(folder)
            self.assertFalse(rv._state_path_for(folder).exists())

            args = rv.build_parser().parse_args(["alice", "--output", directory])
            config = rv._configure_gallery_dl(
                folder=folder,
                section="posts",
                args=args,
                auth=rv.AuthConfig(),
                archive_db=Path(directory) / "alice.sqlite3",
                ffmpeg_exe=None,
                state_cursor="cursor-resume",
            )
            self.assertIn((("extractor", "instagram"), "cursor", "cursor-resume"), config)

    def test_destination_validation_rejects_unsafe_paths(self):
        with self.assertRaises(rv.ReelVaultError) as invalid_char:
            rv.validate_destination(r"D:\bad<folder>")
        self.assertEqual(invalid_char.exception.category, "validation")

        with TemporaryDirectory() as directory:
            file_path = Path(directory) / "file.txt"
            file_path.write_text("x", encoding="utf-8")
            with self.assertRaises(rv.ReelVaultError) as not_directory:
                rv.validate_destination(str(file_path))
            self.assertIn("not a directory", str(not_directory.exception))

    def test_retry_is_bounded_and_keyboard_interrupt_is_truthfully_reported(self):
        attempts = 0

        def always_transient():
            nonlocal attempts
            attempts += 1
            raise rv.ReelVaultError("transient", "offline failure")

        with patch.object(rv.time, "sleep"):
            with self.assertRaises(rv.ReelVaultError):
                rv._run_with_bounded_retries(always_transient, retries=99, retry_wait=0, label="unit")
        self.assertEqual(attempts, rv.MAX_BOUNDED_RETRIES + 1)

        err = io.StringIO()
        with (
            patch.object(rv, "resolve_auth", return_value=rv.AuthConfig()),
            patch.object(rv, "_make_lookup_loader", side_effect=KeyboardInterrupt),
            redirect_stderr(err),
        ):
            code = rv.main(["alice", "--output", "unused"])
        self.assertEqual(code, 130)
        self.assertIn("Partial files and resume state preserved", err.getvalue())

    def test_gallery_dl_default_plan_omits_tagged_and_config_has_resume_archive(self):
        args = rv.build_parser().parse_args(["alice", "--output", "out"])
        sections = rv.resolve_sections(args, is_auth=False)
        config = rv._configure_gallery_dl(
            folder=Path("out/alice"),
            section="posts",
            args=args,
            auth=rv.AuthConfig(),
            archive_db=Path("out/alice.reelvault.sqlite3"),
            ffmpeg_exe=None,
        )
        config_by_key = {(path, key): value for path, key, value in config}

        self.assertNotIn("tagged", sections)
        self.assertIn((("extractor", "instagram"), "archive"), config_by_key)
        self.assertEqual(config_by_key[(('extractor', 'instagram'), 'archive-mode')], "sqlite")
        self.assertEqual(rv._build_section_url("alice", "posts"), "https://www.instagram.com/alice/posts/")

    def test_zip_excludes_partial_files_and_rejects_symlinks(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            folder = root / "alice"
            folder.mkdir()
            (folder / "complete.jpg").write_bytes(b"image")
            (folder / "partial.mp4.part").write_bytes(b"partial")
            (folder / "unfinished.ytdl").write_bytes(b"partial")

            archive_path = rv.write_archive(folder)
            with ZipFile(archive_path) as archive:
                names = archive.namelist()
            self.assertEqual(names, ["alice/complete.jpg"])

            link = folder / "external-link"
            target = root / "outside.txt"
            target.write_text("outside", encoding="utf-8")
            try:
                link.symlink_to(target)
            except (OSError, NotImplementedError):
                self.skipTest("Windows symlink creation is not available for this account")

            with self.assertRaisesRegex(OSError, "symbolic link"):
                rv.write_archive(folder)


if __name__ == "__main__":
    unittest.main()
