"""ReelVault: Unified Instagram profile, Reel, post, story, highlight, and repost archiver."""

from __future__ import annotations

import argparse
from contextlib import contextmanager
from contextvars import ContextVar
from dataclasses import dataclass, field
from datetime import datetime, timezone
import json
import logging
import os
from pathlib import Path
import platform
import random
import re
import shutil
import sys
from tempfile import NamedTemporaryFile, gettempdir
import time
from typing import Any, Callable, Optional

import instagram_archive as legacy
import reelvault_ui as ui_mod

_INSTALOADER_LOADED = False
_INSTALOADER_CACHE: dict[str, Any] = {}
_LAZY_INSTALOADER_NAMES = frozenset({
    "InstaloaderException",
    "Post",
    "Profile",
    "AbortDownloadException",
    "ConnectionException",
    "LoginRequiredException",
    "PrivateProfileNotFollowedException",
    "ProfileNotExistsException",
    "QueryReturnedForbiddenException",
    "QueryReturnedNotFoundException",
    "TooManyRequestsException",
    "NodeIterator",
})


def _ensure_instaloader() -> None:
    """Lazily import instaloader symbols only when backend calls require them."""
    global _INSTALOADER_LOADED
    if not _INSTALOADER_CACHE:
        from instaloader import InstaloaderException, Post, Profile
        from instaloader.exceptions import (
            AbortDownloadException,
            ConnectionException,
            LoginRequiredException,
            PrivateProfileNotFollowedException,
            ProfileNotExistsException,
            QueryReturnedForbiddenException,
            QueryReturnedNotFoundException,
            TooManyRequestsException,
        )
        from instaloader.nodeiterator import NodeIterator

        _INSTALOADER_CACHE.update({
            "InstaloaderException": InstaloaderException,
            "Post": Post,
            "Profile": Profile,
            "AbortDownloadException": AbortDownloadException,
            "ConnectionException": ConnectionException,
            "LoginRequiredException": LoginRequiredException,
            "PrivateProfileNotFollowedException": PrivateProfileNotFollowedException,
            "ProfileNotExistsException": ProfileNotExistsException,
            "QueryReturnedForbiddenException": QueryReturnedForbiddenException,
            "QueryReturnedNotFoundException": QueryReturnedNotFoundException,
            "TooManyRequestsException": TooManyRequestsException,
            "NodeIterator": NodeIterator,
        })

    g = globals()
    for sym_name, sym_val in _INSTALOADER_CACHE.items():
        if sym_name not in g:
            g[sym_name] = sym_val
    _INSTALOADER_LOADED = True


def __getattr__(name: str) -> Any:
    if name in _LAZY_INSTALOADER_NAMES:
        _ensure_instaloader()
        return _INSTALOADER_CACHE[name]
    raise AttributeError(f"module {__name__!r} has no attribute {name!r}")


def get_version() -> str:
    """Return installed package version with safe development fallback."""
    try:
        from importlib.metadata import PackageNotFoundError, version

        return version("reelvault")
    except Exception:
        return "0.2.0"

DEFAULT_COOKIES_FILE: Optional[Path] = None
DEFAULT_OUTPUT_DIR = Path("reelvault-archives")
MAX_PREVIEW_SCAN = 12
QUICK_PREVIEW_MAX_ITEMS = 36
MAX_BOUNDED_RETRIES = 5
_ACTIVE_CURSOR_CALLBACK: ContextVar[Optional[Callable[[Optional[str]], None]]] = ContextVar(
    "_ACTIVE_CURSOR_CALLBACK",
    default=None,
)
_ACTIVE_CAROUSEL_SLIDES: ContextVar[Optional[dict[int, set[int]]]] = ContextVar(
    "_ACTIVE_CAROUSEL_SLIDES",
    default=None,
)
_ACTIVE_CAROUSEL_VIDEO_SLIDES: ContextVar[Optional[dict[int, set[int]]]] = ContextVar(
    "_ACTIVE_CAROUSEL_VIDEO_SLIDES",
    default=None,
)
_ACTIVE_VIDEO_MEDIA_IDS: ContextVar[Optional[set[int]]] = ContextVar(
    "_ACTIVE_VIDEO_MEDIA_IDS",
    default=None,
)

ALL_SECTIONS = (
    "profile",
    "posts",
    "reels",
    "stories",
    "highlights",
    "reposts",
    "tagged",
    "igtv",
    "saved",
)
# NO tagged by default.
PUBLIC_DEFAULT_SECTIONS = ("profile", "posts", "reels")
AUTH_DEFAULT_SECTIONS = ("profile", "posts", "reels", "stories", "highlights", "reposts")
AUTH_ONLY_SECTIONS = frozenset({"stories", "highlights", "tagged", "igtv", "saved"})
GALLERY_DL_SECTIONS = frozenset({"profile", "posts", "reels", "stories", "highlights", "reposts", "tagged"})
INSTALOADER_ONLY_SECTIONS = frozenset({"igtv", "saved"})

SECTION_DIRS = {
    **legacy.SECTION_DIRS,
    "reposts": "08_reposts",
}

RESTRICTION_CATEGORIES = frozenset({"blocked", "auth_required", "private", "not_found", "validation"})
RETRYABLE_CATEGORIES = frozenset({"transient", "rate_limited"})
INVALID_WIN_CHARS_RE = re.compile(r'[<>"|?*\x00-\x1f]')

GDL_MEDIA_FILENAME_FMT = (
    "\fF {post_date.strftime('%Y-%m-%d_%H-%M-%S') if post_date and post_date.year > 1 else '1970-01-01_00-00-00'}_{post_id}"
    "{'_' + str(num) if locals().get('sidecar_media_id') else ''}"
    "{'p' if str(locals().get('media_id', '')).endswith('p') else ''}.{extension}"
)
GDL_ITEM_FILENAME_FMT = (
    "\fF {date.strftime('%Y-%m-%d_%H-%M-%S') if date and date.year > 1 else '1970-01-01_00-00-00'}_{media_id}.{extension}"
)
GDL_AVATAR_FILENAME_FMT = (
    "\fF {date.strftime('%Y-%m-%d_%H-%M-%S') if date and date.year > 1 else 'profile'}_UTC_profile_pic.{extension}"
)


class ReelVaultError(Exception):
    """Structured error carrying a restriction/failure category."""

    def __init__(self, category: str, message: str):
        self.category = category
        super().__init__(message)


@dataclass(frozen=True)
class CountEstimate:
    """Profile media count with explicit exact/partial/unknown fidelity."""

    value: Optional[int]
    precision: str  # "exact" | "partial" | "unknown"
    note: str = ""

    def format_display(self) -> str:
        if self.precision == "exact" and self.value is not None:
            base = f"{self.value:,}"
            return f"{base} ({self.note})" if self.note else base
        if self.precision == "partial" and self.value is not None:
            suffix = f": {self.note}" if self.note else ""
            return f"{self.value:,}+ (partial{suffix})"
        return f"unknown ({self.note})" if self.note else "unknown"


@dataclass
class ProfileSummary:
    """Resolved Instagram profile metadata and non-expensive count estimates."""

    userid: Optional[int]
    username: str
    full_name: str = ""
    biography: str = ""
    external_url: str = ""
    followers: Optional[int] = None
    followees: Optional[int] = None
    is_private: bool = False
    is_verified: bool = False
    is_accessible: bool = True
    is_own_account: bool = False
    has_clips: Optional[bool] = None
    igtv_count: Optional[int] = None
    posts_count: CountEstimate = field(default_factory=lambda: CountEstimate(None, "unknown"))
    reels_count: CountEstimate = field(default_factory=lambda: CountEstimate(None, "unknown"))
    videos_count: CountEstimate = field(default_factory=lambda: CountEstimate(None, "unknown"))
    reported_posts_count: Optional[CountEstimate] = None
    profile_obj: Any = None
    gdl_user_meta: Optional[dict[str, Any]] = None

    @property
    def is_preview_partial(self) -> bool:
        return any(
            c.precision == "partial"
            for c in (self.posts_count, self.reels_count, self.videos_count)
        )


@dataclass
class MediaLookupSummary:
    """Resolved single post, Reel, or TV item metadata."""

    shortcode: str
    kind: str
    mediaid: int
    is_video: bool
    is_carousel: bool
    video_slides: int
    date_utc: Any
    owner_username: Optional[str] = None
    post_obj: Any = None


@dataclass
class AuthConfig:
    """Local authentication settings (never logs or copies credentials)."""

    username: Optional[str] = None
    cookies_file: Optional[Path] = None
    cookies_from_browser: Optional[str] = None
    sessionfile: Optional[Path] = None
    save_session: bool = False
    cookies_dict: Optional[dict[str, str]] = None
    auto_cookies: bool = False
    source_label: str = "public (unauthenticated)"

    @property
    def is_authenticated(self) -> bool:
        return bool(self.username or self.cookies_dict or self.cookies_from_browser)


def get_ffmpeg_exe() -> Optional[str]:
    """Return the bundled ffmpeg binary path from imageio_ffmpeg if available."""
    try:
        import imageio_ffmpeg  # type: ignore

        exe = imageio_ffmpeg.get_ffmpeg_exe()
        if exe and Path(exe).is_file():
            return exe
    except Exception:
        pass
    return None


def classify_error_message(message: str, status_code: Optional[int] = None) -> str:
    """Classify an upstream Instagram / extractor error without attempting bypasses."""
    low = (message or "").lower()
    if status_code == 404:
        return "not_found"
    if status_code == 429:
        return "rate_limited"
    if status_code in (401, 403):
        if "login" in low or "session" in low or "credential" in low:
            return "auth_required"
        return "blocked"

    if any(
        tok in low
        for tok in (
            "checkpoint",
            "challenge",
            "feedback_required",
            "suspended",
            "disabled",
            "account has been",
            "blocked",
            "restricted",
            "http redirect to challenge",
            "http redirect to home",
            "403 forbidden",
        )
    ):
        return "blocked"

    if any(
        tok in low
        for tok in (
            "429",
            "too many requests",
            "rate limit",
            "ratelimit",
            "please wait a few minutes",
        )
    ):
        return "rate_limited"

    if any(
        tok in low
        for tok in (
            "login required",
            "login_required",
            "http redirect to login",
            "not logged in",
            "expired",
            "authentication",
            "authrequired",
            "requires --login",
            "cookies",
        )
    ):
        return "auth_required"

    if any(tok in low for tok in ("does not exist", "not found", "no profile found")):
        return "not_found"

    if "private" in low:
        return "private"

    if any(
        tok in low
        for tok in (
            "timed out",
            "timeout",
            "connection",
            "temporarily unavailable",
            "500",
            "502",
            "503",
            "504",
            "reset by peer",
            "incomplete pagination",
        )
    ):
        return "transient"

    return "error"


def classify_instaloader_exception(error: Exception, error_log: Optional[list[str]] = None) -> ReelVaultError:
    """Convert an Instaloader exception into a clearly categorized ReelVaultError."""
    _ensure_instaloader()
    details = str(error)
    combined = details
    if error_log:
        combined = f"{details} | {' ; '.join(str(item) for item in error_log[-5:])}"

    if isinstance(error, PrivateProfileNotFollowedException):
        return ReelVaultError("private", details or "Profile is private and not followed.")
    if isinstance(error, LoginRequiredException):
        return ReelVaultError("auth_required", details or "Instagram login or valid cookies required.")
    if isinstance(error, QueryReturnedForbiddenException):
        return ReelVaultError("blocked", f"Access forbidden/blocked by Instagram: {details}")
    if isinstance(error, TooManyRequestsException):
        return ReelVaultError("rate_limited", f"Rate limited by Instagram (429): {details}")
    if isinstance(error, ProfileNotExistsException):
        category = classify_error_message(combined)
        if category in ("blocked", "rate_limited", "auth_required"):
            return ReelVaultError(category, f"Profile lookup restricted/blocked ({category}): {details}")
        return ReelVaultError("not_found", f"Profile not found: {details}")
    if isinstance(error, QueryReturnedNotFoundException):
        return ReelVaultError("not_found", f"Resource not found: {details}")
    if isinstance(error, (AbortDownloadException, ConnectionException, InstaloaderException)):
        category = classify_error_message(combined)
        return ReelVaultError(category, details)
    return ReelVaultError(classify_error_message(combined), details)


def validate_destination(raw: str, default: Path = DEFAULT_OUTPUT_DIR) -> Path:
    """Validate and normalize the archive destination directory path."""
    cleaned = (raw or "").strip().strip('"').strip("'")
    if not cleaned:
        path = default.expanduser()
    else:
        if INVALID_WIN_CHARS_RE.search(cleaned):
            raise ReelVaultError("validation", f"Destination path contains invalid characters: {cleaned}")
        # Allow drive letter colon only at index 1 on Windows (e.g. D:\Archives).
        colon_idx = cleaned.find(":")
        if colon_idx != -1:
            if os.name != "nt" or colon_idx != 1 or not cleaned[0].isalpha() or ":" in cleaned[2:]:
                raise ReelVaultError("validation", f"Invalid destination path syntax: {cleaned}")
        path = Path(cleaned).expanduser()

    try:
        resolved = path.resolve(strict=False)
    except OSError as exc:
        raise ReelVaultError("validation", f"Invalid destination path '{path}': {exc}") from None

    if os.name == "nt" and resolved.drive:
        drive_root = Path(resolved.drive + "\\")
        if not drive_root.exists():
            raise ReelVaultError("validation", f"Destination drive does not exist: {resolved.drive}")

    if resolved.exists():
        if resolved.is_symlink() or getattr(resolved, "is_junction", lambda: False)():
            raise ReelVaultError("validation", f"Destination must be a regular directory, not a symlink/junction: {resolved}")
        if not resolved.is_dir():
            raise ReelVaultError("validation", f"Destination exists and is not a directory: {resolved}")
    else:
        # Check nearest existing ancestor is a regular directory.
        ancestor = resolved.parent
        while ancestor and not ancestor.exists():
            if ancestor.parent == ancestor:
                break
            ancestor = ancestor.parent
        if ancestor.exists():
            if ancestor.is_symlink() or getattr(ancestor, "is_junction", lambda: False)():
                raise ReelVaultError("validation", f"Parent path cannot be a symlink/junction: {ancestor}")
            if not ancestor.is_dir():
                raise ReelVaultError("validation", f"Parent path is not a directory: {ancestor}")

    return resolved


def parse_sections(value: str) -> list[str]:
    items = [part.strip().lower() for part in value.split(",") if part.strip()]
    if not items:
        raise argparse.ArgumentTypeError("Specify at least one section name.")
    if "all" in items:
        return list(ALL_SECTIONS)
    unknown = [item for item in items if item not in ALL_SECTIONS]
    if unknown:
        valid = ", ".join(ALL_SECTIONS)
        raise argparse.ArgumentTypeError(f"Unknown section(s): {', '.join(unknown)}. Choose from: {valid}, all.")
    return list(dict.fromkeys(items))


def resolve_sections(args: argparse.Namespace, is_auth: bool, is_own_account: bool = False) -> list[str]:
    """Resolve active download sections; tagged is excluded unless explicitly requested."""
    engine = getattr(args, "engine", "auto")
    include = getattr(args, "include", None)
    exclude = set(getattr(args, "exclude", None) or ())
    if include is not None:
        sections = list(include)
    else:
        sections = list(AUTH_DEFAULT_SECTIONS if is_auth else PUBLIC_DEFAULT_SECTIONS)
        if engine == "instaloader":
            sections = [s for s in sections if s != "reposts"]
        if is_auth and is_own_account and "saved" not in sections:
            sections.append("saved")
    sections = [s for s in sections if s not in exclude]
    if engine == "instaloader" and "reposts" in sections:
        raise ReelVaultError(
            "validation",
            "Section 'reposts' is only supported by gallery-dl (--engine auto or --engine gallery-dl).",
        )
    if not is_auth:
        needs_auth = [s for s in sections if s in AUTH_ONLY_SECTIONS]
        if needs_auth:
            raise ReelVaultError(
                "auth_required",
                f"Section(s) {', '.join(needs_auth)} require authentication (--cookies-file, --cookies-from-browser, or --login).",
            )
    return sections


