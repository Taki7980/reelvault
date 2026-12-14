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
import random
import re
import shutil
import sys
import time
from typing import Any, Callable, Iterable, Optional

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

import instagram_archive as legacy

DEFAULT_COOKIES_FILE: Optional[Path] = None
DEFAULT_OUTPUT_DIR = Path("reelvault-archives")
MAX_PREVIEW_SCAN = 12
QUICK_PREVIEW_MAX_ITEMS = 36
MAX_BOUNDED_RETRIES = 5
_ACTIVE_CURSOR_CALLBACK: ContextVar[Optional[Callable[[Optional[str]], None]]] = ContextVar(
    "_ACTIVE_CURSOR_CALLBACK",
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
    "{'_' + str(num) if locals().get('sidecar_media_id') else ''}.{extension}"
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
    include = getattr(args, "include", None)
    exclude = set(getattr(args, "exclude", None) or ())
    if include is not None:
        sections = list(include)
    else:
        sections = list(AUTH_DEFAULT_SECTIONS if is_auth else PUBLIC_DEFAULT_SECTIONS)
        if is_auth and is_own_account and "saved" not in sections:
            sections.append("saved")
    sections = [s for s in sections if s not in exclude]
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
    seen_pks: set[str] = set()
    seen_codes: set[str] = set()
    video_total = 0
    carousel_videos = 0
    all_carousels_exact = True

    for node in posts_nodes:
        pk, code = _extract_identity_pair(node)
        if (pk and pk in seen_pks) or (code and code in seen_codes):
            continue
        if pk:
            seen_pks.add(pk)
        if code:
            seen_codes.add(code)
        v_count, post_exact = _count_videos_in_post_data(node)
        if not post_exact:
            all_carousels_exact = False
        is_carousel = (
            (isinstance(node, dict) and (node.get("__typename") == "GraphSidecar" or node.get("media_type") == 8 or bool(node.get("carousel_media"))))
            or (not isinstance(node, dict) and getattr(node, "typename", None) == "GraphSidecar")
        )
        if is_carousel:
            carousel_videos += v_count
        video_total += v_count

    reels_extra_videos = 0
    for rnode in reels_nodes:
        pk, code = _extract_identity_pair(rnode)
        if (pk and pk in seen_pks) or (code and code in seen_codes):
            continue
        if pk:
            seen_pks.add(pk)
        if code:
            seen_codes.add(code)
        media = rnode.get("media") if isinstance(rnode, dict) and isinstance(rnode.get("media"), dict) else rnode
        v_count, _ = _count_videos_in_post_data(media)
        if v_count == 0 and isinstance(media, dict) and (media.get("code") or media.get("pk")):
            # Items on the Reels tab are videos by definition.
            v_count = 1
        reels_extra_videos += v_count
    video_total += reels_extra_videos

    if posts_complete and reels_complete and all_carousels_exact:
        note = f"incl. {carousel_videos} carousel video(s)" if carousel_videos else ""
        return CountEstimate(video_total, "exact", note)
    if posts_nodes or reels_nodes:
        parts = [f"{video_total} in {len(posts_nodes)} post(s) checked"]
        if carousel_videos:
            parts.append(f"incl. {carousel_videos} carousel video(s)")
        if reels_extra_videos:
            parts.append(f"+{reels_extra_videos} from Reels tab")
        if not all_carousels_exact:
            parts.append("some carousel slides unexpanded")
        parts.append(partial_reason)
        return CountEstimate(video_total, "partial", "; ".join(parts))
    return CountEstimate(None, "unknown", empty_unknown_note)


def _inspect_first_page(
    iterator_factory: Callable[[], Any],
    limit: Optional[int] = MAX_PREVIEW_SCAN,
) -> tuple[list[Any], Optional[bool], Optional[int]]:
    """Inspect up to `limit` items (or all items if `limit` is None) without per-item expansion."""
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
        (("cache",), "file", ":memory:"),
        (("extractor", "instagram"), "cookies-update", False),
        (("extractor", "instagram"), "user-cache", "memory"),
        (("extractor", "instagram"), "cursor", False),
    ]
    if auth.cookies_dict:
        kv.append((("extractor", "instagram"), "cookies", dict(auth.cookies_dict)))
    elif auth.cookies_from_browser:
        kv.append((("extractor", "instagram"), "cookies", [auth.cookies_from_browser]))
    if delay > 0.0:
        kv.append((("extractor", "instagram"), "sleep-request", float(delay)))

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

        # 1. Paginate raw grid posts via user_feed() (no api.media() expansion).
        posts_items: list[Any] = []
        posts_has_more = False
        posts_error: Optional[ReelVaultError] = None
        if isinstance(reported_media, int) and reported_media == 0:
            posts_has_more = False
        else:
            logs.clear()
            try:
                for node in api.user_feed(handle):
                    if max_items is not None and len(posts_items) >= max_items:
                        posts_has_more = True
                        break
                    posts_items.append(node)
                    if progress_cb is not None and (len(posts_items) == 1 or len(posts_items) % 12 == 0):
                        progress_cb(f"Scanning @{display_user} grid posts: {len(posts_items)} item(s)...")
            except Exception as exc:
                err = _classify_gallery_dl_error(exc, logs)
                if err.category == "blocked":
                    raise err from None
                posts_error = err
            else:
                if logs:
                    log_cat = classify_error_message(" ; ".join(logs))
                    if log_cat == "blocked":
                        raise ReelVaultError("blocked", " ; ".join(logs))
                    if log_cat in ("auth_required", "rate_limited") and not posts_items:
                        posts_error = ReelVaultError(log_cat, " ; ".join(logs))

        if posts_error is not None:
            if posts_items:
                posts_count = CountEstimate(
                    len(posts_items),
                    "partial",
                    f"stopped after {len(posts_items)} item(s) ({posts_error.category})",
                )
            else:
                posts_count = CountEstimate(
                    None,
                    "unknown",
                    f"grid scan unavailable ({posts_error.category})",
                )
        elif posts_has_more:
            posts_count = CountEstimate(
                len(posts_items),
                "partial",
                f"quick preview limit {max_items} reached; full scan skipped",
            )
        elif (
            len(posts_items) == 0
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
            posts_count = CountEstimate(len(posts_items), "exact")

        # 2. Paginate raw Reels tab via user_reels() (avoids costly per-Reel media(code) expansion).
        reels_items: list[Any] = []
        reels_has_more = False
        reels_error: Optional[ReelVaultError] = None
        if has_clips is False or (isinstance(explicit_clips, int) and explicit_clips == 0):
            reels_count = CountEstimate(0, "exact", "Reels tab empty/disabled" if has_clips is False else "")
        else:
            logs.clear()
            try:
                for rnode in api.user_reels(handle):
                    if max_items is not None and len(reels_items) >= max_items:
                        reels_has_more = True
                        break
                    reels_items.append(rnode)
                    if progress_cb is not None and (len(reels_items) == 1 or len(reels_items) % 12 == 0):
                        progress_cb(f"Scanning @{display_user} Reels tab: {len(reels_items)} item(s)...")
            except Exception as exc:
                err = _classify_gallery_dl_error(exc, logs)
                if err.category == "blocked":
                    raise err from None
                reels_error = err
            else:
                if logs:
                    log_cat = classify_error_message(" ; ".join(logs))
                    if log_cat == "blocked":
                        raise ReelVaultError("blocked", " ; ".join(logs))
                    if log_cat in ("auth_required", "rate_limited") and not reels_items:
                        reels_error = ReelVaultError(log_cat, " ; ".join(logs))

            if reels_error is not None:
                if reels_items:
                    reels_count = CountEstimate(
                        len(reels_items),
                        "partial",
                        f"stopped after {len(reels_items)} item(s) ({reels_error.category})",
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
                        len(reels_items),
                        "partial",
                        f"quick preview limit {max_items} reached; full scan skipped",
                    )
            elif isinstance(explicit_clips, int):
                reels_count = CountEstimate(int(explicit_clips), "exact")
            elif len(reels_items) == 0 and has_clips is True and not auth.is_authenticated:
                reels_count = CountEstimate(None, "unknown", "login/cookies required for Reels tab")
            else:
                reels_count = CountEstimate(len(reels_items), "exact")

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
        if reels_error is not None:
            partial_reasons.append(f"Reels stopped ({reels_error.category})")
        if not partial_reasons and not (posts_complete and reels_complete):
            partial_reasons.append("incomplete tab scan")

        videos_count = _compute_video_counts(
            posts_items,
            reels_items,
            posts_complete=posts_complete,
            reels_complete=reels_complete,
            empty_unknown_note="; ".join(partial_reasons) or "timeline unavailable",
            partial_reason="; ".join(partial_reasons) or "full scan skipped",
        )
        return reported_posts_count, posts_count, reels_count, videos_count, user_meta


def _safe_profile_attr(profile: Any, attr: str, default: Any = None) -> Any:
    """Safely read a Profile property without failing lookup on optional logged-out omissions."""
    try:
        return getattr(profile, attr)
    except (InstaloaderException, KeyError, AttributeError):
        return default


def lookup_profile_with_loader(loader: Any, target: Any, auth: AuthConfig) -> ProfileSummary:
    """Perform actual Instagram profile lookup and build a ProfileSummary."""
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

    if use_gallery_dl_preview:
        try:
            gdl_reported, posts_count, reels_count, videos_count, _ = scan_profile_inventory_gallery_dl(
                username,
                auth,
                max_items=max_preview_items,
                delay=delay,
                progress_cb=progress_cb,
                reported_posts_hint=reported_posts_count.value,
                is_accessible_hint=is_accessible,
            )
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

    if engine != "instaloader" and isinstance(Profile, type) and isinstance(summary.profile_obj, Profile):
        gdl_reported, posts_count, reels_count, videos_count, _ = scan_profile_inventory_gallery_dl(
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
        )
    return summary


def lookup_media_with_loader(loader: Any, target: legacy.MediaTarget) -> MediaLookupSummary:
    """Perform actual lookup for a single post, Reel, or TV link."""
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


TEMP_SUFFIXES = (".temp", ".part", ".ytdl")


def write_archive(folder: Path) -> Path:
    """Create a sibling ZIP archive while excluding leftover partial/temp files."""
    from tempfile import NamedTemporaryFile
    from zipfile import ZIP_STORED, ZipFile

    folder = Path(folder)
    destination = folder.with_suffix(".zip")
    with NamedTemporaryFile(dir=folder.parent, suffix=".zip.part", delete=False) as file:
        temporary = Path(file.name)
    try:
        with ZipFile(temporary, "w", compression=ZIP_STORED, allowZip64=True) as archive:
            for path in sorted(folder.rglob("*")):
                if path.is_symlink():
                    raise OSError(f"Unexpected symbolic link in media folder: {path}")
                if path.is_file() and not path.name.endswith(TEMP_SUFFIXES):
                    archive.write(path, path.relative_to(folder.parent))
        os.replace(temporary, destination)
    finally:
        temporary.unlink(missing_ok=True)
    return destination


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


def organize_archive(
    folder: Path,
    profile_obj: Any = None,
    profile_summary: Optional[ProfileSummary] = None,
) -> Path:
    """Organize both Instaloader and gallery-dl outputs into ReelVault's section layout."""
    folder = Path(folder)
    if not folder.is_dir():
        return folder

    # Preserve leftover .part/.ytdl partial files in raw dirs so legacy organize_archive
    # never moves incomplete downloads into metadata/ or masks missing media on resume.
    raw_sections = ("profile", "posts", "reels", "stories", "highlights", "reposts", "tagged")
    stashed_partials: list[tuple[Path, Path]] = []
    stash_root = folder / ".reelvault_partials_tmp"
    for raw_name in raw_sections:
        raw_dir = folder / raw_name
        if not raw_dir.is_dir():
            continue
        for item in sorted(raw_dir.rglob("*")):
            if item.is_file() and item.name.endswith((".part", ".ytdl")):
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
        # Organize Instaloader / standard sections first.
        legacy.organize_archive(folder, profile_obj=safe_profile_obj)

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

    # Refresh INDEX.md after reposts and profile updates.
    legacy.write_index_markdown(folder, profile_obj=safe_profile_obj)
    return folder


class _GalleryDLSignalHandler(logging.Handler):
    """Capture gallery-dl warnings/errors to detect restrictions cleanly."""

    def __init__(self) -> None:
        super().__init__(level=logging.WARNING)
        self.messages: list[str] = []

    def emit(self, record: logging.LogRecord) -> None:
        try:
            self.messages.append(record.getMessage())
        except Exception:
            pass


@contextmanager
def _capture_gallery_dl_logs():
    logger_names = ("gallery-dl", "instagram", "download", "archive", "postprocessor", "ytdl")
    handler = _GalleryDLSignalHandler()
    loggers = [logging.getLogger(name) for name in logger_names]
    for lgr in loggers:
        lgr.addHandler(handler)
    try:
        yield handler.messages
    finally:
        for lgr in loggers:
            lgr.removeHandler(handler)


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
    kv: list[tuple[tuple[str, ...], str, Any]] = [
        (("extractor",), "base-directory", str(folder)),
        (("extractor",), "skip", True),
        (("extractor", "instagram"), "cookies-update", False),
        (("extractor", "instagram"), "videos", True if has_ffmpeg else "merged"),
        (("extractor", "instagram"), "warn-images", False),
        (("extractor", "instagram"), "warn-videos", False),
        (("extractor", "instagram"), "covers", not getattr(args, "no_thumbnails", False)),
        (("extractor", "instagram"), "previews", False if getattr(args, "no_thumbnails", False) else "video"),
        (("downloader",), "part", True),
        (("downloader",), "retries", 0),
    ]

    if auth.cookies_dict:
        kv.append((("extractor", "instagram"), "cookies", dict(auth.cookies_dict)))
    elif auth.cookies_from_browser:
        kv.append((("extractor", "instagram"), "cookies", [auth.cookies_from_browser]))

    if ffmpeg_exe:
        kv.append((
            ("downloader", "ytdl"),
            "raw-options",
            {"ffmpeg_location": ffmpeg_exe, "quiet": True, "no_warnings": True},
        ))

    if archive_db is not None:
        kv.append((("extractor", "instagram"), "archive", str(archive_db)))
        kv.append((("extractor", "instagram"), "archive-mode", "sqlite"))
        arch_fmt = "{post_id}_{media_id}" if getattr(args, "dedupe_reels", False) else "{subcategory}_{post_id}_{media_id}"
        kv.append((("extractor", "instagram"), "archive-format", arch_fmt))

    delay = float(getattr(args, "delay", 0.0) or 0.0)
    if delay > 0.0:
        kv.append((("extractor", "instagram"), "sleep-request", delay))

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
            self.fast_update = fast_update
            self.max_count = max_count
            self.highlights_root = highlights_root
            self.on_cursor = on_cursor
            self.downloaded_files = 0
            self.handled_posts = 0
            self.stopped_early = False
            self.last_cursor: Optional[str] = None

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
                    raise gdl_exc.StopExtraction("Reached --since cutoff")
            if self.max_count is not None and self.handled_posts >= self.max_count:
                self.stopped_early = True
                raise gdl_exc.StopExtraction("Reached --max-count")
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

            post_id = kwdict.get("post_id") or kwdict.get("media_id")
            if post_id is not None:
                try:
                    pid_int = int(str(post_id).split("_")[0])
                except ValueError:
                    pid_int = None
                if pid_int is not None and pid_int in self.skip_ids:
                    if self.fast_update and not kwdict.get("pinned"):
                        self.stopped_early = True
                        raise gdl_exc.StopExtraction("Reached already-archived items (--fast-update)")
                    return

            is_vid = bool(kwdict.get("video_url")) or str(url).startswith("ytdl:") or kwdict.get("extension") in ("mp4", "mov")
            if self.only_videos and not is_vid:
                return
            if self.only_photos and is_vid:
                return

            before_success = getattr(self, "_skipcnt", 0)
            super().handle_url(url, kwdict)
            if getattr(self, "_skipcnt", 0) == before_success and (self.status & 4) == 0:
                self.downloaded_files += 1

        def handle_finalize(self) -> None:
            self.last_cursor = getattr(self.extractor, "_cursor", None)
            if self.on_cursor is not None and (self.status != 0 or self.stopped_early) and self.last_cursor:
                self.on_cursor(self.last_cursor)
            super().handle_finalize()

    return ReelVaultDownloadJob


def _run_gallery_dl_info(username: str, folder: Path, auth: AuthConfig) -> dict[str, Any]:
    """Fetch profile JSON metadata via gallery-dl info extractor."""
    from gallery_dl import config as gdl_config  # type: ignore
    from gallery_dl import job as gdl_job  # type: ignore

    kv: list[tuple[tuple[str, ...], str, Any]] = [
        (("extractor", "instagram"), "cookies-update", False),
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
) -> tuple[set[str], bool]:
    """Collect media/post IDs that have non-empty actual media files on disk (ignoring .part/0-byte/metadata)."""
    valid_ids: set[str] = set()
    has_avatar = False

    if flat_layout:
        dirs = [folder] if folder.is_dir() else []
    else:
        dirs = [d for d in (folder / SECTION_DIRS[section], folder / section) if d.is_dir()]

    if section == "profile":
        for directory in dirs:
            for entry in directory.rglob("*"):
                if not entry.is_file() or entry.name.endswith(TEMP_SUFFIXES):
                    continue
                if entry.suffix.lower() in legacy.IMAGE_EXTENSIONS:
                    try:
                        if entry.stat().st_size > 0:
                            has_avatar = True
                            break
                    except OSError:
                        continue
            if has_avatar:
                break
        return valid_ids, has_avatar

    for directory in dirs:
        for entry in directory.rglob("*"):
            if not flat_layout:
                try:
                    rel_parts = entry.relative_to(directory).parts
                except ValueError:
                    rel_parts = ()
                if any(part in ("thumbnails", "metadata") for part in rel_parts):
                    continue

            if entry.is_file():
                if entry.name.endswith(TEMP_SUFFIXES):
                    continue
                ext = entry.suffix.lower()
                if ext not in legacy.MEDIA_EXTENSIONS:
                    continue
                try:
                    if entry.stat().st_size <= 0:
                        continue
                except OSError:
                    continue
                if section == "highlights" and entry.name.lower().startswith("cover."):
                    continue
                m_file = legacy.ITEM_FILE_RE.match(entry.name)
                if m_file:
                    valid_ids.add(m_file.group("mediaid"))
                elif entry.parent != directory:
                    m_parent = legacy.CAROUSEL_DIR_RE.match(entry.parent.name)
                    if m_parent:
                        valid_ids.add(m_parent.group("mediaid"))

    # If a carousel slide video thumbnail exists in thumbnails/ without its non-empty slide video,
    # treat that carousel as incomplete so resume re-fetches the missing slide.
    if not flat_layout and section in ("posts", "reposts", "tagged"):
        org_dir = folder / SECTION_DIRS[section]
        thumb_dir = org_dir / "thumbnails"
        if thumb_dir.is_dir():
            for tfile in thumb_dir.iterdir():
                if not tfile.is_file() or tfile.name.endswith(TEMP_SUFFIXES):
                    continue
                m_thumb = legacy.ITEM_FILE_RE.match(tfile.name)
                if not m_thumb:
                    continue
                mid = m_thumb.group("mediaid")
                slide = m_thumb.group("slide")
                if slide is not None:
                    cdir = org_dir / "carousels" / f"{m_thumb.group('date')}_{mid}"
                    slide_prefix = f"{int(slide):02d}."
                    has_slide_video = False
                    if cdir.is_dir():
                        for cf in cdir.iterdir():
                            if (
                                cf.is_file()
                                and cf.name.startswith(slide_prefix)
                                and cf.suffix.lower() in legacy.VIDEO_EXTENSIONS
                                and cf.stat().st_size > 0
                            ):
                                has_slide_video = True
                                break
                    if not has_slide_video:
                        valid_ids.discard(mid)

    return valid_ids, has_avatar


def _reconcile_section_resume_state(
    folder: Path,
    section: str,
    archive_db: Optional[Path],
    state: dict[str, Any],
    *,
    flat_layout: bool = False,
    dedupe_reels: bool = False,
) -> int:
    """Prune stale SQLite archive rows and stale cursors whose media files are missing on disk."""
    gdl_sub = "avatar" if section == "profile" else section
    valid_ids, has_avatar = _collect_valid_media_ids_for_section(folder, section, flat_layout=flat_layout)
    combined_dedupe_ids = set(valid_ids)
    if dedupe_reels and section in ("posts", "reels"):
        other_sec = "posts" if section == "reels" else "reels"
        other_ids, _ = _collect_valid_media_ids_for_section(folder, other_sec, flat_layout=flat_layout)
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
                rows = conn.execute("SELECT entry FROM archive").fetchall()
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
                            media_id = parts[1].rstrip("p")
                        else:
                            post_id = ""
                            media_id = parts[0].rstrip("p")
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
                            media_id = parts[1].rstrip("p")
                        else:
                            post_id = ""
                            media_id = parts[0].rstrip("p")
                        if (post_id and post_id in combined_dedupe_ids) or (media_id and media_id in combined_dedupe_ids):
                            continue
                        stale_entries.append(entry)

                if stale_entries:
                    conn.executemany(
                        "DELETE FROM archive WHERE entry = ?",
                        [(e,) for e in stale_entries],
                    )
                    conn.commit()
        except sqlite3.DatabaseError as exc:
            raise ReelVaultError("error", f"Resume SQLite archive '{archive_db}' is corrupted or unreadable: {exc}") from None
        finally:
            if conn is not None:
                conn.close()

    cursors = state.setdefault("cursors", {})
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
                return data
        except Exception:
            pass
    return {}


def _save_resume_state(folder: Path, state: dict[str, Any]) -> None:
    path = _state_path_for(folder)
    path.write_text(json.dumps(state, indent=2, sort_keys=True), encoding="utf-8")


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
            print(
                f"[{label}] attempt {attempt}/{attempts} failed ({err.category}: {err}); retrying in {wait:.1f}s...",
                file=sys.stderr,
                flush=True,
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
    cursors = state.setdefault("cursors", {})

    ffmpeg_exe = get_ffmpeg_exe()
    has_ffmpeg = bool(ffmpeg_exe or shutil.which("ffmpeg"))
    started_at = datetime.now(timezone.utc).isoformat()
    t0 = time.monotonic()
    completed_sections: list[str] = []

    print(f"Saving @{summary.username} ({summary.userid}) to {folder}", flush=True)
    if ffmpeg_exe:
        print(f"Video muxer ready: {Path(ffmpeg_exe).name}", flush=True)
    elif not has_ffmpeg:
        print("Warning: ffmpeg not found; using progressive merged video fallback.", file=sys.stderr, flush=True)

    use_gallery_dl = engine in ("auto", "gallery-dl")
    gdl_sections = [s for s in sections if s in GALLERY_DL_SECTIONS] if use_gallery_dl else []
    il_sections = [s for s in sections if s in INSTALOADER_ONLY_SECTIONS] if use_gallery_dl else list(sections)

    try:
        # 1. gallery-dl bulk sections (profile, posts, reels, stories, highlights, reposts, tagged)
        for sec in gdl_sections:
            print(f" -> [{sec}] fetching via gallery-dl...", flush=True)
            if resume_enabled:
                reconciled = _reconcile_section_resume_state(
                    folder,
                    sec,
                    archive_db,
                    state,
                    flat_layout=flat_layout,
                    dedupe_reels=bool(getattr(args, "dedupe_reels", False)),
                )
                if reconciled:
                    print(
                        f"    [{sec}] reconciled {reconciled} stale SQLite archive entry(s) for missing media; rescanning to recover.",
                        flush=True,
                    )

            skip_ids: set[int] = set()
            if not flat_layout:
                valid_sec_ids, _ = _collect_valid_media_ids_for_section(folder, sec, flat_layout=False)
                skip_ids.update(int(x) for x in valid_sec_ids if x.isdigit())
            if sec == "reels" and getattr(args, "dedupe_reels", False):
                valid_post_ids, _ = _collect_valid_media_ids_for_section(folder, "posts", flat_layout=flat_layout)
                skip_ids.update(int(x) for x in valid_post_ids if x.isdigit())

            def _record_cursor(cursor_val: Optional[str], section_name: str = sec) -> None:
                if resume_enabled and cursor_val:
                    cursors[section_name] = cursor_val
                    _save_resume_state(folder, state)

            def _do_sec() -> None:
                if sec == "profile":
                    _run_gallery_dl_info(summary.username, folder, auth)
                token = _ACTIVE_CURSOR_CALLBACK.set(_record_cursor)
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
                    _ACTIVE_CURSOR_CALLBACK.reset(token)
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
                    print(f"    [{sec}] unavailable or empty on this profile; skipping.", flush=True)
                    continue
                if resume_enabled and cursors.get(sec):
                    _save_resume_state(folder, state)
                raise
            completed_sections.append(sec)

        # 2. Instaloader sections (full legacy fallback or igtv/saved)
        if il_sections:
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
                skip_ids = set(extra_skip or ())
                if not flat_layout:
                    skip_ids.update(legacy.collect_existing_media_ids(folder / SECTION_DIRS[section_name]))
                flt = legacy._build_post_filter(il_args, skip_ids=skip_ids or None)
                if flt is not None:
                    opts["post_filter"] = flt
                return opts

            for sec in il_sections:
                print(f" -> [{sec}] fetching via Instaloader...", flush=True)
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
                        skip_ids = legacy.collect_existing_media_ids(folder / SECTION_DIRS["tagged"]) if not flat_layout else None
                        flt = legacy._build_post_filter(il_args, skip_ids=skip_ids or None)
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

            if getattr(loader.context, "has_stored_errors", False):
                raise ReelVaultError(
                    "transient",
                    f"Download reported errors. Partial files retained in {folder}. Rerun to resume.",
                )

        if not flat_layout:
            organize_archive(folder, profile_obj=profile, profile_summary=summary)

        if resume_enabled:
            _clear_resume_state(folder)

        destination = folder if getattr(args, "no_zip", False) else write_archive(folder)
        stats = legacy.summarize_folder(folder)
        elapsed = time.monotonic() - t0
        print(
            f"Summary [@{summary.username}]: {stats['total_media']} media "
            f"({legacy.format_bytes(stats['total_bytes'])}) in {elapsed:.1f}s",
            flush=True,
        )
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
                "complete": True,
                "sections_requested": sections,
                "sections_completed": completed_sections,
                "stats": stats,
                "output": str(destination),
            })
        return destination
    except BaseException as error:
        if resume_enabled and state.get("cursors"):
            _save_resume_state(folder, state)
        if not flat_layout and folder.is_dir():
            organize_archive(folder, profile_obj=profile, profile_summary=summary)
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
                "stats": legacy.summarize_folder(folder),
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
    loader._reelvault_progress_cb = lambda msg: print(f"  {msg}", flush=True)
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
    """Run archive audit, including .part leftovers in addition to .temp."""
    root = Path(output_dir).expanduser().resolve()
    if clean_temp and root.is_dir():
        cleaned_parts = 0
        for part_file in root.rglob("*.part"):
            if part_file.is_file():
                part_file.unlink(missing_ok=True)
                cleaned_parts += 1
        if cleaned_parts:
            print(f"Cleaned {cleaned_parts} leftover .part file(s).")
    return legacy.run_audit(root, clean_temp=clean_temp)