def resolve_auth(
    args: argparse.Namespace,
    default_cookies_file: Optional[Path] = DEFAULT_COOKIES_FILE,
) -> AuthConfig:
    """Resolve authentication configuration cleanly without printing or copying credentials."""
    cookies_file = getattr(args, "cookies_file", None)
    cookies_browser = getattr(args, "cookies_from_browser", None)
    no_cookies = bool(getattr(args, "no_cookies", False))
    login_user = getattr(args, "login", None)
    sessionfile = getattr(args, "sessionfile", None)
    save_session = bool(getattr(args, "save_session", False))

    if cookies_file is not None and cookies_browser is not None:
        raise ReelVaultError("validation", "Use either --cookies-file or --cookies-from-browser, not both.")

    if cookies_file is not None:
        _ensure_instaloader()
        cpath = Path(cookies_file).expanduser()
        if not cpath.is_file():
            raise ReelVaultError("validation", f"Cookies file not found: {cpath}")
        try:
            cookies = legacy.load_cookies_from_netscape(cpath)
        except InstaloaderException as exc:
            raise ReelVaultError("auth_required", str(exc)) from None
        return AuthConfig(
            username=login_user,
            cookies_file=cpath,
            sessionfile=sessionfile,
            save_session=save_session,
            cookies_dict=cookies,
            auto_cookies=False,
            source_label=f"cookies-file ({cpath})",
        )

    if cookies_browser is not None:
        _ensure_instaloader()
        try:
            cookies = legacy.load_cookies_from_browser(cookies_browser)
        except InstaloaderException as exc:
            raise ReelVaultError("auth_required", str(exc)) from None
        return AuthConfig(
            username=login_user,
            cookies_from_browser=cookies_browser,
            sessionfile=sessionfile,
            save_session=save_session,
            cookies_dict=cookies,
            auto_cookies=False,
            source_label=f"browser ({cookies_browser})",
        )

    if login_user:
        return AuthConfig(
            username=login_user,
            sessionfile=sessionfile,
            save_session=save_session,
            source_label=f"login (@{login_user})",
        )

    if not no_cookies:
        optional_cookies_file = default_cookies_file
        if optional_cookies_file is None:
            env_cookies = os.environ.get("REELVAULT_COOKIES_FILE", "").strip()
            if env_cookies:
                optional_cookies_file = Path(env_cookies)
        if optional_cookies_file is not None:
            cpath = Path(optional_cookies_file).expanduser()
            if cpath.is_file():
                _ensure_instaloader()
                try:
                    cookies = legacy.load_cookies_from_netscape(cpath)
                    return AuthConfig(
                        cookies_file=cpath,
                        sessionfile=sessionfile,
                        save_session=save_session,
                        cookies_dict=cookies,
                        auto_cookies=True,
                        source_label=f"local cookies ({cpath})",
                    )
                except InstaloaderException:
                    # Leave public mode available if optional cookies file lacks IG cookies.
                    pass

    return AuthConfig()


def _apply_auth_to_loader(loader: Any, auth: AuthConfig) -> AuthConfig:
    """Authenticate an Instaloader instance in memory without copying or printing secrets."""
    _ensure_instaloader()
    if auth.cookies_dict:
        loader.context._session.cookies.update(auth.cookies_dict)
        detected = (loader.test_login() or "").lower()
        if not detected:
            if auth.auto_cookies:
                # Clear stale auto-discovered cookies and continue cleanly in public mode.
                loader.context._session.cookies.clear()
                return AuthConfig(source_label="public (local cookies expired/unverified)")
            raise ReelVaultError("auth_required", "Provided cookies are expired or not logged in to Instagram.")
        if auth.username and detected != auth.username:
            raise ReelVaultError("auth_required", f"Cookies belong to @{detected}, not @{auth.username}.")
        loader.context.username = detected
        if auth.save_session:
            if auth.sessionfile is not None:
                loader.save_session_to_file(str(auth.sessionfile))
            else:
                loader.save_session_to_file()
        return AuthConfig(
            username=detected,
            cookies_file=auth.cookies_file,
            cookies_from_browser=auth.cookies_from_browser,
            sessionfile=auth.sessionfile,
            save_session=auth.save_session,
            cookies_dict=auth.cookies_dict,
            auto_cookies=auth.auto_cookies,
            source_label=auth.source_label,
        )

    if auth.username:
        proxy_args = argparse.Namespace(
            login=auth.username,
            cookies_file=None,
            cookies_from_browser=None,
            sessionfile=auth.sessionfile,
            save_session=auth.save_session,
        )
        try:
            legacy.authenticate_loader(loader, proxy_args)
        except InstaloaderException as exc:
            raise ReelVaultError("auth_required", str(exc)) from None
    return auth


def _count_videos_in_post_data(node: Any) -> tuple[int, bool]:
    """Count video items in a post node or Post object, including carousel slides.

    Returns (video_count, is_exact_for_post).
    """
    if isinstance(node, dict):
        carousel = node.get("carousel_media")
        if isinstance(carousel, (list, tuple)) and carousel:
            count = sum(
                1
                for slide in carousel
                if isinstance(slide, dict)
                and (
                    slide.get("is_video")
                    or slide.get("media_type") == 2
                    or bool(slide.get("video_versions"))
                    or bool(slide.get("video_url"))
                )
            )
            return count, True

        sidecar_edges = (node.get("edge_sidecar_to_children") or {}).get("edges")
        if isinstance(sidecar_edges, list) and sidecar_edges:
            count = 0
            for edge in sidecar_edges:
                child = edge.get("node", edge) if isinstance(edge, dict) else {}
                if isinstance(child, dict) and (
                    child.get("is_video")
                    or child.get("media_type") == 2
                    or bool(child.get("video_versions"))
                    or bool(child.get("video_url"))
                    or child.get("__typename") == "GraphVideo"
                ):
                    count += 1
            return count, True

        if node.get("__typename") == "GraphSidecar" or node.get("media_type") == 8:
            # Sidecar present without child slide metadata in summary response.
            return 0, False

        is_vid = bool(
            node.get("is_video")
            or node.get("media_type") == 2
            or node.get("video_versions")
            or node.get("video_url")
            or node.get("__typename") == "GraphVideo"
        )
        return (1 if is_vid else 0), True

    # Mocked or real Post-like object
    raw_node = getattr(node, "_node", None)
    if isinstance(raw_node, dict) and raw_node:
        return _count_videos_in_post_data(raw_node)

    typename = getattr(node, "typename", None)
    if typename == "GraphSidecar" or getattr(node, "mediacount", 1) > 1:
        try:
            slides = list(node.get_sidecar_nodes())
            if slides:
                return sum(1 for slide in slides if getattr(slide, "is_video", False)), True
        except Exception:
            return 0, False
        return 0, False

    return (1 if getattr(node, "is_video", False) else 0), True


def _extract_node_identity(node: Any) -> Optional[str]:
    if isinstance(node, dict):
        media_node = node.get("media") if isinstance(node.get("media"), dict) else node
        ident = media_node.get("pk") or media_node.get("id") or media_node.get("code") or media_node.get("shortcode")
        return str(ident) if ident is not None else None
    ident = getattr(node, "mediaid", None) or getattr(node, "shortcode", None)
    return str(ident) if ident is not None else None


def _extract_identity_pair(node: Any) -> tuple[Optional[str], Optional[str]]:
    """Return normalized (pk_base, shortcode) keys for deduplicating grid and Reels items."""
    if isinstance(node, dict):
        media_node = node.get("media") if isinstance(node.get("media"), dict) else node
        raw_pk = media_node.get("pk") or media_node.get("id")
        pk = str(raw_pk).split("_")[0] if raw_pk is not None else None
        raw_code = media_node.get("code") or media_node.get("shortcode")
        code = str(raw_code) if raw_code is not None else None
        return pk, code
    raw_pk = getattr(node, "mediaid", None)
    pk = str(raw_pk).split("_")[0] if raw_pk is not None else None
    raw_code = getattr(node, "shortcode", None)
    code = str(raw_code) if raw_code is not None else None
    return pk, code


class _StreamingVideoCounter:
    """Incrementally count videos across grid posts and deduplicated Reels without storing raw dicts."""

    def __init__(self) -> None:
        self.seen_pks: set[str] = set()
        self.seen_codes: set[str] = set()
        self.posts_checked = 0
        self.reels_checked = 0
        self.video_total = 0
        self.carousel_videos = 0
        self.reels_extra_videos = 0
        self.all_carousels_exact = True

    def add_post(self, node: Any) -> None:
        pk, code = _extract_identity_pair(node)
        if (pk and pk in self.seen_pks) or (code and code in self.seen_codes):
            return
        if pk:
            self.seen_pks.add(pk)
        if code:
            self.seen_codes.add(code)
        self.posts_checked += 1
        v_count, post_exact = _count_videos_in_post_data(node)
        if not post_exact:
            self.all_carousels_exact = False
        is_carousel = (
            (isinstance(node, dict) and (node.get("__typename") == "GraphSidecar" or node.get("media_type") == 8 or bool(node.get("carousel_media"))))
            or (not isinstance(node, dict) and getattr(node, "typename", None) == "GraphSidecar")
        )
        if is_carousel:
            self.carousel_videos += v_count
        self.video_total += v_count

    def add_reel(self, rnode: Any) -> None:
        pk, code = _extract_identity_pair(rnode)
        if (pk and pk in self.seen_pks) or (code and code in self.seen_codes):
            return
        if pk:
            self.seen_pks.add(pk)
        if code:
            self.seen_codes.add(code)
        self.reels_checked += 1
        media = rnode.get("media") if isinstance(rnode, dict) and isinstance(rnode.get("media"), dict) else rnode
        v_count, _ = _count_videos_in_post_data(media)
        if v_count == 0 and isinstance(media, dict) and (media.get("code") or media.get("pk")):
            # Items on the Reels tab are videos by definition.
            v_count = 1
        self.reels_extra_videos += v_count
        self.video_total += v_count

    def finalize(
        self,
        *,
        posts_complete: bool,
        reels_complete: bool,
        empty_unknown_note: str = "no sample items available",
        partial_reason: str = "full scan skipped",
    ) -> CountEstimate:
        if posts_complete and reels_complete and self.all_carousels_exact:
            note = f"incl. {self.carousel_videos} carousel video(s)" if self.carousel_videos else ""
            return CountEstimate(self.video_total, "exact", note)
        if self.posts_checked or self.reels_checked:
            parts = [f"{self.video_total} in {self.posts_checked} post(s) checked"]
            if self.carousel_videos:
                parts.append(f"incl. {self.carousel_videos} carousel video(s)")
            if self.reels_extra_videos:
                parts.append(f"+{self.reels_extra_videos} from Reels tab")
            if not self.all_carousels_exact:
                parts.append("some carousel slides unexpanded")
            parts.append(partial_reason)
            return CountEstimate(self.video_total, "partial", "; ".join(parts))
        return CountEstimate(None, "unknown", empty_unknown_note)


def _compute_video_counts(
    posts_nodes: list[Any],
    reels_nodes: list[Any],
    *,
    posts_complete: bool,
    reels_complete: bool,
    empty_unknown_note: str = "no sample items available",
    partial_reason: str = "full scan skipped",
) -> CountEstimate:
    """Count videos across grid posts (incl. carousel slides) and deduplicated Reels tab items."""
    counter = _StreamingVideoCounter()
    for node in posts_nodes:
        counter.add_post(node)
    for rnode in reels_nodes:
        counter.add_reel(rnode)
    return counter.finalize(
        posts_complete=posts_complete,
        reels_complete=reels_complete,
        empty_unknown_note=empty_unknown_note,
        partial_reason=partial_reason,
    )


def _inspect_first_page(
    iterator_factory: Callable[[], Any],
    limit: Optional[int] = MAX_PREVIEW_SCAN,
) -> tuple[list[Any], Optional[bool], Optional[int]]:
    """Inspect up to `limit` items (or all items if `limit` is None) without per-item expansion."""
    _ensure_instaloader()
    iterator = iterator_factory()
    if isinstance(iterator, NodeIterator) and limit is not None:
        data = getattr(iterator, "_data", None) or {}
        edges = data.get("edges") or []
        nodes = [edge.get("node", edge) for edge in edges[:limit]]
        page_info = data.get("page_info") or {}
        has_next = page_info.get("has_next_page")
        if has_next is None and len(edges) > limit:
            has_next = True
        total_count = data.get("count")
        return nodes, bool(has_next) if has_next is not None else None, total_count

    items: list[Any] = []
    has_more = False
    for idx, item in enumerate(iterator):
        if limit is not None and idx >= limit:
            has_more = True
            break
        items.append(item)
    return items, has_more, None


def _derive_profile_counts(
    profile: Any,
    is_accessible: bool,
    max_items: Optional[int] = MAX_PREVIEW_SCAN,
) -> tuple[CountEstimate, CountEstimate, CountEstimate]:
    """Derive posts, Reels tab, and videos (incl. carousel) counts without expensive scans."""
    raw_node = getattr(profile, "_node", None)
    node_dict = raw_node if isinstance(raw_node, dict) else {}

    mediacount = getattr(profile, "mediacount", None)
    if mediacount is None:
        mediacount = node_dict.get("media_count") or node_dict.get("all_media_count")
    posts_count = (
        CountEstimate(int(mediacount), "exact")
        if isinstance(mediacount, int)
        else CountEstimate(None, "unknown", "not exposed by Instagram")
    )

    if not is_accessible:
        unknown_priv = CountEstimate(None, "unknown", "private profile")
        return posts_count, unknown_priv, unknown_priv

    has_clips = node_dict.get("has_clips")
    explicit_clips = node_dict.get("total_clips_count")
    if explicit_clips is None:
        explicit_clips = node_dict.get("clips_count")

    # 1. Inspect posts (prefer embedded page data first to avoid extra requests when capped).
    timeline_conn = node_dict.get("edge_owner_to_timeline_media") or {}
    embedded_edges = timeline_conn.get("edges")
    if not embedded_edges:
        page_user = getattr(profile, "_page_user", None)
        if isinstance(page_user, dict):
            polaris_conn = page_user.get("polaris_ordered_timeline_connection") or {}
            if polaris_conn.get("edges") is not None:
                timeline_conn = polaris_conn
                embedded_edges = polaris_conn.get("edges")

    posts_nodes: list[Any] = []
    posts_has_next: Optional[bool] = None
    posts_scan_failed = False

    if isinstance(mediacount, int) and mediacount == 0:
        posts_has_next = False
    elif isinstance(embedded_edges, list) and (
        max_items is not None or not bool((timeline_conn.get("page_info") or {}).get("has_next_page"))
    ):
        posts_nodes = [edge.get("node", edge) for edge in embedded_edges[:max_items]]
        posts_has_next = bool((timeline_conn.get("page_info") or {}).get("has_next_page"))
        if max_items is not None and len(embedded_edges) > max_items:
            posts_has_next = True
    else:
        try:
            posts_nodes, posts_has_next, _ = _inspect_first_page(profile.get_posts, limit=max_items)
        except Exception:
            posts_scan_failed = True

    # 2. Inspect Reels tab (0 requests if has_clips is False, count already known, or logged-out Instaloader context).
    reels_nodes: list[Any] = []
    reels_has_next: Optional[bool] = None
    ctx = getattr(profile, "_context", None)
    logged_in_ctx = getattr(ctx, "is_logged_in", True) if ctx is not None else True
    if isinstance(explicit_clips, int):
        reels_count = CountEstimate(int(explicit_clips), "exact")
    elif has_clips is False:
        reels_count = CountEstimate(0, "exact", "Reels tab empty/disabled")
    elif not logged_in_ctx:
        reels_count = CountEstimate(None, "unknown", "login/cookies required for Reels tab count")
    else:
        try:
            reels_nodes, reels_has_next, reels_total = _inspect_first_page(profile.get_reels, limit=max_items)
            if isinstance(reels_total, int):
                reels_count = CountEstimate(reels_total, "exact")
            elif reels_has_next is False:
                reels_count = CountEstimate(len(reels_nodes), "exact")
            elif reels_nodes:
                reels_count = CountEstimate(
                    len(reels_nodes),
                    "partial",
                    f"first {len(reels_nodes)} on Reels tab checked; full scan skipped",
                )
            else:
                reels_count = CountEstimate(0, "exact") if has_clips is False else CountEstimate(None, "unknown", "Reels tab unavailable")
        except Exception:
            reels_count = CountEstimate(None, "unknown", "Reels tab not scanned/unavailable")

    # 3. Compute videos including carousel slides across inspected posts + deduplicated reels-only items.
    if isinstance(mediacount, int) and mediacount == 0 and reels_count.precision == "exact" and (reels_count.value or 0) == 0:
        return posts_count, reels_count, CountEstimate(0, "exact")

    if posts_scan_failed and not reels_nodes:
        return posts_count, reels_count, CountEstimate(None, "unknown", "timeline unavailable")

    posts_complete = (
        (isinstance(mediacount, int) and mediacount == 0)
        or (posts_has_next is False and not posts_scan_failed)
    )
    reels_complete = (
        has_clips is False
        or reels_has_next is False
        or (reels_count.precision == "exact" and reels_count.value == 0)
    )
    videos_count = _compute_video_counts(
        posts_nodes,
        reels_nodes,
        posts_complete=posts_complete,
        reels_complete=reels_complete,
        empty_unknown_note="no sample items available",
        partial_reason="full scan skipped",
    )
    return posts_count, reels_count, videos_count


def _classify_gallery_dl_error(exc: Optional[Exception], logs: list[str]) -> ReelVaultError:
    """Convert gallery-dl exception and captured logs into a categorized ReelVaultError."""
    from gallery_dl import exception as gdl_exc  # type: ignore

    msg = str(exc) if exc is not None else ""
    joined_logs = " ; ".join(str(item) for item in logs[-8:] if item)
    combined = f"{msg} | {joined_logs}".strip(" |")

    if isinstance(exc, gdl_exc.ChallengeError):
        return ReelVaultError("blocked", msg or joined_logs or "Instagram challenge encountered")
    if isinstance(exc, (gdl_exc.AuthRequired, gdl_exc.AuthenticationError, gdl_exc.AuthorizationError)):
        return ReelVaultError("auth_required", msg or joined_logs or "Instagram authentication required")
    if isinstance(exc, gdl_exc.HttpError):
        status_code = getattr(exc, "status", None)
        cat = classify_error_message(combined, status_code=status_code)
        return ReelVaultError(cat, msg or joined_logs or f"HTTP {status_code}")
    if isinstance(exc, gdl_exc.NotFoundError):
        cat = classify_error_message(combined)
        if cat in ("blocked", "auth_required", "rate_limited", "private"):
            return ReelVaultError(cat, combined)
        return ReelVaultError("not_found", msg or joined_logs or "Profile or resource not found")

    cat = classify_error_message(combined)
    return ReelVaultError(cat, msg or joined_logs or "gallery-dl request failed")


class _PreviewCutoffReached(Exception):
    """Raised before requesting an unnecessary page once quick-preview cap is reached."""


def _get_gdl_cache_file() -> str:
    """Resolve user-scoped gallery-dl cache file (never writes to cwd; falls back to :memory:)."""
    if os.name == "nt":
        base = os.environ.get("LOCALAPPDATA") or os.environ.get("APPDATA")
        cache_dir = Path(base) / "reelvault" if base else Path.home() / ".cache" / "reelvault"
    else:
        xdg = os.environ.get("XDG_CACHE_HOME")
        cache_dir = (Path(xdg) if xdg else Path.home() / ".cache") / "reelvault"
    try:
        cache_dir.mkdir(parents=True, exist_ok=True)
        return str(cache_dir / "gdl-cache.sqlite3")
    except OSError:
        return ":memory:"


def _gdl_delay_value(delay: float) -> list[float]:
    """Preserve gallery-dl's 6-12s request floor even if a smaller positive --delay is passed."""
    low = max(6.0, float(delay))
    high = max(12.0, low * 1.5)
    return [low, high]


def scan_profile_inventory_gallery_dl(
    target: Any,
    auth: AuthConfig,
    *,
    max_items: Optional[int] = QUICK_PREVIEW_MAX_ITEMS,
    delay: float = 0.0,
    progress_cb: Optional[Callable[[str], None]] = None,
    reported_posts_hint: Optional[int] = None,
    is_accessible_hint: Optional[bool] = None,
) -> tuple[CountEstimate, CountEstimate, CountEstimate, CountEstimate, dict[str, Any]]:
    """Paginate InstagramAPI.user_feed() and user_reels() raw pages without per-Reel media() calls.

    Returns (reported_posts_count, posts_count, reels_count, videos_count, user_meta).
    """
    from gallery_dl import config as gdl_config  # type: ignore
    from gallery_dl import extractor as gdl_extractor  # type: ignore

    handle = f"id:{target}" if isinstance(target, int) else str(target)
    display_user = str(target)
    kv: list[tuple[tuple[str, ...], str, Any]] = [
        (("cache",), "file", _get_gdl_cache_file()),
        (("extractor", "instagram"), "cookies-update", False),
        (("extractor", "instagram"), "user-cache", "memory"),
        (("extractor", "instagram"), "retries", 0),
    ]
    if auth.cookies_dict:
        kv.append((("extractor", "instagram"), "cookies", dict(auth.cookies_dict)))
    elif auth.cookies_from_browser:
        kv.append((("extractor", "instagram"), "cookies", [auth.cookies_from_browser]))
    if delay > 0.0:
        kv.append((("extractor", "instagram"), "sleep-request", _gdl_delay_value(delay)))

    info_url = f"https://www.instagram.com/{handle}/info/"
    with gdl_config.apply(kv), _capture_gallery_dl_logs() as logs:
        extr = gdl_extractor.find(info_url)
        if extr is None:
            raise ReelVaultError("validation", f"Unsupported Instagram target for preview: {handle}")
        extr.initialize()
        api = extr.api

        try:
            user_meta = api.user(handle, check_private=True)
        except Exception as exc:
            raise _classify_gallery_dl_error(exc, logs) from None

        if logs:
            user_log_cat = classify_error_message(" ; ".join(logs))
            if user_log_cat in ("blocked", "rate_limited"):
                raise ReelVaultError(user_log_cat, " ; ".join(logs))

        if not isinstance(user_meta, dict):
            user_meta = {}

        display_user = str(user_meta.get("username") or display_user)
        if user_meta.get("has_blocked_viewer"):
            raise ReelVaultError("blocked", f"@{display_user} has blocked the current account/session.")

        reported_media = user_meta.get("media_count")
        if reported_media is None:
            reported_media = reported_posts_hint
        reported_posts_count = (
            CountEstimate(int(reported_media), "exact")
            if isinstance(reported_media, int)
            else CountEstimate(None, "unknown", "not exposed by Instagram")
        )

        is_private = bool(user_meta.get("is_private"))
        fs = user_meta.get("friendship_status") if isinstance(user_meta.get("friendship_status"), dict) else {}
        followed = user_meta.get("followed_by_viewer")
        if followed is None and fs:
            followed = fs.get("following")
        if is_accessible_hint is not None:
            is_accessible = is_accessible_hint
        else:
            is_own = bool(auth.username and display_user.lower() == auth.username.lower())
            is_accessible = (not is_private) or (auth.is_authenticated and (bool(followed) or is_own))

        if not is_accessible:
            unknown_priv = CountEstimate(None, "unknown", "private profile")
            return reported_posts_count, unknown_priv, unknown_priv, unknown_priv, user_meta

        has_clips = user_meta.get("has_clips")
        explicit_clips = user_meta.get("total_clips_count")
        if explicit_clips is None:
            explicit_clips = user_meta.get("clips_count")

        video_counter = _StreamingVideoCounter()

        def _scan_tab(tab_iter_fn: Callable[[str], Any], on_node: Callable[[Any], None], label: str) -> tuple[int, bool, Optional[ReelVaultError]]:
            scanned = 0
            has_more = False
            tab_err: Optional[ReelVaultError] = None
            orig_init_cursor = getattr(extr, "_init_cursor", None)
            orig_update_cursor = getattr(extr, "_update_cursor", None)
            if callable(orig_init_cursor):
                def _no_init_cursor() -> None:
                    return None
                extr._init_cursor = _no_init_cursor
            if max_items is not None and callable(orig_update_cursor):
                def _guarded_update_cursor(cursor_val: Any) -> Any:
                    if scanned >= max_items and cursor_val:
                        raise _PreviewCutoffReached()
                    return cursor_val
                extr._update_cursor = _guarded_update_cursor
            try:
                for node in tab_iter_fn(handle):
                    if max_items is not None and scanned >= max_items:
                        has_more = True
                        break
                    on_node(node)
                    scanned += 1
                    if progress_cb is not None and (scanned == 1 or scanned % 12 == 0):
                        progress_cb(f"Scanning @{display_user} {label}: {scanned} item(s)...")
            except _PreviewCutoffReached:
                has_more = True
            except Exception as exc:
                err = _classify_gallery_dl_error(exc, logs)
                if err.category == "blocked":
                    raise err from None
                tab_err = err
            else:
                if logs:
                    log_cat = classify_error_message(" ; ".join(logs))
                    if log_cat == "blocked":
                        raise ReelVaultError("blocked", " ; ".join(logs))
                    if log_cat in ("auth_required", "rate_limited") and scanned == 0:
                        tab_err = ReelVaultError(log_cat, " ; ".join(logs))
            finally:
                if callable(orig_update_cursor):
                    extr._update_cursor = orig_update_cursor
                if callable(orig_init_cursor):
                    extr._init_cursor = orig_init_cursor
            return scanned, has_more, tab_err

        # 1. Paginate raw grid posts via user_feed() (no api.media() expansion).
        posts_scanned = 0
        posts_has_more = False
        posts_error: Optional[ReelVaultError] = None
        if not (isinstance(reported_media, int) and reported_media == 0):
            logs.clear()
            posts_scanned, posts_has_more, posts_error = _scan_tab(
                api.user_feed, video_counter.add_post, "grid posts"
            )

        if posts_error is not None:
            if posts_scanned:
                posts_count = CountEstimate(
                    posts_scanned,
                    "partial",
                    f"stopped after {posts_scanned} item(s) ({posts_error.category})",
                )
            else:
                posts_count = CountEstimate(
                    None,
                    "unknown",
                    f"grid scan unavailable ({posts_error.category})",
                )
        elif posts_has_more:
            posts_count = CountEstimate(
                posts_scanned,
                "partial",
                f"quick preview limit {max_items} reached; full scan skipped",
            )
        elif (
            posts_scanned == 0
            and isinstance(reported_media, int)
            and reported_media > 0
            and not auth.is_authenticated
        ):
            posts_count = CountEstimate(
                None,
                "unknown",
                f"0 grid posts returned while Instagram reports {reported_media}; login/cookies may be required",
            )
        else:
            posts_count = CountEstimate(posts_scanned, "exact")

        # 2. Paginate raw Reels tab via user_reels() (avoids costly per-Reel media(code) expansion).
        reels_scanned = 0
        reels_has_more = False
        reels_error: Optional[ReelVaultError] = None
        skip_reels_scan = (
            has_clips is False
            or (isinstance(explicit_clips, int) and explicit_clips == 0)
            or (posts_error is not None and posts_error.category == "rate_limited")
        )
        if has_clips is False or (isinstance(explicit_clips, int) and explicit_clips == 0):
            reels_count = CountEstimate(0, "exact", "Reels tab empty/disabled" if has_clips is False else "")
        elif skip_reels_scan:
            reels_error = posts_error
            reels_count = CountEstimate(None, "unknown", f"Reels tab skipped ({posts_error.category})")
        else:
            logs.clear()
            reels_scanned, reels_has_more, reels_error = _scan_tab(
                api.user_reels, video_counter.add_reel, "Reels tab"
            )

            if reels_error is not None:
                if reels_scanned:
                    reels_count = CountEstimate(
                        reels_scanned,
                        "partial",
                        f"stopped after {reels_scanned} item(s) ({reels_error.category})",
                    )
                elif isinstance(explicit_clips, int):
                    reels_count = CountEstimate(int(explicit_clips), "exact")
                else:
                    reels_count = CountEstimate(
                        None,
                        "unknown",
                        f"Reels tab unavailable ({reels_error.category})",
                    )
            elif reels_has_more:
                if isinstance(explicit_clips, int):
                    reels_count = CountEstimate(int(explicit_clips), "exact")
                else:
                    reels_count = CountEstimate(
                        reels_scanned,
                        "partial",
                        f"quick preview limit {max_items} reached; full scan skipped",
                    )
            elif isinstance(explicit_clips, int):
                reels_count = CountEstimate(int(explicit_clips), "exact")
            elif reels_scanned == 0 and has_clips is True and not auth.is_authenticated:
                reels_count = CountEstimate(None, "unknown", "login/cookies required for Reels tab")
            else:
                reels_count = CountEstimate(reels_scanned, "exact")

        # 3. Compute deduplicated video counts (incl. each carousel video slide).
        posts_complete = posts_count.precision == "exact"
        reels_complete = (
            has_clips is False
            or (isinstance(explicit_clips, int) and explicit_clips == 0)
            or (reels_error is None and not reels_has_more and reels_count.precision == "exact")
        )
        partial_reasons: list[str] = []
        if posts_has_more or reels_has_more:
            partial_reasons.append(f"quick preview limit {max_items} reached; full scan skipped")
        if posts_error is not None:
            partial_reasons.append(f"grid stopped ({posts_error.category})")
        if reels_error is not None and not skip_reels_scan:
            partial_reasons.append(f"Reels stopped ({reels_error.category})")
        if not partial_reasons and not (posts_complete and reels_complete):
            partial_reasons.append("incomplete tab scan")

        videos_count = video_counter.finalize(
            posts_complete=posts_complete,
            reels_complete=reels_complete,
            empty_unknown_note="; ".join(partial_reasons) or "timeline unavailable",
            partial_reason="; ".join(partial_reasons) or "full scan skipped",
        )
        return reported_posts_count, posts_count, reels_count, videos_count, user_meta


def _safe_profile_attr(profile: Any, attr: str, default: Any = None) -> Any:
    """Safely read a Profile property without failing lookup on optional logged-out omissions."""
    _ensure_instaloader()
    try:
        return getattr(profile, attr)
    except (InstaloaderException, KeyError, AttributeError):
        return default


def lookup_profile_with_loader(loader: Any, target: Any, auth: AuthConfig) -> ProfileSummary:
    """Perform actual Instagram profile lookup and build a ProfileSummary."""
    _ensure_instaloader()
    try:
        if isinstance(target, int):
            profile = Profile.from_id(loader.context, target)
        else:
            profile = Profile.from_username(loader.context, target)
        username = profile.username
        userid = profile.userid
        is_private = bool(profile.is_private)
    except (AbortDownloadException, InstaloaderException) as exc:
        raise classify_instaloader_exception(exc, getattr(loader.context, "error_log", None)) from None

    raw_node = getattr(profile, "_node", None)
    node_dict = raw_node if isinstance(raw_node, dict) else {}
    if node_dict.get("has_blocked_viewer"):
        raise ReelVaultError("blocked", f"@{username} has blocked the current account/session.")

    full_name = node_dict.get("full_name")
    if full_name is None:
        full_name = _safe_profile_attr(profile, "full_name", "") or ""
    biography = node_dict.get("biography")
    if biography is None:
        biography = _safe_profile_attr(profile, "biography", "") or ""
    external_url = node_dict.get("external_url")
    if external_url is None and auth.is_authenticated:
        external_url = _safe_profile_attr(profile, "external_url", "") or ""
    external_url = external_url or ""

    followers = node_dict.get("follower_count")
    if followers is None:
        followers = (node_dict.get("edge_followed_by") or {}).get("count")
    if followers is None:
        followers = _safe_profile_attr(profile, "followers", None)

    followees = node_dict.get("following_count")
    if followees is None:
        followees = (node_dict.get("edge_follow") or {}).get("count")
    if followees is None:
        followees = _safe_profile_attr(profile, "followees", None)

    igtv_count = (node_dict.get("edge_felix_video_timeline") or {}).get("count")
    if igtv_count is None:
        igtv_count = _safe_profile_attr(profile, "igtvcount", None)

    is_own = bool(auth.username and username.lower() == auth.username.lower())
    followed_by_viewer = bool(
        node_dict.get("followed_by_viewer")
        if "followed_by_viewer" in node_dict
        else _safe_profile_attr(profile, "followed_by_viewer", False)
    )
    is_accessible = (not is_private) or (auth.is_authenticated and (followed_by_viewer or is_own))

    mediacount = node_dict.get("media_count") or node_dict.get("all_media_count")
    if mediacount is None:
        mediacount = _safe_profile_attr(profile, "mediacount", None)
    reported_posts_count = (
        CountEstimate(int(mediacount), "exact")
        if isinstance(mediacount, int)
        else CountEstimate(None, "unknown", "not exposed by Instagram")
    )

    engine = getattr(loader, "_reelvault_engine", "auto")
    if not isinstance(engine, str):
        engine = "auto"
    delay_val = getattr(loader, "_reelvault_delay", 0.0)
    delay = float(delay_val) if isinstance(delay_val, (int, float)) else 0.0
    full_preview = getattr(loader, "_reelvault_full_preview", False) is True
    skip_inventory = getattr(loader, "_reelvault_skip_inventory", False) is True
    max_preview_items = None if full_preview else QUICK_PREVIEW_MAX_ITEMS
    progress_cb = getattr(loader, "_reelvault_progress_cb", None)
    if not callable(progress_cb):
        progress_cb = None

    use_gallery_dl_preview = (
        is_accessible
        and engine != "instaloader"
        and isinstance(Profile, type)
        and isinstance(profile, Profile)
    )

    gdl_user_meta: Optional[dict[str, Any]] = None
    if skip_inventory:
        unknown_fast = CountEstimate(None, "unknown", "skipped in direct download mode")
        posts_count = unknown_fast
        reels_count = unknown_fast
        videos_count = unknown_fast
    elif use_gallery_dl_preview:
        try:
            gdl_reported, posts_count, reels_count, videos_count, user_meta = scan_profile_inventory_gallery_dl(
                username,
                auth,
                max_items=max_preview_items,
                delay=delay,
                progress_cb=progress_cb,
                reported_posts_hint=reported_posts_count.value,
                is_accessible_hint=is_accessible,
            )
            if isinstance(user_meta, dict) and user_meta:
                gdl_user_meta = user_meta
            if reported_posts_count.value is None and gdl_reported.value is not None:
                reported_posts_count = gdl_reported
        except ReelVaultError as gdl_err:
            if gdl_err.category in ("blocked", "private", "not_found"):
                raise
            unknown_reason = f"paginated scan unavailable ({gdl_err.category})"
            posts_count = CountEstimate(None, "unknown", unknown_reason)
            reels_count = CountEstimate(None, "unknown", unknown_reason)
            videos_count = CountEstimate(None, "unknown", unknown_reason)
    else:
        fallback_limit = None if full_preview else MAX_PREVIEW_SCAN
        posts_count, reels_count, videos_count = _derive_profile_counts(
            profile,
            is_accessible=is_accessible,
            max_items=fallback_limit,
        )

    return ProfileSummary(
        userid=userid,
        username=username,
        full_name=full_name,
        biography=biography,
        external_url=external_url,
        followers=followers,
        followees=followees,
        is_private=is_private,
        is_verified=bool(node_dict.get("is_verified", False)),
        is_accessible=is_accessible,
        is_own_account=is_own,
        has_clips=node_dict.get("has_clips"),
        igtv_count=igtv_count,
        posts_count=posts_count,
        reels_count=reels_count,
        videos_count=videos_count,
        reported_posts_count=reported_posts_count,
        profile_obj=profile,
        gdl_user_meta=gdl_user_meta,
    )