def run_organize(output_dir: Path) -> int:
    root = Path(output_dir).expanduser().resolve()
    if not root.is_dir():
        print(f"Archive directory not found: {root}", file=sys.stderr)
        return 1
    folders = legacy._find_archive_folders(root)
    if not folders:
        print(f"No Instagram archive folders found in {root}.")
        return 0
    for folder in folders:
        organize_archive(folder)
        stats = legacy.summarize_folder(folder)
        print(f"Organized {folder.name}: {stats['total_media']} media ({legacy.format_bytes(stats['total_bytes'])})")
    return 0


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

    try:
        if args.max_count is not None and args.max_count <= 0:
            parser.error("--max-count must be positive.")
        if args.since and args.until and args.since > args.until:
            parser.error("--since must be on or before --until.")
        if args.retries < 0:
            parser.error("--retries must be 0 or greater.")
        if args.retry_wait < 0 or args.delay < 0:
            parser.error("--retry-wait and --delay must be 0 or greater.")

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

            # Single-target interactive or dry-run flow: perform lookup & display summary BEFORE destination prompt.
            results: list[tuple[str, Optional[Path]]] = []
            failures: list[tuple[str, str]] = []

            for index, target in enumerate(targets, start=1):
                label = target.shortcode if isinstance(target, legacy.MediaTarget) else str(target)
                if len(targets) > 1:
                    print(f"=== [{index}/{len(targets)}] {label} ===", flush=True)

                try:
                    if isinstance(target, legacy.MediaTarget):
                        media_summary = _run_with_bounded_retries(
                            lambda t=target: lookup_media_with_loader(loader, t),
                            retries=args.retries,
                            retry_wait=args.retry_wait,
                            label=label,
                            on_retry=lambda: legacy._clear_stored_errors(loader),
                        )
                        kind_desc = "carousel" if media_summary.is_carousel else ("video" if media_summary.is_video else "photo")
                        print(
                            f"Media: {media_summary.kind} {media_summary.shortcode} "
                            f"(id={media_summary.mediaid}, type={kind_desc}, date={media_summary.date_utc})"
                        )
                        if args.dry_run:
                            print("[DRY RUN] Single media lookup complete; no files downloaded.")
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
                            lambda t=target, la=legacy_args: legacy._archive_single_media(loader, t, la),
                            retries=args.retries,
                            retry_wait=args.retry_wait,
                            label=label,
                            on_retry=lambda: legacy._clear_stored_errors(loader),
                        )
                        results.append((label, dest))
                        continue

                    summary = _run_with_bounded_retries(
                        lambda t=target: lookup_profile_with_loader(loader, t, auth),
                        retries=args.retries,
                        retry_wait=args.retry_wait,
                        label=label,
                        on_retry=lambda: legacy._clear_stored_errors(loader),
                    )
                    sections = resolve_sections(
                        args,
                        is_auth=auth.is_authenticated,
                        is_own_account=summary.is_own_account,
                    )
                    print(format_profile_summary(summary, planned_sections=sections), flush=True)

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
                            summary = _run_with_bounded_retries(
                                lambda s=summary: rescan_profile_counts_full(
                                    s,
                                    auth,
                                    delay=float(getattr(args, "delay", 0.0) or 0.0),
                                    engine=getattr(args, "engine", "auto"),
                                    progress_cb=lambda msg: print(f"  {msg}", flush=True),
                                ),
                                retries=args.retries,
                                retry_wait=args.retry_wait,
                                label=label,
                                on_retry=lambda: legacy._clear_stored_errors(loader),
                            )
                            print(format_profile_summary(summary, planned_sections=sections), flush=True)

                    if args.dry_run:
                        dest_preview = args.output if args.output is not None else DEFAULT_OUTPUT_DIR.resolve()
                        print(f"[DRY RUN] Target verified; destination would be {dest_preview / summary.username}", flush=True)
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
                    if dest is not None:
                        print(f"Saved: {dest}", flush=True)

                except ReelVaultError as err:
                    if len(targets) == 1:
                        raise
                    failures.append((label, f"{err.category}: {err}"))
                    print(f"Failed [{label}] ({err.category}): {err}", file=sys.stderr, flush=True)
                    legacy._clear_stored_errors(loader)
                except (AbortDownloadException, InstaloaderException, OSError, ValueError, KeyError) as err:
                    if len(targets) == 1:
                        raise
                    failures.append((label, str(err)))
                    print(f"Failed [{label}]: {err}", file=sys.stderr, flush=True)
                    legacy._clear_stored_errors(loader)

            if failures:
                summary_msg = "; ".join(f"{lbl}: {msg}" for lbl, msg in failures)
                raise ReelVaultError("error", f"{len(failures)}/{len(targets)} target(s) failed ({summary_msg})")

        if args.dry_run:
            return 0
        if len(results) > 1:
            print(f"Archived {len(results)} target(s).")
        elif len(results) == 1 and results[0][1] is not None:
            dest_path = results[0][1]
            label_out = "Folder saved" if getattr(args, "no_zip", False) else "ZIP saved"
            print(f"{label_out}: {dest_path}")
        return 0

    except argparse.ArgumentTypeError as err:
        parser.error(str(err))
    except ReelVaultError as err:
        print(f"ReelVault error [{err.category}]: {err}", file=sys.stderr)
        return 2 if err.category == "validation" else 1
    except EOFError:
        print("Input ended before all prompts were answered.", file=sys.stderr)
        return 2
    except KeyboardInterrupt:
        print("Interrupted. Partial files and resume state preserved; rerun to resume.", file=sys.stderr)
        return 130
    except (AbortDownloadException, InstaloaderException, OSError, ValueError, KeyError) as err:
        print(f"Archive failed: {err}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