def rescan_profile_counts_full(
    summary: ProfileSummary,
    auth: AuthConfig,
    *,
    delay: float = 0.0,
    engine: str = "auto",
    progress_cb: Optional[Callable[[str], None]] = None,
) -> ProfileSummary:
    """Re-run full paginated inventory scan (no item limit) to refine partial preview counts."""
    if not summary.is_accessible:
        return summary
    _ensure_instaloader()

    if engine != "instaloader" and isinstance(Profile, type) and isinstance(summary.profile_obj, Profile):
        gdl_reported, posts_count, reels_count, videos_count, user_meta = scan_profile_inventory_gallery_dl(
            summary.username,
            auth,
            max_items=None,
            delay=delay,
            progress_cb=progress_cb,
            reported_posts_hint=summary.reported_posts_count.value if summary.reported_posts_count else None,
            is_accessible_hint=summary.is_accessible,
        )
        reported = summary.reported_posts_count
        if reported is None or (reported.value is None and gdl_reported.value is not None):
            reported = gdl_reported
        return ProfileSummary(
            userid=summary.userid,
            username=summary.username,
            full_name=summary.full_name,
            biography=summary.biography,
            external_url=summary.external_url,
            followers=summary.followers,
            followees=summary.followees,
            is_private=summary.is_private,
            is_verified=summary.is_verified,
            is_accessible=summary.is_accessible,
            is_own_account=summary.is_own_account,
            has_clips=summary.has_clips,
            igtv_count=summary.igtv_count,
            posts_count=posts_count,
            reels_count=reels_count,
            videos_count=videos_count,
            reported_posts_count=reported,
            profile_obj=summary.profile_obj,
            gdl_user_meta=user_meta or summary.gdl_user_meta,
        )

    if summary.profile_obj is not None:
        posts_count, reels_count, videos_count = _derive_profile_counts(
            summary.profile_obj,
            is_accessible=summary.is_accessible,
            max_items=None,
        )
        return ProfileSummary(
            userid=summary.userid,
            username=summary.username,
            full_name=summary.full_name,
            biography=summary.biography,
            external_url=summary.external_url,
            followers=summary.followers,
            followees=summary.followees,
            is_private=summary.is_private,
            is_verified=summary.is_verified,
            is_accessible=summary.is_accessible,
            is_own_account=summary.is_own_account,
            has_clips=summary.has_clips,
            igtv_count=summary.igtv_count,
            posts_count=posts_count,
            reels_count=reels_count,
            videos_count=videos_count,
            reported_posts_count=summary.reported_posts_count,
            profile_obj=summary.profile_obj,
            gdl_user_meta=summary.gdl_user_meta,
        )
    return summary


def lookup_media_with_loader(loader: Any, target: legacy.MediaTarget) -> MediaLookupSummary:
    """Perform actual lookup for a single post, Reel, or TV link."""
    _ensure_instaloader()
    try:
        post = Post.from_shortcode(loader.context, target.shortcode)
        video_slides = 0
        is_carousel = getattr(post, "typename", None) == "GraphSidecar"
        if is_carousel:
            video_slides, _ = _count_videos_in_post_data(post)
        owner = getattr(post, "owner_username", None)
        return MediaLookupSummary(
            shortcode=post.shortcode,
            kind=target.kind,
            mediaid=post.mediaid,
            is_video=bool(post.is_video),
            is_carousel=is_carousel,
            video_slides=video_slides,
            date_utc=post.date_utc,
            owner_username=owner,
            post_obj=post,
        )
    except (AbortDownloadException, InstaloaderException) as exc:
        raise classify_instaloader_exception(exc, getattr(loader.context, "error_log", None)) from None


def format_profile_summary(summary: ProfileSummary, planned_sections: Optional[list[str]] = None) -> str:
    """Render profile metadata and counts cleanly for interactive or dry-run display."""
    badge = " [verified]" if summary.is_verified else ""
    visibility = "Private" if summary.is_private else "Public"
    if summary.is_private:
        visibility += " (accessible)" if summary.is_accessible else " (access restricted)"
    followers = f"{summary.followers:,}" if isinstance(summary.followers, int) else "unknown"
    following = f"{summary.followees:,}" if isinstance(summary.followees, int) else "unknown"

    lines = [
        f"Profile: @{summary.username}{badge}" + (f" ({summary.full_name})" if summary.full_name else ""),
        f"User ID: {summary.userid if summary.userid is not None else 'unknown'} | Visibility: {visibility}",
        f"Followers: {followers} | Following: {following}",
    ]
    if summary.reported_posts_count is not None:
        lines.append(f"Instagram reported posts: {summary.reported_posts_count.format_display()}")
    lines.extend([
        f"Posts: {summary.posts_count.format_display()}",
        f"Reels tab: {summary.reels_count.format_display()}",
        f"Videos (incl. carousel): {summary.videos_count.format_display()}",
    ])
    if summary.external_url:
        lines.append(f"Website: {summary.external_url}")
    if summary.biography:
        bio_one_line = " ".join(summary.biography.split())
        if len(bio_one_line) > 140:
            bio_one_line = bio_one_line[:137] + "..."
        lines.append(f"Bio: {bio_one_line}")
    if planned_sections is not None:
        lines.append(f"Sections: {', '.join(planned_sections)}")
    return "\n".join(lines)


TEMP_SUFFIXES = legacy.TEMP_SUFFIXES


def write_archive(folder: Path, progress_cb: Optional[Callable[[str, int, int, int], None]] = None) -> Path:
    """Create a sibling ZIP archive while excluding leftover partial/temp files."""
    return legacy.write_archive(folder, progress_cb=progress_cb)


def _read_profile_metadata_any(folder: Path) -> dict[str, Any]:
    """Read profile metadata from Instaloader .json.xz or gallery-dl .json files."""
    meta = legacy._read_profile_metadata(folder)
    if meta:
        return meta
    for candidate_dir in (folder / SECTION_DIRS["profile"], folder / "profile"):
        if not candidate_dir.is_dir():
            continue
        for jpath in sorted(candidate_dir.rglob("*.json")):
            try:
                data = json.loads(jpath.read_text(encoding="utf-8"))
                if isinstance(data, dict):
                    node = data.get("user") if isinstance(data.get("user"), dict) else data.get("node", data)
                    if isinstance(node, dict) and node.get("username"):
                        return node
            except Exception:
                continue
    return {}


def _organize_archive_with_stats(
    folder: Path,
    profile_obj: Any = None,
    profile_summary: Optional[ProfileSummary] = None,
) -> tuple[Path, dict[str, Any]]:
    """Organize outputs and return (folder, stats) in a single summary traversal."""
    folder = Path(folder)
    if not folder.is_dir():
        return folder, {"total_files": 0, "total_media": 0, "total_bytes": 0, "sections": {}}

    # Preserve leftover .part/.ytdl partial files in raw dirs so legacy organize_archive
    # never moves incomplete downloads into metadata/ or masks missing media on resume.
    raw_sections = ("profile", "posts", "reels", "stories", "highlights", "reposts", "tagged")
    stashed_partials: list[tuple[Path, Path]] = []
    stash_root = folder / ".reelvault_partials_tmp"
    for raw_name in raw_sections:
        raw_dir = folder / raw_name
        if not raw_dir.is_dir():
            continue
        for item, _ in legacy._iter_files_scandir(raw_dir, sorted_walk=True):
            if item.name.endswith((".part", ".ytdl")):
                rel = item.relative_to(folder)
                tmp_dst = stash_root / rel
                tmp_dst.parent.mkdir(parents=True, exist_ok=True)
                os.replace(item, tmp_dst)
                stashed_partials.append((tmp_dst, folder / rel))

    safe_profile_obj = None
    if profile_summary is not None or profile_obj is not None:
        from types import SimpleNamespace

        safe_mediacount = None
        if profile_summary is not None:
            if profile_summary.posts_count.value is not None and profile_summary.posts_count.precision == "exact":
                safe_mediacount = profile_summary.posts_count.value
            elif profile_summary.reported_posts_count and profile_summary.reported_posts_count.value is not None:
                safe_mediacount = profile_summary.reported_posts_count.value
            elif profile_summary.posts_count.value is not None:
                safe_mediacount = profile_summary.posts_count.value
        if safe_mediacount is None and profile_obj is not None:
            safe_mediacount = _safe_profile_attr(profile_obj, "mediacount", None)

        safe_profile_obj = SimpleNamespace(
            username=getattr(profile_summary, "username", None) or _safe_profile_attr(profile_obj, "username", None),
            userid=getattr(profile_summary, "userid", None) or _safe_profile_attr(profile_obj, "userid", None),
            full_name=getattr(profile_summary, "full_name", None) or _safe_profile_attr(profile_obj, "full_name", "") or "",
            biography=getattr(profile_summary, "biography", None) or _safe_profile_attr(profile_obj, "biography", "") or "",
            followers=getattr(profile_summary, "followers", None) if getattr(profile_summary, "followers", None) is not None else _safe_profile_attr(profile_obj, "followers", None),
            followees=getattr(profile_summary, "followees", None) if getattr(profile_summary, "followees", None) is not None else _safe_profile_attr(profile_obj, "followees", None),
            mediacount=safe_mediacount,
            external_url=getattr(profile_summary, "external_url", None) or _safe_profile_attr(profile_obj, "external_url", "") or "",
        )

    try:
        # Organize Instaloader / standard sections without redundant INDEX.md traversal.
        legacy.organize_archive(folder, profile_obj=safe_profile_obj, write_index=False)

        # Organize gallery-dl reposts section if present.
        legacy._organize_media_section(folder / "reposts", folder / SECTION_DIRS["reposts"], allow_carousels=True)
    finally:
        for tmp_src, orig_dst in stashed_partials:
            if tmp_src.exists():
                orig_dst.parent.mkdir(parents=True, exist_ok=True)
                os.replace(tmp_src, orig_dst)
        if stash_root.is_dir():
            legacy._prune_empty_dirs(stash_root)
            try:
                stash_root.rmdir()
            except OSError:
                pass

    # Ensure profile_info.txt exists using ProfileSummary or JSON metadata if needed.
    dest_profile = folder / SECTION_DIRS["profile"]
    meta = _read_profile_metadata_any(folder)
    username = (
        getattr(profile_summary, "username", None)
        or getattr(safe_profile_obj, "username", None)
        or meta.get("username")
    )
    if username and not (dest_profile / "profile_info.txt").is_file():
        dest_profile.mkdir(parents=True, exist_ok=True)
        userid = getattr(profile_summary, "userid", None) or getattr(safe_profile_obj, "userid", None) or meta.get("id") or meta.get("pk")
        full_name = getattr(profile_summary, "full_name", None) or getattr(safe_profile_obj, "full_name", "") or meta.get("full_name") or ""
        bio = getattr(profile_summary, "biography", None) or getattr(safe_profile_obj, "biography", "") or meta.get("biography") or ""
        followers = getattr(profile_summary, "followers", None)
        if followers is None:
            followers = getattr(safe_profile_obj, "followers", None)
        if followers is None:
            followers = meta.get("follower_count") or meta.get("count_followed")
        followees = getattr(profile_summary, "followees", None)
        if followees is None:
            followees = getattr(safe_profile_obj, "followees", None)
        if followees is None:
            followees = meta.get("following_count") or meta.get("count_follow")
        mediacount = getattr(safe_profile_obj, "mediacount", None)
        if mediacount is None:
            mediacount = meta.get("media_count") or meta.get("count_media")
        external_url = getattr(profile_summary, "external_url", None) or getattr(safe_profile_obj, "external_url", "") or meta.get("external_url") or ""
        lines = [
            f"Username: @{username}",
            f"User ID: {userid or 'unknown'}",
            f"Full Name: {full_name}",
            f"Posts: {mediacount if mediacount is not None else 'unknown'}",
            f"Followers: {followers if followers is not None else 'unknown'}",
            f"Following: {followees if followees is not None else 'unknown'}",
        ]
        if external_url:
            lines.append(f"External URL: {external_url}")
        if bio:
            lines.extend(["", "Biography:", bio])
        (dest_profile / "profile_info.txt").write_text("\n".join(lines) + "\n", encoding="utf-8")

    # Single folder summary traversal reused for INDEX.md and caller summary.
    stats = legacy.summarize_folder(folder)
    legacy.write_index_markdown(folder, profile_obj=safe_profile_obj, stats=stats)
    return folder, stats


def organize_archive(
    folder: Path,
    profile_obj: Any = None,
    profile_summary: Optional[ProfileSummary] = None,
) -> Path:
    """Organize both Instaloader and gallery-dl outputs into ReelVault's section layout."""
    out_folder, _ = _organize_archive_with_stats(
        folder,
        profile_obj=profile_obj,
        profile_summary=profile_summary,
    )
    return out_folder


class _GalleryDLSignalHandler(logging.Handler):
    """Capture gallery-dl warnings/errors to detect restrictions cleanly."""

    def __init__(self, ui: Optional[ui_mod.ReelVaultUI] = None) -> None:
        super().__init__(level=logging.WARNING)
        self.messages: list[str] = []
        self._ui = ui

    def emit(self, record: logging.LogRecord) -> None:
        try:
            self.messages.append(record.getMessage())
            if self._ui is not None:
                self._ui.on_log_record(record)
        except Exception:
            pass


@contextmanager
def _capture_gallery_dl_logs():
    logger_names = ("gallery-dl", "instagram", "download", "archive", "postprocessor", "ytdl")
    ui = ui_mod.ACTIVE_UI.get()
    suppress_console = bool(ui is not None and (ui.rich_enabled or ui.quiet))
    handler = _GalleryDLSignalHandler(ui=ui if suppress_console else None)
    loggers = [logging.getLogger(name) for name in logger_names]
    prev_propagate = [lgr.propagate for lgr in loggers]
    for lgr in loggers:
        lgr.addHandler(handler)
        if suppress_console:
            lgr.propagate = False
    try:
        yield handler.messages
    finally:
        for lgr, old_prop in zip(loggers, prev_propagate):
            lgr.removeHandler(handler)
            lgr.propagate = old_prop


def _configure_gallery_dl(
    *,
    folder: Path,
    section: str,
    args: argparse.Namespace,
    auth: AuthConfig,
    archive_db: Optional[Path],
    ffmpeg_exe: Optional[str],
    state_cursor: Optional[str] = None,
) -> list[tuple[tuple[str, ...], str, Any]]:
    """Build gallery-dl config tuples for a single Instagram section."""
    has_ffmpeg = bool(ffmpeg_exe or shutil.which("ffmpeg"))
    ytdl_raw_opts: dict[str, Any] = {
        "quiet": True,
        "no_warnings": True,
        "noprogress": True,
        "concurrent_fragment_downloads": 3,
    }
    if ffmpeg_exe:
        ytdl_raw_opts["ffmpeg_location"] = ffmpeg_exe

    kv: list[tuple[tuple[str, ...], str, Any]] = [
        (("cache",), "file", _get_gdl_cache_file()),
        (("output",), "mode", "null"),
        (("extractor",), "base-directory", str(folder)),
        (("extractor",), "skip", True),
        (("extractor", "instagram"), "cookies-update", False),
        (("extractor", "instagram"), "user-cache", "memory"),
        (("extractor", "instagram"), "retries", 0),
        (("extractor", "instagram"), "videos", True if has_ffmpeg else "merged"),
        (("extractor", "instagram"), "warn-images", False),
        (("extractor", "instagram"), "warn-videos", False),
        (("extractor", "instagram"), "covers", not getattr(args, "no_thumbnails", False)),
        (("extractor", "instagram"), "previews", False if getattr(args, "no_thumbnails", False) else "video"),
        (("downloader",), "part", True),
        (("downloader",), "retries", 0),
        (("downloader",), "progress", 0.25),
        (("downloader", "http"), "chunk-size", 262144),
        (("downloader", "ytdl"), "raw-options", ytdl_raw_opts),
    ]

    if auth.cookies_dict:
        kv.append((("extractor", "instagram"), "cookies", dict(auth.cookies_dict)))
    elif auth.cookies_from_browser:
        kv.append((("extractor", "instagram"), "cookies", [auth.cookies_from_browser]))

    if archive_db is not None:
        kv.append((("extractor", "instagram"), "archive", str(archive_db)))
        kv.append((("extractor", "instagram"), "archive-mode", "sqlite"))
        arch_fmt = "{post_id}_{media_id}" if getattr(args, "dedupe_reels", False) else "{subcategory}_{post_id}_{media_id}"
        kv.append((("extractor", "instagram"), "archive-format", arch_fmt))

    delay = float(getattr(args, "delay", 0.0) or 0.0)
    if delay > 0.0:
        kv.append((("extractor", "instagram"), "sleep-request", _gdl_delay_value(delay)))

    max_count = getattr(args, "max_count", None)
    if max_count is not None:
        kv.append((("extractor", "instagram"), "max-posts", int(max_count)))

    if state_cursor:
        kv.append((("extractor", "instagram"), "cursor", state_cursor))

    if not getattr(args, "no_metadata", False) and section not in ("info", "avatar"):
        kv.append((("extractor", "instagram"), "postprocessors", [{"name": "metadata"}]))

    if section == "avatar":
        kv.append((("extractor", "instagram"), "directory", ["profile"]))
        kv.append((("extractor", "instagram"), "filename", GDL_AVATAR_FILENAME_FMT))
    elif section == "highlights":
        kv.append((("extractor", "instagram"), "directory", ["highlights", "{post_id}"]))
        kv.append((("extractor", "instagram"), "filename", GDL_ITEM_FILENAME_FMT))
    elif section in ("stories", "reels"):
        kv.append((("extractor", "instagram"), "directory", [section]))
        kv.append((("extractor", "instagram"), "filename", GDL_ITEM_FILENAME_FMT))
    else:
        kv.append((("extractor", "instagram"), "directory", [section]))
        kv.append((("extractor", "instagram"), "filename", GDL_MEDIA_FILENAME_FMT))

    return kv


def _build_section_url(username: str, section: str) -> str:
    if section == "stories":
        return f"https://www.instagram.com/stories/{username}/"
    return f"https://www.instagram.com/{username}/{section}/"


def _make_gallery_dl_job_class():
    from gallery_dl import exception as gdl_exc  # type: ignore
    from gallery_dl import job as gdl_job  # type: ignore

    class ReelVaultDownloadJob(gdl_job.DownloadJob):
        """DownloadJob supporting ReelVault date/type filters, fast-update, 0-byte checks, and cursor capture."""

        def __init__(
            self,
            url: str,
            *,
            since_dt: Optional[datetime] = None,
            until_dt: Optional[datetime] = None,
            only_videos: bool = False,
            only_photos: bool = False,
            skip_ids: Optional[set[int]] = None,
            carousel_slides: Optional[dict[int, set[int]]] = None,
            carousel_video_slides: Optional[dict[int, set[int]]] = None,
            video_media_ids: Optional[set[int]] = None,
            fast_update: bool = False,
            max_count: Optional[int] = None,
            highlights_root: Optional[Path] = None,
            on_cursor: Optional[Callable[[Optional[str]], None]] = None,
        ):
            super().__init__(url)
            self.since_dt = since_dt
            self.until_dt = until_dt
            self.only_videos = only_videos
            self.only_photos = only_photos
            self.skip_ids = skip_ids or set()
            self.carousel_slides = (
                carousel_slides
                if carousel_slides is not None
                else (_ACTIVE_CAROUSEL_SLIDES.get() or {})
            )
            self.carousel_video_slides = (
                carousel_video_slides
                if carousel_video_slides is not None
                else _ACTIVE_CAROUSEL_VIDEO_SLIDES.get()
            )
            self.video_media_ids = (
                video_media_ids
                if video_media_ids is not None
                else _ACTIVE_VIDEO_MEDIA_IDS.get()
            )
            self.fast_update = fast_update
            self.max_count = max_count
            self.highlights_root = highlights_root
            self.on_cursor = on_cursor
            self.downloaded_files = 0
            self.skipped_files = 0
            self.handled_posts = 0
            self.stopped_early = False
            self.had_failure = False
            self.first_failure_cursor: Optional[str] = None
            self.last_cursor: Optional[str] = None

            adapter = ui_mod.ACTIVE_GDL_ADAPTER.get()
            if adapter is not None:
                self.out = adapter

        def _init(self) -> None:
            super()._init()
            if (
                self.skip_ids
                and getattr(self.extractor, "subcategory", None) == "reels"
                and hasattr(self.extractor, "api")
                and callable(getattr(self.extractor.api, "user_reels", None))
            ):
                orig_user_reels = self.extractor.api.user_reels
                job_ref = self

                def _filtered_user_reels(handle_arg: Any) -> Any:
                    for reel in orig_user_reels(handle_arg):
                        media_node = reel.get("media") if isinstance(reel, dict) else None
                        raw_pk = (
                            media_node.get("pk") or media_node.get("id")
                            if isinstance(media_node, dict)
                            else None
                        )
                        if raw_pk is not None:
                            try:
                                pid = int(str(raw_pk).split("_")[0])
                            except ValueError:
                                pid = None
                            reel_verified = (
                                pid is not None
                                and pid in job_ref.skip_ids
                                and (job_ref.video_media_ids is None or pid in job_ref.video_media_ids)
                            )
                            if reel_verified:
                                is_pinned = bool(
                                    (media_node or {}).get("clips_tab_pinned_user_ids")
                                    or (media_node or {}).get("timeline_pinned_user_ids")
                                )
                                if job_ref.fast_update and not is_pinned:
                                    job_ref.stopped_early = True
                                    raise gdl_exc.StopExtraction()
                                job_ref.skipped_files += 1
                                if getattr(job_ref, "out", None) is not None:
                                    job_ref.out.skip(str((media_node or {}).get("code") or pid))
                                continue
                        yield reel

                self.extractor.api.user_reels = _filtered_user_reels

        def initialize(self, kwdict: Any = None) -> None:
            super().initialize(kwdict)
            if self.pathfmt is not None and getattr(self.pathfmt.check_file, "__name__", "") == "check_file":
                pf = self.pathfmt
                pf.check_file = lambda pathfmt_obj=pf: os.lstat(pathfmt_obj.realpath).st_size > 0

        def _post_timestamp(self, kwdict: dict[str, Any]) -> Optional[datetime]:
            dt = kwdict.get("post_date") or kwdict.get("date")
            if isinstance(dt, datetime) and bool(dt) and dt.year > 1:
                return dt.replace(tzinfo=None) if dt.tzinfo else dt
            return None

        def handle_directory(self, kwdict: dict[str, Any]) -> None:
            dt = self._post_timestamp(kwdict)
            if self.since_dt is not None and dt is not None and dt < self.since_dt:
                if not kwdict.get("pinned"):
                    self.stopped_early = True
                    raise gdl_exc.StopExtraction()
            if self.max_count is not None and self.handled_posts >= self.max_count:
                self.stopped_early = True
                raise gdl_exc.StopExtraction()
            super().handle_directory(kwdict)
            if not (self.until_dt is not None and dt is not None and dt > self.until_dt):
                self.handled_posts += 1

            hl_title = kwdict.get("highlight_title")
            hl_id = kwdict.get("post_id")
            if self.highlights_root is not None and hl_title and hl_id:
                hl_dir = self.highlights_root / str(hl_id)
                hl_dir.mkdir(parents=True, exist_ok=True)
                title_file = hl_dir / "title.txt"
                if not title_file.exists():
                    title_file.write_text(str(hl_title), encoding="utf-8")

        def handle_url(self, url: str, kwdict: dict[str, Any]) -> None:

            dt = self._post_timestamp(kwdict)
            if self.since_dt is not None and dt is not None and dt < self.since_dt:
                return
            if self.until_dt is not None and dt is not None and dt > self.until_dt:
                return

            ext_lower = str(kwdict.get("extension") or "").lower()
            is_preview = str(kwdict.get("media_id") or "").endswith("p") and ext_lower in ("jpg", "jpeg", "png", "webp")
            is_vid = bool(kwdict.get("video_url")) or str(url).startswith("ytdl:") or ext_lower in ("mp4", "mov")
            is_actual_video = is_vid and not is_preview

            post_id = kwdict.get("post_id") or kwdict.get("media_id")
            if post_id is not None:
                try:
                    pid_int = int(str(post_id).split("_")[0])
                except ValueError:
                    pid_int = None
                if pid_int is not None:
                    is_sidecar = kwdict.get("sidecar_media_id") is not None
                    slides_on_disk = self.carousel_slides.get(pid_int)
                    if is_sidecar and slides_on_disk is not None:
                        try:
                            slide_num = int(kwdict.get("num")) if kwdict.get("num") is not None else None
                        except (TypeError, ValueError):
                            slide_num = None
                        try:
                            expected_total = int(kwdict.get("count")) if kwdict.get("count") is not None else 0
                        except (TypeError, ValueError):
                            expected_total = 0
                        all_slides_present = (
                            pid_int in self.skip_ids
                            and (expected_total <= 0 or len(slides_on_disk) >= expected_total)
                        )
                        video_slide_ok = (
                            not is_actual_video
                            or self.carousel_video_slides is None
                            or (slide_num is not None and slide_num in self.carousel_video_slides.get(pid_int, ()))
                        )
                        if all_slides_present and video_slide_ok:
                            if self.fast_update and not kwdict.get("pinned"):
                                self.stopped_early = True
                                raise gdl_exc.StopExtraction()
                            return
                        if slide_num is not None and slide_num in slides_on_disk and video_slide_ok:
                            return
                    elif not is_sidecar and pid_int in self.skip_ids:
                        if not is_actual_video or self.video_media_ids is None or pid_int in self.video_media_ids:
                            if self.fast_update and not kwdict.get("pinned"):
                                self.stopped_early = True
                                raise gdl_exc.StopExtraction()
                            return

            if self.only_videos and not is_vid:
                return
            if self.only_photos and is_vid:
                return

            before_skip = getattr(self, "_skipcnt", 0)
            super().handle_url(url, kwdict)
            if (self.status & 4) != 0 and not self.had_failure:
                self.had_failure = True
                self.first_failure_cursor = getattr(self.extractor, "_cursor", None)
            elif getattr(self, "_skipcnt", 0) == before_skip and (self.status & 4) == 0:
                self.downloaded_files += 1

        def handle_finalize(self) -> None:
            self.last_cursor = getattr(self.extractor, "_cursor", None)
            if self.on_cursor is not None:
                if self.had_failure:
                    self.on_cursor(self.first_failure_cursor)
                elif (self.status != 0 or self.stopped_early) and self.last_cursor:
                    self.on_cursor(self.last_cursor)
            super().handle_finalize()

    return ReelVaultDownloadJob


def _run_gallery_dl_info(username: str, folder: Path, auth: AuthConfig) -> dict[str, Any]:
    """Fetch profile JSON metadata via gallery-dl info extractor."""
    from gallery_dl import config as gdl_config  # type: ignore
    from gallery_dl import job as gdl_job  # type: ignore

    kv: list[tuple[tuple[str, ...], str, Any]] = [
        (("cache",), "file", _get_gdl_cache_file()),
        (("extractor", "instagram"), "cookies-update", False),
        (("extractor", "instagram"), "user-cache", "memory"),
        (("extractor", "instagram"), "retries", 0),
    ]
    if auth.cookies_dict:
        kv.append((("extractor", "instagram"), "cookies", dict(auth.cookies_dict)))
    elif auth.cookies_from_browser:
        kv.append((("extractor", "instagram"), "cookies", [auth.cookies_from_browser]))

    url = _build_section_url(username, "info")
    with gdl_config.apply(kv), _capture_gallery_dl_logs() as logs:
        data_job = gdl_job.DataJob(url, file=None)
        data_job.run()

    if getattr(data_job, "exception", None):
        raise ReelVaultError(
            classify_error_message(str(data_job.exception)),
            str(data_job.exception),
        )
    if logs:
        joined = " ; ".join(logs)
        cat = classify_error_message(joined)
        if cat in ("blocked", "auth_required", "rate_limited"):
            raise ReelVaultError(cat, joined)

    user_meta: dict[str, Any] = {}
    if getattr(data_job, "data_post", None):
        candidate = data_job.data_post[0]
        if isinstance(candidate, dict):
            user_meta = candidate
            meta_dir = folder / "profile"
            meta_dir.mkdir(parents=True, exist_ok=True)
            (meta_dir / f"{username}_info.json").write_text(
                json.dumps(user_meta, indent=2, default=str),
                encoding="utf-8",
            )
    return user_meta


def _run_gallery_dl_section(
    *,
    username: str,
    section: str,
    folder: Path,
    args: argparse.Namespace,
    auth: AuthConfig,
    archive_db: Optional[Path],
    ffmpeg_exe: Optional[str],
    skip_ids: Optional[set[int]] = None,
    state_cursor: Optional[str] = None,
    on_cursor: Optional[Callable[[Optional[str]], None]] = None,
) -> tuple[int, Optional[str]]:
    """Run gallery-dl for one section; detect restrictions and return (status, next_cursor)."""
    from gallery_dl import config as gdl_config  # type: ignore

    gdl_target = "avatar" if section == "profile" else section
    url = _build_section_url(username, gdl_target)
    kv = _configure_gallery_dl(
        folder=folder,
        section=gdl_target,
        args=args,
        auth=auth,
        archive_db=archive_db,
        ffmpeg_exe=ffmpeg_exe,
        state_cursor=state_cursor,
    )
    job_cls = _make_gallery_dl_job_class()
    job = job_cls(
        url,
        since_dt=getattr(args, "since", None),
        until_dt=getattr(args, "until", None),
        only_videos=bool(getattr(args, "only_videos", False)),
        only_photos=bool(getattr(args, "only_photos", False)),
        skip_ids=skip_ids,
        fast_update=bool(getattr(args, "fast_update", False)),
        max_count=getattr(args, "max_count", None),
        highlights_root=folder / "highlights" if section == "highlights" else None,
        on_cursor=on_cursor if on_cursor is not None else _ACTIVE_CURSOR_CALLBACK.get(),
    )

    with gdl_config.apply(kv), _capture_gallery_dl_logs() as logs:
        status = job.run()

    joined_logs = " ; ".join(logs)
    if logs:
        cat = classify_error_message(joined_logs)
        if cat in ("blocked", "auth_required", "rate_limited"):
            raise ReelVaultError(cat, f"[{section}] {joined_logs}")
        if any("failed to open download archive" in msg.lower() for msg in logs):
            raise ReelVaultError("error", f"[{section}] {joined_logs}")

    if status:
        if status & 8:
            raise ReelVaultError("blocked", f"[{section}] Challenge/block encountered: {joined_logs or 'HTTP challenge'}")
        if status & 16:
            raise ReelVaultError("auth_required", f"[{section}] Authentication/authorization required: {joined_logs or 'login required'}")
        cat = classify_error_message(joined_logs)
        if cat in RESTRICTION_CATEGORIES or cat == "rate_limited":
            raise ReelVaultError(cat, f"[{section}] {joined_logs or f'status={status}'}")
        if status & 128:
            raise ReelVaultError("error", f"[{section}] Filesystem error: {joined_logs or f'status={status}'}")
        raise ReelVaultError("transient", f"[{section}] Download incomplete (status={status}): {joined_logs}")

    next_cursor = job.last_cursor if getattr(job, "stopped_early", False) else None
    return status, next_cursor


def _collect_valid_media_ids_for_section(
    folder: Path,
    section: str,
    *,
    flat_layout: bool = False,
    carousel_slides_out: Optional[dict[int, set[int]]] = None,
    carousel_video_slides_out: Optional[dict[int, set[int]]] = None,
    video_ids_out: Optional[set[int]] = None,
) -> tuple[set[str], bool]:
    """Collect media/post IDs that have non-empty actual media files on disk (ignoring .part/0-byte/metadata)."""
    valid_ids: set[str] = set()
    has_avatar = False
    carousel_slides: dict[int, set[int]] = carousel_slides_out if carousel_slides_out is not None else {}
    carousel_video_slides_by_id: dict[int, set[int]] = (
        carousel_video_slides_out if carousel_video_slides_out is not None else {}
    )
    video_ids: set[int] = video_ids_out if video_ids_out is not None else set()
    carousel_video_slides: dict[str, set[int]] = {}
    thumbnail_video_checks: list[tuple[str, str, int]] = []

    if flat_layout:
        dirs = [folder] if folder.is_dir() else []
    else:
        dirs = [d for d in (folder / SECTION_DIRS[section], folder / section) if d.is_dir()]

    if section == "profile":
        for directory in dirs:
            for entry, st in legacy._iter_files_scandir(directory):
                if entry.name.endswith(TEMP_SUFFIXES):
                    continue
                if entry.suffix.lower() in legacy.IMAGE_EXTENSIONS and st.st_size > 0:
                    has_avatar = True
                    break
            if has_avatar:
                break
        return valid_ids, has_avatar

    for directory in dirs:
        for entry, st in legacy._iter_files_scandir(directory):
            if entry.name.endswith(TEMP_SUFFIXES) or st.st_size <= 0:
                continue
            ext = entry.suffix.lower()
            if ext not in legacy.MEDIA_EXTENSIONS:
                continue

            if not flat_layout:
                try:
                    rel_parts = entry.relative_to(directory).parts
                except ValueError:
                    rel_parts = ()
                if "metadata" in rel_parts:
                    continue
                if "thumbnails" in rel_parts:
                    if section in ("posts", "reposts", "tagged"):
                        m_thumb = legacy.ITEM_FILE_RE.match(entry.name)
                        if m_thumb and m_thumb.group("slide") is not None:
                            try:
                                slide_idx = int(m_thumb.group("slide"))
                                thumbnail_video_checks.append(
                                    (m_thumb.group("date"), m_thumb.group("mediaid"), slide_idx)
                                )
                            except ValueError:
                                pass
                    continue

            if section == "highlights" and entry.name.lower().startswith("cover."):
                continue

            m_file = legacy.ITEM_FILE_RE.match(entry.name)
            if m_file:
                if legacy._is_preview_image(entry, m_file):
                    continue
                if section == "reels" and ext not in legacy.VIDEO_EXTENSIONS:
                    continue
                mid = m_file.group("mediaid")
                valid_ids.add(mid)
                if ext in legacy.VIDEO_EXTENSIONS and mid.isdigit():
                    video_ids.add(int(mid))
                slide_raw = m_file.group("slide")
                if slide_raw is not None and mid.isdigit():
                    try:
                        slide_idx = int(slide_raw)
                        carousel_slides.setdefault(int(mid), set()).add(slide_idx)
                        if ext in legacy.VIDEO_EXTENSIONS:
                            carousel_video_slides_by_id.setdefault(int(mid), set()).add(slide_idx)
                            carousel_video_slides.setdefault(f"{m_file.group('date')}_{mid}", set()).add(slide_idx)
                    except ValueError:
                        pass
            elif entry.parent != directory:
                m_parent = legacy.CAROUSEL_DIR_RE.match(entry.parent.name)
                if m_parent and not entry.stem.lower().endswith("p"):
                    mid = m_parent.group("mediaid")
                    valid_ids.add(mid)
                    stem = entry.stem
                    if stem.isdigit() and mid.isdigit():
                        slide_idx = int(stem)
                        carousel_slides.setdefault(int(mid), set()).add(slide_idx)
                        if ext in legacy.VIDEO_EXTENSIONS:
                            video_ids.add(int(mid))
                            carousel_video_slides_by_id.setdefault(int(mid), set()).add(slide_idx)
                            key = f"{m_parent.group('date')}_{mid}"
                            carousel_video_slides.setdefault(key, set()).add(slide_idx)

    # Check carousel slide video thumbnails against the single-pass video index.
    for date_prefix, mid, slide_idx in thumbnail_video_checks:
        key = f"{date_prefix}_{mid}"
        if slide_idx not in carousel_video_slides.get(key, ()):
            valid_ids.discard(mid)
            if mid.isdigit():
                carousel_slides.get(int(mid), set()).discard(slide_idx)

    # Any carousel with gaps in slide numbers (e.g. 01 and 03 without 02) is incomplete.
    for pid_int, slides in carousel_slides.items():
        if slides and (min(slides) != 1 or max(slides) != len(slides)):
            valid_ids.discard(str(pid_int))

    return valid_ids, has_avatar


def _reconcile_section_resume_state(
    folder: Path,
    section: str,
    archive_db: Optional[Path],
    state: dict[str, Any],
    *,
    flat_layout: bool = False,
    dedupe_reels: bool = False,
    valid_ids_out: Optional[set[str]] = None,
    carousel_slides_out: Optional[dict[int, set[int]]] = None,
    carousel_video_slides_out: Optional[dict[int, set[int]]] = None,
    video_ids_out: Optional[set[int]] = None,
) -> int:
    """Prune stale SQLite archive rows and stale cursors whose media files are missing on disk."""
    gdl_sub = "avatar" if section == "profile" else section
    carousel_slides: dict[int, set[int]] = carousel_slides_out if carousel_slides_out is not None else {}
    carousel_video_slides: dict[int, set[int]] = (
        carousel_video_slides_out if carousel_video_slides_out is not None else {}
    )
    video_ids: set[int] = video_ids_out if video_ids_out is not None else set()
    valid_ids, has_avatar = _collect_valid_media_ids_for_section(
        folder,
        section,
        flat_layout=flat_layout,
        carousel_slides_out=carousel_slides,
        carousel_video_slides_out=carousel_video_slides,
        video_ids_out=video_ids,
    )
    combined_dedupe_ids = set(valid_ids)
    if dedupe_reels and section in ("posts", "reels"):
        other_sec = "posts" if section == "reels" else "reels"
        other_ids, _ = _collect_valid_media_ids_for_section(
            folder,
            other_sec,
            flat_layout=flat_layout,
            video_ids_out=video_ids if section == "reels" else None,
        )
        combined_dedupe_ids.update(other_ids)

    stale_entries: list[str] = []
    section_db_count = 0

    if archive_db is not None and archive_db.is_file():
        import sqlite3

        conn = None
        try:
            conn = sqlite3.connect(archive_db, timeout=60)
            has_table = conn.execute(
                "SELECT 1 FROM sqlite_master WHERE type='table' AND name='archive'"
            ).fetchone()
            if has_table:
                prefix = f"instagram{gdl_sub}_"
                prefix_upper = prefix[:-1] + chr(ord(prefix[-1]) + 1)
                rows = conn.execute(
                    "SELECT entry FROM archive WHERE entry >= ? AND entry < ?",
                    (prefix, prefix_upper),
                ).fetchall()
                if section in ("posts", "reels"):
                    rows.extend(
                        conn.execute(
                            "SELECT entry FROM archive WHERE entry >= 'instagram0' AND entry < 'instagram:'"
                        ).fetchall()
                    )

                entries_by_post: dict[str, list[str]] = {}
                media_slides_in_db: dict[str, set[str]] = {}

                for (entry,) in rows:
                    if not isinstance(entry, str):
                        continue
                    if entry.startswith(prefix):
                        section_db_count += 1
                        if section == "profile":
                            if not has_avatar:
                                stale_entries.append(entry)
                            continue
                        rest = entry[len(prefix):]
                        parts = rest.split("_")
                        if len(parts) >= 2:
                            post_id = parts[0]
                            raw_media = parts[1]
                        else:
                            post_id = ""
                            raw_media = parts[0]
                        media_id = raw_media.rstrip("p")
                        if post_id:
                            entries_by_post.setdefault(post_id, []).append(entry)
                            if not raw_media.endswith("p"):
                                media_slides_in_db.setdefault(post_id, set()).add(media_id)
                        check_set = combined_dedupe_ids if (dedupe_reels and section == "reels") else valid_ids
                        if (post_id and post_id in check_set) or (media_id and media_id in check_set):
                            continue
                        stale_entries.append(entry)
                    elif (
                        section in ("posts", "reels")
                        and entry.startswith("instagram")
                        and len(entry) > 9
                        and entry[9].isdigit()
                    ):
                        section_db_count += 1
                        rest = entry[9:]
                        parts = rest.split("_")
                        if len(parts) >= 2:
                            post_id = parts[0]
                            raw_media = parts[1]
                        else:
                            post_id = ""
                            raw_media = parts[0]
                        media_id = raw_media.rstrip("p")
                        if post_id:
                            entries_by_post.setdefault(post_id, []).append(entry)
                            if not raw_media.endswith("p"):
                                media_slides_in_db.setdefault(post_id, set()).add(media_id)
                        if (post_id and post_id in combined_dedupe_ids) or (media_id and media_id in combined_dedupe_ids):
                            continue
                        stale_entries.append(entry)

                # If a carousel has fewer slides on disk than recorded in SQLite, prune all its DB rows
                # so the missing slides are re-fetched while existing disk slides stay in carousel_slides.
                for post_id, db_media_ids in media_slides_in_db.items():
                    if post_id.isdigit():
                        disk_slides = carousel_slides.get(int(post_id))
                        if disk_slides is not None and len(disk_slides) < len(db_media_ids):
                            valid_ids.discard(post_id)
                            combined_dedupe_ids.discard(post_id)
                            stale_entries.extend(entries_by_post.get(post_id, ()))

                if stale_entries:
                    unique_stale = list(dict.fromkeys(stale_entries))
                    stale_entries = unique_stale
                    conn.executemany(
                        "DELETE FROM archive WHERE entry = ?",
                        [(e,) for e in unique_stale],
                    )
                    conn.commit()
        except sqlite3.DatabaseError as exc:
            raise ReelVaultError("error", f"Resume SQLite archive '{archive_db}' is corrupted or unreadable: {exc}") from None
        finally:
            if conn is not None:
                conn.close()

    if valid_ids_out is not None:
        valid_ids_out.update(combined_dedupe_ids if (dedupe_reels and section == "reels") else valid_ids)

    cursors = state.get("cursors")
    if not isinstance(cursors, dict):
        cursors = {}
        state["cursors"] = cursors
    stale_count = len(stale_entries)
    if stale_count > 0:
        cursors.pop(section, None)
        _save_resume_state(folder, state)
    elif cursors.get(section) and section != "profile" and not valid_ids and section_db_count == 0:
        cursors.pop(section, None)
        _save_resume_state(folder, state)

    return stale_count


def _state_path_for(folder: Path) -> Path:
    return folder.parent / f"{folder.name}.reelvault.state.json"


def _load_resume_state(folder: Path) -> dict[str, Any]:
    path = _state_path_for(folder)
    if path.is_file():
        try:
            data = json.loads(path.read_text(encoding="utf-8"))
            if isinstance(data, dict):
                raw_cursors = data.get("cursors")
                if not isinstance(raw_cursors, dict):
                    data["cursors"] = {}
                else:
                    data["cursors"] = {
                        str(k): v
                        for k, v in raw_cursors.items()
                        if isinstance(k, str) and isinstance(v, str) and v
                    }
                return data
        except Exception:
            pass
    return {}


def _save_resume_state(folder: Path, state: dict[str, Any]) -> None:
    path = _state_path_for(folder)
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp_path: Optional[Path] = None
    try:
        with NamedTemporaryFile("w", dir=path.parent, suffix=".state.tmp", encoding="utf-8", delete=False) as tmp:
            tmp_path = Path(tmp.name)
            json.dump(state, tmp, indent=2, sort_keys=True)
            tmp.write("\n")
            tmp.flush()
        os.replace(tmp_path, path)
    finally:
        if tmp_path is not None:
            tmp_path.unlink(missing_ok=True)


def _clear_resume_state(folder: Path) -> None:
    _state_path_for(folder).unlink(missing_ok=True)


def _run_with_bounded_retries(
    func: Callable[[], Any],
    *,
    retries: int,
    retry_wait: float,
    label: str,
    on_retry: Optional[Callable[[], None]] = None,
) -> Any:
    """Execute func with bounded exponential backoff; never retry restrictions/blocks/auth."""
    bounded_retries = min(max(0, int(retries)), MAX_BOUNDED_RETRIES)
    attempts = 1 + bounded_retries
    for attempt in range(1, attempts + 1):
        try:
            return func()
        except ReelVaultError as err:
            if err.category in RESTRICTION_CATEGORIES or err.category not in RETRYABLE_CATEGORIES:
                raise
            if attempt >= attempts:
                raise
            if on_retry is not None:
                on_retry()
            wait = max(1.0, float(retry_wait) * (2 ** (attempt - 1))) * random.uniform(0.9, 1.1)
            ui = ui_mod.get_ui()
            ui.log_warning(
                f"[{label}] attempt {attempt}/{attempts} failed ({err.category}: {err}); retrying in {wait:.1f}s..."
            )
            time.sleep(wait)


def _archive_profile_hybrid(
    *,
    summary: ProfileSummary,
    loader: Any,
    args: argparse.Namespace,
    auth: AuthConfig,
    sections: list[str],
) -> Path:
    """Download an Instagram profile using gallery-dl (bulk) + Instaloader (IGTV/saved/ZIP)."""
    _ensure_instaloader()
    ui = ui_mod.get_ui()
    flat_layout = bool(getattr(args, "flat", False))
    engine = getattr(args, "engine", "auto")
    mode = "authenticated" if auth.is_authenticated else "public"
    profile = summary.profile_obj
    folder = legacy._resolve_profile_folder(args.output.resolve(), profile, mode, flat_layout=flat_layout)
    if folder.is_symlink() or getattr(folder, "is_junction", lambda: False)():
        raise ReelVaultError("validation", f"Media folder must be a regular directory: {folder}")
    folder.mkdir(parents=True, exist_ok=True)

    resume_enabled = not bool(getattr(args, "no_resume", False))
    archive_db = (folder.parent / f"{folder.name}.reelvault.sqlite3") if resume_enabled else None
    state = _load_resume_state(folder) if resume_enabled else {}
    cursors = state.get("cursors")
    if not isinstance(cursors, dict):
        cursors = {}
        state["cursors"] = cursors

    ffmpeg_exe = get_ffmpeg_exe()
    has_ffmpeg = bool(ffmpeg_exe or shutil.which("ffmpeg"))
    started_at = datetime.now(timezone.utc).isoformat()
    t0 = time.monotonic()
    completed_sections: list[str] = []

    if not ui.rich_enabled and not ui.quiet:
        print(f"Saving @{summary.username} ({summary.userid}) to {folder}", flush=True)
    if ffmpeg_exe:
        ui.verbose_log(f"Video muxer ready: {Path(ffmpeg_exe).name}")
    elif not has_ffmpeg:
        ui.log_warning("ffmpeg not found; using progressive merged video fallback.")

    use_gallery_dl = engine in ("auto", "gallery-dl")
    gdl_sections = [s for s in sections if s in GALLERY_DL_SECTIONS] if use_gallery_dl else []
    il_sections = [s for s in sections if s in INSTALOADER_ONLY_SECTIONS] if use_gallery_dl else list(sections)

    try:
        downloaded_total = 0
        skipped_total = 0
        with ui.download_progress(summary.username, sections) as tracker:
            # 1. gallery-dl bulk sections (profile, posts, reels, stories, highlights, reposts, tagged)
            for sec in gdl_sections:
                tracker.start_section(sec, "gallery-dl")
                reused_ids: set[str] = set()
                sec_carousel_slides: dict[int, set[int]] = {}
                sec_carousel_video_slides: dict[int, set[int]] = {}
                sec_video_ids: set[int] = set()
                if resume_enabled:
                    reconciled = _reconcile_section_resume_state(
                        folder,
                        sec,
                        archive_db,
                        state,
                        flat_layout=flat_layout,
                        dedupe_reels=bool(getattr(args, "dedupe_reels", False)),
                        valid_ids_out=reused_ids,
                        carousel_slides_out=sec_carousel_slides,
                        carousel_video_slides_out=sec_carousel_video_slides,
                        video_ids_out=sec_video_ids,
                    )
                    if reconciled:
                        ui.verbose_log(
                            f"  [{sec}] reconciled {reconciled} stale SQLite entry(s) for missing media; rescanning."
                        )
                elif not flat_layout:
                    reused_ids, _ = _collect_valid_media_ids_for_section(
                        folder,
                        sec,
                        flat_layout=False,
                        carousel_slides_out=sec_carousel_slides,
                        carousel_video_slides_out=sec_carousel_video_slides,
                        video_ids_out=sec_video_ids,
                    )
                    if sec == "reels" and getattr(args, "dedupe_reels", False):
                        post_ids, _ = _collect_valid_media_ids_for_section(
                            folder,
                            "posts",
                            flat_layout=flat_layout,
                            video_ids_out=sec_video_ids,
                        )
                        reused_ids.update(post_ids)

                skip_ids: set[int] = set()
                if not flat_layout or (sec == "reels" and getattr(args, "dedupe_reels", False)):
                    skip_ids.update(int(x) for x in reused_ids if x.isdigit())

                def _record_cursor(cursor_val: Optional[str], section_name: str = sec) -> None:
                    if not resume_enabled:
                        return
                    if cursor_val:
                        if cursors.get(section_name) != cursor_val:
                            cursors[section_name] = cursor_val
                            _save_resume_state(folder, state)
                    elif section_name in cursors:
                        cursors.pop(section_name, None)
                        _save_resume_state(folder, state)

                def _do_sec() -> None:
                    if sec == "profile":
                        if isinstance(summary.gdl_user_meta, dict) and summary.gdl_user_meta:
                            meta_dir = folder / "profile"
                            meta_dir.mkdir(parents=True, exist_ok=True)
                            (meta_dir / f"{summary.username}_info.json").write_text(
                                json.dumps(summary.gdl_user_meta, indent=2, default=str),
                                encoding="utf-8",
                            )
                        else:
                            _run_gallery_dl_info(summary.username, folder, auth)
                    cur_token = _ACTIVE_CURSOR_CALLBACK.set(_record_cursor)
                    slides_token = _ACTIVE_CAROUSEL_SLIDES.set(sec_carousel_slides)
                    vid_slides_token = _ACTIVE_CAROUSEL_VIDEO_SLIDES.set(sec_carousel_video_slides)
                    vid_ids_token = _ACTIVE_VIDEO_MEDIA_IDS.set(sec_video_ids)
                    out_token = ui_mod.ACTIVE_GDL_ADAPTER.set(tracker.make_gdl_output(sec))
                    try:
                        _, next_cursor = _run_gallery_dl_section(
                            username=summary.username,
                            section=sec,
                            folder=folder,
                            args=args,
                            auth=auth,
                            archive_db=archive_db,
                            ffmpeg_exe=ffmpeg_exe,
                            skip_ids=skip_ids,
                            state_cursor=cursors.get(sec),
                        )
                    finally:
                        ui_mod.ACTIVE_GDL_ADAPTER.reset(out_token)
                        _ACTIVE_VIDEO_MEDIA_IDS.reset(vid_ids_token)
                        _ACTIVE_CAROUSEL_VIDEO_SLIDES.reset(vid_slides_token)
                        _ACTIVE_CAROUSEL_SLIDES.reset(slides_token)
                        _ACTIVE_CURSOR_CALLBACK.reset(cur_token)
                    if resume_enabled:
                        if next_cursor:
                            cursors[sec] = next_cursor
                        else:
                            cursors.pop(sec, None)
                        _save_resume_state(folder, state)

                try:
                    _run_with_bounded_retries(
                        _do_sec,
                        retries=getattr(args, "retries", 2),
                        retry_wait=getattr(args, "retry_wait", 30.0),
                        label=f"{summary.username}:{sec}",
                    )
                except ReelVaultError as sec_err:
                    if sec_err.category == "not_found" and sec in ("stories", "highlights", "reposts") and len(sections) > 1:
                        ui.verbose_log(f"  [{sec}] unavailable or empty on this profile; skipping.")
                        tracker.finish_section(sec)
                        continue
                    if resume_enabled and cursors.get(sec):
                        _save_resume_state(folder, state)
                    raise
                completed_sections.append(sec)
                tracker.finish_section(sec)

            # 2. Instaloader sections (full legacy fallback or igtv/saved)
            if il_sections:
                _ensure_instaloader()
                il_args = argparse.Namespace(
                    login=auth.username,
                    output=args.output,
                    include=il_sections,
                    exclude=None,
                    since=getattr(args, "since", None),
                    until=getattr(args, "until", None),
                    max_count=getattr(args, "max_count", None),
                    only_videos=bool(getattr(args, "only_videos", False)),
                    only_photos=bool(getattr(args, "only_photos", False)),
                    allow_private=bool(getattr(args, "allow_private", False)),
                    fast_update=bool(getattr(args, "fast_update", False)),
                    resume=resume_enabled,
                    dedupe_reels=bool(getattr(args, "dedupe_reels", False)),
                    comments=bool(getattr(args, "comments", False)),
                    geotags=bool(getattr(args, "geotags", False)),
                    no_thumbnails=bool(getattr(args, "no_thumbnails", False)),
                    no_zip=True,
                    flat=flat_layout,
                    manifest=False,
                    dry_run=False,
                )
                base = str(folder).replace("{", "{{").replace("}", "}}")
                loader.dirname_pattern = base + "/{target}"
                since_dt = getattr(args, "since", None)
                takewhile_fn = (lambda post, cutoff=since_dt: post.date_utc >= cutoff) if since_dt is not None else None

                def il_loop_opts(section_name: str, extra_skip: Optional[set[int]] = None) -> dict[str, Any]:
                    opts: dict[str, Any] = {}
                    if il_args.fast_update:
                        opts["fast_update"] = True
                    if il_args.max_count is not None:
                        opts["max_count"] = il_args.max_count
                    if takewhile_fn is not None:
                        opts["takewhile"] = takewhile_fn
                    skip_ids_il = set(extra_skip or ())
                    if not flat_layout:
                        skip_ids_il.update(legacy.collect_existing_media_ids(folder / SECTION_DIRS[section_name]))
                    flt = legacy._build_post_filter(il_args, skip_ids=skip_ids_il or None)
                    if flt is not None:
                        opts["post_filter"] = flt
                    return opts

                for sec in il_sections:
                    tracker.start_section(sec, "instaloader")
                    try:
                        if sec == "profile":
                            loader.dirname_pattern = base + "/profile"
                            loader.download_profiles({profile}, posts=False, raise_errors=True)
                            loader.dirname_pattern = base + "/{target}"
                        elif sec == "posts":
                            kw = {"owner_profile": profile, "total_count": profile.mediacount}
                            kw.update(il_loop_opts("posts"))
                            loader.posts_download_loop(profile.get_posts(), "posts", **kw)
                        elif sec == "reels":
                            extra = (
                                legacy.collect_existing_media_ids(folder / "posts", folder / SECTION_DIRS["posts"])
                                if il_args.dedupe_reels
                                else None
                            )
                            kw = {"owner_profile": profile}
                            kw.update(il_loop_opts("reels", extra_skip=extra))
                            loader.posts_download_loop(profile.get_reels(), "reels", **kw)
                        elif sec == "stories":
                            loader.download_stories([profile], filename_target="stories")
                        elif sec == "highlights":
                            existing_hl = legacy.collect_existing_media_ids(folder / SECTION_DIRS["highlights"]) if not flat_layout else set()
                            for hl in loader.get_highlights(profile):
                                hl_target = Path("highlights") / str(hl.unique_id)
                                hl_dir = folder / hl_target
                                hl_dir.mkdir(parents=True, exist_ok=True)
                                (hl_dir / "title.txt").write_text(hl.title, encoding="utf-8")
                                with loader.context.error_catcher(f"Highlight {hl.unique_id} cover"):
                                    loader.download_highlight_cover(hl, hl_target)
                                for item in hl.get_items():
                                    if item.mediaid in existing_hl:
                                        continue
                                    with loader.context.error_catcher(f"Highlight {hl.unique_id} item {item.mediaid}"):
                                        loader.download_storyitem(item, hl_target)
                        elif sec == "tagged":
                            tkw: dict[str, Any] = {"target": "tagged"}
                            if il_args.fast_update:
                                tkw["fast_update"] = True
                            skip_ids_tag = legacy.collect_existing_media_ids(folder / SECTION_DIRS["tagged"]) if not flat_layout else None
                            flt = legacy._build_post_filter(il_args, skip_ids=skip_ids_tag or None)
                            if flt is not None:
                                tkw["post_filter"] = flt
                            loader.download_tagged(profile, **tkw)
                        elif sec == "igtv" and (summary.igtv_count or getattr(args, "include", None) is not None):
                            kw = {"owner_profile": profile}
                            kw.update(il_loop_opts("igtv"))
                            loader.posts_download_loop(profile.get_igtv_posts(), "igtv", **kw)
                        elif sec == "saved":
                            if not summary.is_own_account:
                                raise ReelVaultError("auth_required", "Saved posts can only be downloaded for the logged-in account.")
                            kw = {"owner_profile": profile}
                            kw.update(il_loop_opts("saved"))
                            loader.posts_download_loop(profile.get_saved_posts(), "saved", **kw)
                    except (AbortDownloadException, InstaloaderException) as exc:
                        raise classify_instaloader_exception(exc, getattr(loader.context, "error_log", None)) from None
                    completed_sections.append(sec)
                    tracker.finish_section(sec)

                if getattr(loader.context, "has_stored_errors", False):
                    raise ReelVaultError(
                        "transient",
                        f"Download reported errors. Partial files retained in {folder}. Rerun to resume.",
                    )

            downloaded_total = tracker.downloaded
            skipped_total = tracker.skipped

        if not flat_layout:
            _, stats = _organize_archive_with_stats(folder, profile_obj=profile, profile_summary=summary)
        else:
            stats = legacy.summarize_folder(folder)

        if resume_enabled:
            _clear_resume_state(folder)

        if getattr(args, "no_zip", False):
            destination = folder
        else:
            with ui.zip_progress(f"@{summary.username}.zip") as zip_cb:
                destination = write_archive(folder, progress_cb=zip_cb)

        elapsed = time.monotonic() - t0
        manifest_path: Optional[Path] = None
        if getattr(args, "manifest", False):
            manifest_path = legacy.write_manifest(folder, {
                "schema_version": 2,
                "tool": "reelvault",
                "engine": engine,
                "kind": "profile",
                "username": summary.username,
                "userid": summary.userid,
                "mode": mode,
                "started_at": started_at,
                "finished_at": datetime.now(timezone.utc).isoformat(),
                "complete": True,
                "sections_requested": sections,
                "sections_completed": completed_sections,
                "stats": stats,
                "output": str(destination),
            })

        ui.render_completion_summary(
            username=summary.username,
            stats=stats,
            elapsed=elapsed,
            destination=destination,
            no_zip=bool(getattr(args, "no_zip", False)),
            downloaded=downloaded_total,
            skipped=skipped_total,
            manifest_path=manifest_path,
            plain_size_str=legacy.format_bytes(stats["total_bytes"]),
        )
        return destination
    except BaseException as error:
        if resume_enabled and state.get("cursors"):
            _save_resume_state(folder, state)
        if not flat_layout and folder.is_dir():
            _, err_stats = _organize_archive_with_stats(folder, profile_obj=profile, profile_summary=summary)
        else:
            err_stats = legacy.summarize_folder(folder) if folder.is_dir() else {"total_files": 0, "total_media": 0, "total_bytes": 0, "sections": {}}
        if getattr(args, "manifest", False):
            legacy.write_manifest(folder, {
                "schema_version": 2,
                "tool": "reelvault",
                "engine": engine,
                "kind": "profile",
                "username": summary.username,
                "userid": summary.userid,
                "mode": mode,
                "started_at": started_at,
                "finished_at": datetime.now(timezone.utc).isoformat(),
                "complete": False,
                "sections_requested": sections,
                "sections_completed": completed_sections,
                "stats": err_stats,
                "error": "KeyboardInterrupt" if isinstance(error, KeyboardInterrupt) else str(error),
            })
        raise


def _make_lookup_loader(args: argparse.Namespace) -> Any:
    """Create a configured ArchiveLoader instance for profile/media lookup and Instaloader tasks."""
    loader_args = argparse.Namespace(
        delay=getattr(args, "delay", 0.0),
        resume=not bool(getattr(args, "no_resume", False)),
        comments=bool(getattr(args, "comments", False)),
        geotags=bool(getattr(args, "geotags", False)),
        no_thumbnails=bool(getattr(args, "no_thumbnails", False)),
    )
    loader = legacy._make_loader(loader_args)
    loader._reelvault_delay = float(getattr(args, "delay", 0.0) or 0.0)
    loader._reelvault_engine = getattr(args, "engine", "auto")
    loader._reelvault_full_preview = bool(getattr(args, "full_preview", False))
    loader._reelvault_progress_cb = lambda msg: ui_mod.get_ui().verbose_log(f"  {msg}") if ui_mod.get_ui().rich_enabled else (None if ui_mod.get_ui().quiet else print(f"  {msg}", flush=True))

    ui = ui_mod.get_ui()
    if ui.rich_enabled or ui.quiet:
        ctx = getattr(loader, "context", None)
        if ctx is not None:
            ctx.quiet = True
            if hasattr(ctx, "error") and callable(ctx.error):
                def _quiet_error(msg: Any, repeat_at_end: bool = True) -> None:
                    text = str(msg)
                    if repeat_at_end and hasattr(ctx, "error_log") and isinstance(ctx.error_log, list):
                        ctx.error_log.append(text)
                    ui_mod.get_ui().log_error(text)
                ctx.error = _quiet_error
    return loader


def _prompt_target_interactive() -> Any:
    """Prompt first for Instagram URL, @handle, or numeric ID and validate with legacy parser."""
    max_attempts = 3 if sys.stdin.isatty() else 1
    for attempt in range(max_attempts):
        raw = input("Instagram URL, @handle, or numeric ID: ").strip()
        if not raw:
            print("Please enter an Instagram profile URL, post/Reel link, @handle, or numeric ID.", file=sys.stderr)
            if attempt + 1 >= max_attempts:
                raise argparse.ArgumentTypeError("Target cannot be empty.")
            continue
        try:
            return legacy.parse_target(raw)
        except argparse.ArgumentTypeError as err:
            print(f"Invalid target: {err}", file=sys.stderr)
            if attempt + 1 >= max_attempts:
                raise
    raise argparse.ArgumentTypeError("Invalid Instagram target.")


def _prompt_destination_interactive(default: Path = DEFAULT_OUTPUT_DIR) -> Path:
    """Prompt for destination folder after profile lookup, with validation."""
    max_attempts = 3 if sys.stdin.isatty() else 1
    for attempt in range(max_attempts):
        raw = input(f"Destination folder [{default}]: ")
        try:
            return validate_destination(raw, default=default)
        except ReelVaultError as err:
            print(f"Invalid destination: {err}", file=sys.stderr)
            if attempt + 1 >= max_attempts:
                raise
    raise ReelVaultError("validation", "Invalid destination path.")


def run_audit(output_dir: Path, clean_temp: bool = False) -> int:
    """Run archive audit, scoping .part/.ytdl cleanup strictly to recognized archive folders."""
    ui = ui_mod.get_ui()
    root = Path(output_dir).expanduser().resolve()
    if not root.is_dir():
        ui.log_error(f"Archive directory not found: {root}")
        return 1
    folders = legacy._find_archive_folders(root)
    if not folders:
        ui.info(f"No Instagram archive folders found in {root}.")
        return 0

    cleaned_parts = 0
    cleaned_temp = 0
    reports: list[dict[str, Any]] = []
    with ui.local_task_progress("Auditing archives", len(folders)) as advance:
        for folder in folders:
            if clean_temp:
                for leftover, _ in legacy._iter_files_scandir(folder):
                    if leftover.name.endswith((".part", ".ytdl")) and not leftover.is_symlink():
                        leftover.unlink(missing_ok=True)
                        cleaned_parts += 1
            report = legacy.audit_archive_folder(folder)
            if clean_temp and report["temp_files"]:
                for rel in report["temp_files"]:
                    cand = folder / rel
                    if not cand.is_symlink():
                        cand.unlink(missing_ok=True)
                        cleaned_temp += 1
                report["temp_files"] = []
            reports.append(report)
            advance(folder.name)

    ui.render_audit_table(
        reports,
        format_bytes_fn=legacy.format_bytes,
        cleaned_temp=cleaned_temp,
        cleaned_parts=cleaned_parts,
    )
    unhealthy = sum(1 for r in reports if not r["healthy"])
    return 1 if unhealthy else 0


def run_organize(output_dir: Path) -> int:
    ui = ui_mod.get_ui()
    root = Path(output_dir).expanduser().resolve()
    if not root.is_dir():
        ui.log_error(f"Archive directory not found: {root}")
        return 1
    folders = legacy._find_archive_folders(root)
    if not folders:
        ui.info(f"No Instagram archive folders found in {root}.")
        return 0
    rows: list[tuple[str, dict[str, Any]]] = []
    with ui.local_task_progress("Organizing archives", len(folders)) as advance:
        for folder in folders:
            _, stats = _organize_archive_with_stats(folder)
            rows.append((folder.name, stats))
            advance(folder.name)
    ui.render_organize_table(rows, format_bytes_fn=legacy.format_bytes)
    return 0


def run_doctor(args: argparse.Namespace, ui: ui_mod.ReelVaultUI) -> int:
    """Run local zero-network self-checks without leaking secrets."""
    import importlib
    import importlib.metadata
    import importlib.util

    checks: list[ui_mod.DoctorCheck] = []

    # 1. ReelVault version & path
    checks.append(ui_mod.DoctorCheck(
        "ReelVault",
        "OK",
        f"v{get_version()} ({Path(__file__).resolve()})",
    ))

    # 2. Python version >= 3.11
    py_ok = sys.version_info >= (3, 11)
    checks.append(ui_mod.DoctorCheck(
        "Python",
        "OK" if py_ok else "FAIL",
        f"{platform.python_version()} ({sys.platform}, {platform.machine() or 'unknown'})",
        "" if py_ok else "Upgrade to Python 3.11 or newer.",
    ))

    # 3. Terminal UI / Rich
    rich_mod = ui_mod._import_rich()
    if rich_mod is None:
        checks.append(ui_mod.DoctorCheck(
            "Terminal UI",
            "WARN",
            "rich not installed (plain text fallback)",
            'Install rich>=13.7.0: pip install "rich>=13.7.0"',
        ))
    else:
        try:
            rich_ver = importlib.metadata.version("rich")
        except Exception:
            rich_ver = "installed"
        if ui.rich_enabled:
            ui_mode = f"rich {rich_ver}, TTY, {'no-color' if ui.no_color else 'color'}"
            ui_status = "OK"
        else:
            reason = "--quiet" if ui.quiet else ("non-TTY" if not ui_mod.is_tty() else "plain")
            ui_mode = f"rich {rich_ver} ({reason} -> plain text active)"
            ui_status = "INFO"
        checks.append(ui_mod.DoctorCheck("Terminal UI", ui_status, ui_mode))

    # 4. FFmpeg (DASH muxer)
    bundled_ff = get_ffmpeg_exe()
    sys_ff = shutil.which("ffmpeg")
    if bundled_ff:
        checks.append(ui_mod.DoctorCheck("FFmpeg (muxer)", "OK", f"bundled imageio-ffmpeg ({Path(bundled_ff).name})"))
    elif sys_ff:
        checks.append(ui_mod.DoctorCheck("FFmpeg (muxer)", "OK", f"system PATH ({sys_ff})"))
    else:
        checks.append(ui_mod.DoctorCheck(
            "FFmpeg (muxer)",
            "WARN",
            "not found (progressive merged video fallback only)",
            "Install imageio-ffmpeg or add ffmpeg to PATH for best DASH video+audio.",
        ))

    # 5-7. Core extractor libraries
    for mod_name, pkg_name, ver_attr in (
        ("gallery_dl", "gallery-dl", "__version__"),
        ("yt_dlp", "yt-dlp", "version.__version__"),
        ("instaloader", "instaloader", "__version__"),
    ):
        try:
            mod = importlib.import_module(mod_name)
            ver: Any = mod
            for part in ver_attr.split("."):
                ver = getattr(ver, part)
            checks.append(ui_mod.DoctorCheck(pkg_name, "OK", str(ver)))
        except Exception as exc:
            checks.append(ui_mod.DoctorCheck(
                pkg_name,
                "FAIL",
                f"unavailable ({exc})",
                f"Reinstall dependencies: pip install {pkg_name}",
            ))

    # 8. Optional browser-cookie3
    bc3_spec = importlib.util.find_spec("browser_cookie3")
    if bc3_spec is not None:
        try:
            bc3_ver = importlib.metadata.version("browser-cookie3")
        except Exception:
            bc3_ver = "installed"
        checks.append(ui_mod.DoctorCheck("browser-cookie3", "OK", f"{bc3_ver} (Chrome/Edge/Brave ready)"))
    else:
        checks.append(ui_mod.DoctorCheck(
            "browser-cookie3",
            "INFO",
            "not installed (optional; Firefox SQLite & --cookies-file work out of the box)",
            'Optional Chromium cookies: pip install "reelvault[browser-cookies]"',
        ))

    # 9. Auth / Cookies (strictly zero secret values printed!)
    try:
        auth = resolve_auth(args)
        if auth.cookies_dict is not None:
            has_session = "sessionid" in auth.cookies_dict
            detail = f"{auth.source_label} (instagram.com cookies loaded, sessionid={'present' if has_session else 'missing'})"
            checks.append(ui_mod.DoctorCheck(
                "Auth / Cookies",
                "OK" if has_session else "WARN",
                detail,
                "" if has_session else "Export fresh Instagram cookies while logged in.",
            ))
        elif auth.username:
            checks.append(ui_mod.DoctorCheck("Auth / Cookies", "OK", auth.source_label))
        else:
            checks.append(ui_mod.DoctorCheck(
                "Auth / Cookies",
                "INFO",
                "public mode (no cookies configured)",
                "Pass --cookies-file, --cookies-from-browser firefox, or set REELVAULT_COOKIES_FILE for stories/highlights.",
            ))
    except ReelVaultError as auth_err:
        checks.append(ui_mod.DoctorCheck(
            "Auth / Cookies",
            "WARN",
            str(auth_err),
            "Verify --cookies-file path or browser login status.",
        ))

    # 10. Cache & Output paths writability (never leaks temp files)
    cache_target = _get_gdl_cache_file()
    temp_ok = False
    try:
        probe_dir = Path(gettempdir())
        with NamedTemporaryFile(dir=probe_dir, prefix=".reelvault_doc_", delete=True) as _:
            temp_ok = True
    except OSError:
        temp_ok = False

    out_target = Path(args.output or DEFAULT_OUTPUT_DIR).expanduser().resolve(strict=False)
    out_probe = out_target if out_target.exists() else out_target.parent
    while out_probe and not out_probe.exists() and out_probe.parent != out_probe:
        out_probe = out_probe.parent
    out_ok = False
    if out_probe.exists() and out_probe.is_dir():
        try:
            with NamedTemporaryFile(dir=out_probe, prefix=".reelvault_doc_", delete=True) as _:
                out_ok = True
        except OSError:
            out_ok = False

    if temp_ok and out_ok:
        checks.append(ui_mod.DoctorCheck("Paths & Cache", "OK", f"cache={cache_target}, temp=writable, output_root=writable"))
    elif temp_ok:
        checks.append(ui_mod.DoctorCheck(
            "Paths & Cache",
            "WARN",
            f"cache={cache_target}, temp=writable, output_root={out_target} not writable",
            "Pass --output to a writable directory.",
        ))
    else:
        checks.append(ui_mod.DoctorCheck("Paths & Cache", "FAIL", f"temp directory not writable (cache={cache_target})"))

    ui.render_doctor_report(checks)
    return 1 if any(c.status == "FAIL" for c in checks) else 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        prog="reelvault",
        description=(
            "ReelVault: Archive Instagram profiles, Reels, posts, active stories, highlights, "
            "and reposts into an organized per-profile layout."
        ),
        epilog=(
            "Subcommands:\n"
            "  reelvault legacy [args...]   Run the original instagram_archive CLI directly.\n"
            "  reelvault                    Interactive guided prompt (target lookup first, then destination)."
        ),
        formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    parser.add_argument(
        "targets",
        nargs="*",
        type=legacy.parse_target,
        help="One or more Instagram URLs, @handles, numeric profile IDs, or post/Reel/TV links",
    )
    parser.add_argument("--from-file", type=Path, help="Text file with one target per line (# comments ignored)")
    parser.add_argument("--output", type=Path, help=f"Destination folder (default: {DEFAULT_OUTPUT_DIR})")
    parser.add_argument(
        "--engine",
        choices=("auto", "gallery-dl", "instaloader"),
        default="auto",
        help="Download engine for bulk sections (default: auto = gallery-dl bulk + Instaloader fallback/ZIP)",
    )
    parser.add_argument("--login", type=legacy.parse_handle, help="Instagram username for Instaloader session login")
    parser.add_argument("--sessionfile", type=Path, help="Path to an Instaloader session file")
    parser.add_argument("--save-session", action="store_true", help="Save a new login/cookie session to disk")
    parser.add_argument("--cookies-file", type=Path, help="Netscape cookies.txt exported from your browser")
    parser.add_argument(
        "--cookies-from-browser",
        choices=legacy.SUPPORTED_BROWSERS,
        help="Import Instagram login cookies from a local browser",
    )
    parser.add_argument(
        "--no-cookies",
        action="store_true",
        help="Disable automatic use of local Instagram cookies file (run public-only)",
    )
    parser.add_argument(
        "--include",
        type=parse_sections,
        help=f"Comma-separated sections ({', '.join(ALL_SECTIONS)}, all; tagged excluded by default)",
    )
    parser.add_argument(
        "--exclude",
        type=parse_sections,
        help=f"Comma-separated sections to skip ({', '.join(ALL_SECTIONS)})",
    )
    parser.add_argument("--since", type=legacy.parse_since, help="Only download items on/after UTC date (YYYY-MM-DD)")
    parser.add_argument("--until", type=legacy.parse_until, help="Only download items on/before UTC date (YYYY-MM-DD)")
    parser.add_argument("--max-count", type=int, help="Maximum items to download per section")
    media_group = parser.add_mutually_exclusive_group()
    media_group.add_argument("--only-videos", action="store_true", help="Only download video posts/Reels")
    media_group.add_argument("--only-photos", action="store_true", help="Only download photo posts")
    parser.add_argument("--allow-private", action="store_true", help="Allow archiving authorized private profiles")
    parser.add_argument("--fast-update", action="store_true", help="Stop scanning once already-archived items are reached")
    parser.add_argument("--no-resume", action="store_true", help="Disable SQLite/cursor resume tracking")
    parser.add_argument("--dedupe-reels", action="store_true", help="Skip downloading Reels already archived in posts")
    parser.add_argument("--comments", action="store_true", help="Download post comments (Instaloader sections)")
    parser.add_argument("--geotags", action="store_true", help="Download post location geotags (Instaloader sections)")
    parser.add_argument("--no-thumbnails", action="store_true", help="Skip video cover thumbnails")
    parser.add_argument("--no-metadata", action="store_true", help="Skip per-item JSON metadata sidecars")
    parser.add_argument("--no-zip", action="store_true", help="Keep folder output without creating a .zip archive")
    parser.add_argument("--flat", action="store_true", help="Keep flat uncategorized layout instead of numbered sections")
    parser.add_argument("--manifest", action="store_true", help="Write a sibling .manifest.json summary file")
    parser.add_argument("--dry-run", action="store_true", help="Lookup target, display counts and plan without downloading")
    parser.add_argument(
        "--full-preview",
        action="store_true",
        help="Run a full paginated scan during profile preview instead of stopping at the quick-preview limit",
    )
    parser.add_argument("--audit", action="store_true", help="Audit existing archives in --output for completeness")
    parser.add_argument("--clean-temp", action="store_true", help="With --audit, remove leftover .temp and .part files")
    parser.add_argument("--organize", action="store_true", help="Organize existing archive folders in --output")
    parser.add_argument("-V", "--version", action="version", version=f"%(prog)s {get_version()}")
    parser.add_argument(
        "--doctor",
        action="store_true",
        help="Run local diagnostics (Python, FFmpeg, extractors, UI, cookies, paths) without network calls",
    )
    verbosity_group = parser.add_mutually_exclusive_group()
    verbosity_group.add_argument("-q", "--quiet", action="store_true", help="Minimize terminal output (errors only)")
    verbosity_group.add_argument("-v", "--verbose", action="store_true", help="Show per-file logs, muxer details, and reconciliation info")
    parser.add_argument("--no-color", action="store_true", help="Disable ANSI colors and Rich styling")
    parser.add_argument(
        "--retries",
        type=int,
        default=2,
        help=f"Bounded retries for transient/429 errors (0..{MAX_BOUNDED_RETRIES}, default: 2)",
    )
    parser.add_argument("--retry-wait", type=float, default=30.0, help="Base backoff seconds between retries (default: 30)")
    parser.add_argument("--delay", type=float, default=0.0, help="Minimum delay in seconds between API queries")
    return parser


def main(argv: Optional[list[str]] = None) -> int:
    raw_argv = list(sys.argv[1:] if argv is None else argv)

    # Retain legacy instagram_archive CLI cleanly via `reelvault legacy ...`.
    if raw_argv and raw_argv[0] == "legacy":
        return legacy.main(raw_argv[1:])

    parser = build_parser()
    args = parser.parse_args(raw_argv)
    ui = ui_mod.ReelVaultUI(
        quiet=bool(getattr(args, "quiet", False)),
        verbose=bool(getattr(args, "verbose", False)),
        no_color=bool(getattr(args, "no_color", False)),
    )
    ui_token = ui_mod.ACTIVE_UI.set(ui)

    try:
        if args.max_count is not None and args.max_count <= 0:
            parser.error("--max-count must be positive.")
        if args.since and args.until and args.since > args.until:
            parser.error("--since must be on or before --until.")
        if args.retries < 0:
            parser.error("--retries must be 0 or greater.")
        if args.retry_wait < 0 or args.delay < 0:
            parser.error("--retry-wait and --delay must be 0 or greater.")

        if args.doctor:
            return run_doctor(args, ui)
        if args.organize:
            dest = validate_destination(str(args.output or DEFAULT_OUTPUT_DIR), default=DEFAULT_OUTPUT_DIR)
            return run_organize(dest)
        if args.audit:
            dest = validate_destination(str(args.output or DEFAULT_OUTPUT_DIR), default=DEFAULT_OUTPUT_DIR)
            return run_audit(dest, clean_temp=args.clean_temp)

        auth = resolve_auth(args)
        targets = list(args.targets)
        if args.from_file is not None:
            targets.extend(legacy.load_targets_from_file(args.from_file))

        interactive_mode = not targets
        if interactive_mode:
            ui.print_banner(get_version(), auth.source_label, auth.is_authenticated)
            targets.append(_prompt_target_interactive())

        if any(isinstance(t, int) for t in targets) and not auth.is_authenticated:
            raise ReelVaultError(
                "auth_required",
                "Numeric profile ID lookup requires authentication (--cookies-file, --cookies-from-browser, or --login).",
            )

        if not interactive_mode:
            args.output = validate_destination(str(args.output) if args.output is not None else "", default=DEFAULT_OUTPUT_DIR)

        with _make_lookup_loader(args) as loader:
            auth = _apply_auth_to_loader(loader, auth)
            skip_inventory = (not interactive_mode) and (not args.dry_run) and (not getattr(args, "full_preview", False))
            if skip_inventory:
                loader._reelvault_skip_inventory = True

            # Single-target interactive or dry-run flow: perform lookup & display summary BEFORE destination prompt.
            results: list[tuple[str, Optional[Path]]] = []
            failures: list[tuple[str, str]] = []

            for index, target in enumerate(targets, start=1):
                label = target.shortcode if isinstance(target, legacy.MediaTarget) else str(target)
                if len(targets) > 1:
                    ui.render_batch_header(index, len(targets), label)

                try:
                    if isinstance(target, legacy.MediaTarget):
                        with ui.status_spinner(f"Looking up {label}{ui.symbols.ellipsis}"):
                            media_summary = _run_with_bounded_retries(
                                lambda t=target: lookup_media_with_loader(loader, t),
                                retries=args.retries,
                                retry_wait=args.retry_wait,
                                label=label,
                                on_retry=lambda: legacy._clear_stored_errors(loader),
                            )
                        ui.render_media_summary(media_summary)
                        if args.dry_run:
                            if not ui.quiet:
                                ui.info("[DRY RUN] Single media lookup complete; no files downloaded.")
                            continue
                        if interactive_mode and args.output is None:
                            args.output = _prompt_destination_interactive()
                        legacy_args = argparse.Namespace(
                            login=auth.username,
                            output=args.output,
                            no_zip=bool(args.no_zip),
                            flat=bool(args.flat),
                            manifest=bool(args.manifest),
                            dry_run=False,
                        )
                        dest = _run_with_bounded_retries(
                            lambda t=target, la=legacy_args, po=media_summary.post_obj: legacy._archive_single_media(loader, t, la, post_obj=po),
                            retries=args.retries,
                            retry_wait=args.retry_wait,
                            label=label,
                            on_retry=lambda: legacy._clear_stored_errors(loader),
                        )
                        results.append((label, dest))
                        continue

                    with ui.status_spinner(f"Inspecting @{label.lstrip('@')}{ui.symbols.ellipsis}") as spin:
                        prev_cb = getattr(loader, "_reelvault_progress_cb", None)
                        loader._reelvault_progress_cb = spin
                        try:
                            summary = _run_with_bounded_retries(
                                lambda t=target: lookup_profile_with_loader(loader, t, auth),
                                retries=args.retries,
                                retry_wait=args.retry_wait,
                                label=label,
                                on_retry=lambda: legacy._clear_stored_errors(loader),
                            )
                        finally:
                            loader._reelvault_progress_cb = prev_cb

                    sections = resolve_sections(
                        args,
                        is_auth=auth.is_authenticated,
                        is_own_account=summary.is_own_account,
                    )
                    if not skip_inventory or args.verbose:
                        ui.render_profile_summary(summary, sections, format_profile_summary)

                    if summary.is_private and not (auth.is_authenticated and args.allow_private):
                        raise ReelVaultError(
                            "private",
                            f"@{summary.username} is private. Use authenticated access with --allow-private if you follow this account.",
                        )
                    if summary.is_private and not summary.is_accessible:
                        raise ReelVaultError(
                            "private",
                            f"@{summary.username} is private and not accessible by the authenticated session.",
                        )

                    if (
                        interactive_mode
                        and sys.stdin.isatty()
                        and not args.dry_run
                        and not getattr(args, "full_preview", False)
                        and summary.is_accessible
                        and summary.is_preview_partial
                    ):
                        choice = input(
                            "Preview stopped at quick-scan limit (more pages exist). "
                            "Run full paginated scan for exact counts before choosing destination? [y/N]: "
                        ).strip().lower()
                        if choice in ("y", "yes"):
                            with ui.status_spinner(f"Running full scan for @{summary.username}{ui.symbols.ellipsis}") as spin:
                                summary = _run_with_bounded_retries(
                                    lambda s=summary, cb=spin: rescan_profile_counts_full(
                                        s,
                                        auth,
                                        delay=float(getattr(args, "delay", 0.0) or 0.0),
                                        engine=getattr(args, "engine", "auto"),
                                        progress_cb=cb,
                                    ),
                                    retries=args.retries,
                                    retry_wait=args.retry_wait,
                                    label=label,
                                    on_retry=lambda: legacy._clear_stored_errors(loader),
                                )
                            ui.render_profile_summary(summary, sections, format_profile_summary)

                    if args.dry_run:
                        dest_preview = args.output if args.output is not None else DEFAULT_OUTPUT_DIR.resolve()
                        if not ui.quiet:
                            ui.info(f"[DRY RUN] Target verified; destination would be {dest_preview / summary.username}")
                        continue

                    if interactive_mode and args.output is None:
                        args.output = _prompt_destination_interactive()

                    dest = _archive_profile_hybrid(
                        summary=summary,
                        loader=loader,
                        args=args,
                        auth=auth,
                        sections=sections,
                    )
                    results.append((f"@{summary.username}", dest))
                    if dest is not None and not ui.rich_enabled and not ui.quiet:
                        print(f"Saved: {dest}", flush=True)

                except ReelVaultError as err:
                    if len(targets) == 1:
                        raise
                    failures.append((label, f"{err.category}: {err}"))
                    ui.log_error(f"Failed [{label}] ({err.category}): {err}")
                    legacy._clear_stored_errors(loader)
                except Exception as err:
                    is_known = isinstance(err, (OSError, ValueError, KeyError)) or (
                        _INSTALOADER_LOADED and isinstance(err, (AbortDownloadException, InstaloaderException))
                    )
                    if not is_known:
                        raise
                    if len(targets) == 1:
                        raise
                    failures.append((label, str(err)))
                    ui.log_error(f"Failed [{label}]: {err}")
                    legacy._clear_stored_errors(loader)

            if failures:
                summary_msg = "; ".join(f"{lbl}: {msg}" for lbl, msg in failures)
                raise ReelVaultError("error", f"{len(failures)}/{len(targets)} target(s) failed ({summary_msg})")

        if args.dry_run:
            return 0
        if len(results) > 1:
            if not ui.quiet:
                ui.info(f"Archived {len(results)} target(s).")
        elif len(results) == 1 and results[0][1] is not None and not ui.rich_enabled and not ui.quiet:
            dest_path = results[0][1]
            label_out = "Folder saved" if getattr(args, "no_zip", False) else "ZIP saved"
            print(f"{label_out}: {dest_path}")
        return 0

    except argparse.ArgumentTypeError as err:
        parser.error(str(err))
    except ReelVaultError as err:
        ui.render_error(err.category, str(err))
        return 2 if err.category == "validation" else 1
    except EOFError:
        ui.log_error("Input ended before all prompts were answered.")
        return 2
    except KeyboardInterrupt:
        ui.render_interrupt("Interrupted. Partial files and resume state preserved; rerun to resume.")
        return 130
    except Exception as err:
        is_known = isinstance(err, (OSError, ValueError, KeyError)) or (
            _INSTALOADER_LOADED and isinstance(err, (AbortDownloadException, InstaloaderException))
        )
        if not is_known:
            raise
        ui.log_error(f"Archive failed: {err}")
        return 1
    finally:
        ui_mod.ACTIVE_UI.reset(ui_token)


if __name__ == "__main__":
    raise SystemExit(main())
