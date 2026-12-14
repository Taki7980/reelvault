"""Download accessible Instagram profiles, posts, and Reels into a tidy, categorized archive."""

import argparse
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
from dataclasses import dataclass
from datetime import datetime, timezone
from functools import cached_property
from http.cookiejar import LoadError, MozillaCookieJar
import json
import lzma
import os
from pathlib import Path
from pickle import UnpicklingError
import random
import re
import shutil
import sqlite3
import sys
from tempfile import NamedTemporaryFile, TemporaryDirectory
import time
from urllib.parse import parse_qsl, urlencode, urlsplit, urlunsplit
from zipfile import ZIP_STORED, ZipFile, ZipInfo

_INSTALOADER_LOADED = False
_INSTALOADER_CACHE = {}
_LAZY_INSTALOADER_NAMES = frozenset({
    "Instaloader",
    "Post",
    "Profile",
    "RateController",
    "StoryItem",
    "AbortDownloadException",
    "InstaloaderException",
    "NodeIterator",
    "PacedRateController",
    "QualityMedia",
    "QualityPost",
    "QualityStoryItem",
    "ArchiveLoader",
})


def _ensure_instaloader():
    """Lazily import instaloader and define loader subclasses on first backend use."""
    global _INSTALOADER_LOADED
    if not _INSTALOADER_CACHE:
        from instaloader import Instaloader, Post, Profile, RateController, StoryItem
        from instaloader.exceptions import AbortDownloadException, InstaloaderException
        from instaloader.nodeiterator import NodeIterator

        class PacedRateController(RateController):
            """RateController with optional jittered minimum delay between Instagram queries."""

            def __init__(self, context, min_delay=0.0):
                super().__init__(context)
                self._min_delay = max(0.0, float(min_delay))
                self._last_query_monotonic = 0.0

            def wait_before_query(self, query_type):
                super().wait_before_query(query_type)
                if self._min_delay > 0.0 and self._last_query_monotonic > 0.0:
                    target_gap = self._min_delay * random.uniform(0.85, 1.15)
                    elapsed = time.monotonic() - self._last_query_monotonic
                    if elapsed < target_gap:
                        self.sleep(target_gap - elapsed)
                self._last_query_monotonic = time.monotonic()

        class QualityMedia:
            @cached_property
            def mobile_media(self):
                if not (self._context.iphone_support and self._context.is_logged_in):
                    return None
                try:
                    return self._iphone_struct or None
                except (InstaloaderException, KeyError, IndexError):
                    self._context.error(
                        f"Mobile variants unavailable for media {self.mediaid}. Using web media.",
                        repeat_at_end=False,
                    )
                    return None

            @contextmanager
            def available_sources(self):
                enabled = self._context.iphone_support
                self._context.iphone_support = self.mobile_media is not None
                try:
                    yield
                finally:
                    self._context.iphone_support = enabled

            @property
            def url(self):
                with self.available_sources():
                    return best_image(self.mobile_media or {}) or super().url

            @property
            def video_url(self):
                if not self.is_video:
                    return None
                with self.available_sources():
                    return best_variant((self.mobile_media or {}).get("video_versions")) or super().video_url

        class QualityPost(QualityMedia, Post):
            def get_sidecar_nodes(self, start=0, end=-1):
                with self.available_sources():
                    nodes = list(super().get_sidecar_nodes(start, end))
                media = (self.mobile_media or {}).get("carousel_media") or ()
                first = self.mediacount - 1 if start < 0 else start
                for index, node in enumerate(nodes, start=first):
                    if index < len(media):
                        image = best_image(media[index])
                        video = best_variant(media[index].get("video_versions")) if node.is_video else None
                        node = node._replace(display_url=image or node.display_url, video_url=video or node.video_url)
                    yield node

        class QualityStoryItem(QualityMedia, StoryItem):
            pass

        class ArchiveLoader(Instaloader):
            def download_post(self, post, target):
                return super().download_post(as_media_type(post, QualityPost), target)

            def download_storyitem(self, item, target):
                return super().download_storyitem(as_media_type(item, QualityStoryItem), target)

            def save_metadata_json(self, filename, structure):
                # Keep metadata readable by Instaloader's standard JSON loader.
                if isinstance(structure, QualityPost):
                    structure = as_media_type(structure, Post)
                elif isinstance(structure, QualityStoryItem):
                    structure = as_media_type(structure, StoryItem)
                super().save_metadata_json(filename, structure)

            def posts_download_loop(self, posts, target, *args, **kwargs):
                fast_update = kwargs.get("fast_update", args[0] if args else False)
                max_count = kwargs.get("max_count")
                takewhile = kwargs.get("takewhile")
                super().posts_download_loop(posts, target, *args, **kwargs)
                if isinstance(posts, NodeIterator) and not fast_update and max_count is None and takewhile is None:
                    # A repeated or empty response can stop Instaloader mid-pagination.
                    page = posts.freeze().remaining_data or {}
                    if page.get("page_info", {}).get("has_next_page"):
                        raise InstaloaderException(f"Incomplete pagination for {target}. Rerun to retry.")

        _INSTALOADER_CACHE.update({
            "Instaloader": Instaloader,
            "Post": Post,
            "Profile": Profile,
            "RateController": RateController,
            "StoryItem": StoryItem,
            "AbortDownloadException": AbortDownloadException,
            "InstaloaderException": InstaloaderException,
            "NodeIterator": NodeIterator,
            "PacedRateController": PacedRateController,
            "QualityMedia": QualityMedia,
            "QualityPost": QualityPost,
            "QualityStoryItem": QualityStoryItem,
            "ArchiveLoader": ArchiveLoader,
        })

    g = globals()
    for sym_name, sym_val in _INSTALOADER_CACHE.items():
        if sym_name not in g:
            g[sym_name] = sym_val
    _INSTALOADER_LOADED = True


def __getattr__(name):
    if name in _LAZY_INSTALOADER_NAMES:
        _ensure_instaloader()
        return _INSTALOADER_CACHE[name]
    raise AttributeError(f"module {__name__!r} has no attribute {name!r}")

ALL_SECTIONS = ("profile", "posts", "reels", "stories", "highlights", "tagged", "igtv", "saved")
PUBLIC_DEFAULT_SECTIONS = ("profile", "posts", "reels")
AUTH_DEFAULT_SECTIONS = ("profile", "posts", "reels", "stories", "highlights", "tagged", "igtv")
AUTH_ONLY_SECTIONS = frozenset({"stories", "highlights", "tagged", "igtv", "saved"})
PROFILE_SUBPATHS = frozenset({"reels", "tagged", "channel", "feed", "saved"})
IMAGE_EXTENSIONS = frozenset({".jpg", ".jpeg", ".png", ".webp"})
VIDEO_EXTENSIONS = frozenset({".mp4", ".mov"})
MEDIA_EXTENSIONS = IMAGE_EXTENSIONS | VIDEO_EXTENSIONS
TEMP_SUFFIXES = (".temp", ".part", ".ytdl")
SUPPORTED_BROWSERS = ("firefox", "chrome", "edge", "brave")

SECTION_DIRS = {
    "profile": "00_profile",
    "posts": "01_posts",
    "reels": "02_reels",
    "stories": "03_stories",
    "highlights": "04_highlights",
    "tagged": "05_tagged",
    "igtv": "06_igtv",
    "saved": "07_saved",
}

# Matches: 2025-01-01_00-00-00_123456789.jpg, 2025-01-01_00-00-00_123456789_1.mp4,
#          2025-01-01_00-00-00_123456789_comments.json, 2025-01-01_00-00-00_123456789.json.xz
ITEM_FILE_RE = re.compile(
    r"^(?P<date>\d{4}-\d{2}-\d{2}_\d{2}-\d{2}-\d{2})_(?P<mediaid>\d+)"
    r"(?:_(?P<slide>\d+))?(?P<rest>.*)$"
)
CAROUSEL_DIR_RE = re.compile(r"^(?P<date>\d{4}-\d{2}-\d{2}_\d{2}-\d{2}-\d{2})_(?P<mediaid>\d+)$")
HIGHLIGHT_DIR_RE = re.compile(r"^(?:\d+_)?(?:.+_)?(?P<hid>\d+)$")


@dataclass(frozen=True)
class MediaTarget:
    shortcode: str
    kind: str = "post"


def format_bytes(num_bytes):
    value = float(num_bytes)
    for unit in ("B", "KB", "MB", "GB", "TB"):
        if value < 1024.0 or unit == "TB":
            return f"{value:.2f} {unit}" if unit != "B" else f"{int(value)} B"
        value /= 1024.0
    return f"{num_bytes} B"


def sanitize_label(text, fallback="untitled", max_len=48):
    cleaned = re.sub(r'[<>:"/\\|?*\x00-\x1f]+', "_", (text or "").strip())
    cleaned = re.sub(r"\s+", "_", cleaned).strip("._ ")
    if not cleaned:
        return fallback
    return cleaned[:max_len].rstrip("._ ") or fallback


def best_variant(variants):
    """Prefer the largest pixel dimensions among listed media variants, breaking ties by bitrate."""
    return max(
        (
            variant for variant in variants or ()
            if variant.get("url") and variant.get("width") and variant.get("height")
        ),
        key=lambda variant: (
            int(variant["width"]) * int(variant["height"]),
            variant.get("bitrate") or 0,
        ),
        default={},
    ).get("url")


def best_image(media):
    """Return the highest-resolution image candidate URL with quality-capping `se` params stripped."""
    url = best_variant((media.get("image_versions2") or {}).get("candidates"))
    if not url:
        return None
    parts = urlsplit(url)
    filtered_query = [(k, v) for k, v in parse_qsl(parts.query, keep_blank_values=True) if k != "se"]
    return urlunsplit((parts.scheme, parts.netloc, parts.path, urlencode(filtered_query), parts.fragment))


def as_media_type(item, media_type):
    # Preserve Instaloader's fetched metadata when selecting mobile variants.
    upgraded = media_type(item._context, item._node, item._owner_profile)
    vars(upgraded).update(vars(item))
    return upgraded


def parse_handle(value):
    handle = value.removeprefix("@")
    if not re.fullmatch(r"[A-Za-z0-9_](?:[A-Za-z0-9_.]{0,28}[A-Za-z0-9_])?", handle) or ".." in handle:
        raise argparse.ArgumentTypeError("Use a valid Instagram username.")
    return handle.lower()


def parse_shortcode(value, kind="post"):
    if not re.fullmatch(r"[A-Za-z0-9_-]{5,64}", value):
        raise argparse.ArgumentTypeError(f"Use a valid Instagram {kind} link.")
    return MediaTarget(shortcode=value, kind=kind)


def parse_date(value, end_of_day=False):
    raw = value.strip()
    for fmt in ("%Y-%m-%d", "%Y-%m-%dT%H:%M:%S"):
        try:
            dt = datetime.strptime(raw, fmt)
            if fmt == "%Y-%m-%d" and end_of_day:
                dt = dt.replace(hour=23, minute=59, second=59)
            return dt
        except ValueError:
            continue
    raise argparse.ArgumentTypeError(f"Invalid date '{value}'. Use YYYY-MM-DD or YYYY-MM-DDTHH:MM:SS.")


def parse_since(value):
    return parse_date(value, end_of_day=False)


def parse_until(value):
    return parse_date(value, end_of_day=True)


def parse_target(value):
    value = value.strip()
    if value.lower().startswith(("instagram.com/", "www.instagram.com/", "m.instagram.com/")):
        value = f"https://{value}"
    if "://" in value:
        try:
            url = urlsplit(value)
        except ValueError:
            raise argparse.ArgumentTypeError("Use a valid Instagram link.") from None
        if url.scheme not in ("https", "http") or url.netloc.lower() not in (
            "instagram.com", "www.instagram.com", "m.instagram.com"
        ):
            raise argparse.ArgumentTypeError("Use a valid Instagram link.")
        segments = [seg for seg in url.path.strip("/").split("/") if seg]
        if not segments:
            raise argparse.ArgumentTypeError("Use a valid Instagram profile, post, or Reel link.")
        first = segments[0].lower()
        if first in {"accounts", "direct", "explore"}:
            raise argparse.ArgumentTypeError("Use an Instagram profile, post, or Reel link.")
        if first in {"p", "reel", "reels", "tv"}:
            if len(segments) < 2:
                raise argparse.ArgumentTypeError("Use a valid Instagram post or Reel link.")
            kind = "reel" if first in {"reel", "reels"} else ("tv" if first == "tv" else "post")
            return parse_shortcode(segments[1], kind=kind)
        if first == "stories":
            if len(segments) < 2:
                raise argparse.ArgumentTypeError("Use a valid Instagram stories or profile link.")
            return parse_handle(segments[1])
        # Handle /<username>/p/<shortcode>/ or /<username>/reel/<shortcode>/
        if len(segments) >= 3 and segments[1].lower() in {"p", "reel", "reels", "tv"}:
            parse_handle(segments[0])
            kind = "reel" if segments[1].lower() in {"reel", "reels"} else ("tv" if segments[1].lower() == "tv" else "post")
            return parse_shortcode(segments[2], kind=kind)
        # Handle /<username>/reels/, /<username>/tagged/, etc.
        if len(segments) == 2 and segments[1].lower() in PROFILE_SUBPATHS:
            return parse_handle(segments[0])
        if len(segments) == 1:
            return parse_handle(segments[0])
        raise argparse.ArgumentTypeError("Use a valid Instagram profile, post, or Reel link.")
    handle = parse_handle(value)
    if not value.startswith("@") and handle.isdecimal():
        if int(handle) == 0:
            raise argparse.ArgumentTypeError("Profile ID must be positive.")
        return int(handle)
    return handle


def parse_sections(value):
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


def resolve_sections(args, is_own_account=False):
    _ensure_instaloader()
    is_auth = bool(getattr(args, "login", None))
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
            raise InstaloaderException(
                f"Section(s) {', '.join(needs_auth)} require --login (or --cookies-file / --cookies-from-browser)."
            )
    return sections


def load_targets_from_file(path):
    targets = []
    for line_no, raw in enumerate(Path(path).read_text(encoding="utf-8").splitlines(), start=1):
        cleaned = raw.strip()
        if not cleaned or cleaned.startswith("#"):
            continue
        try:
            targets.append(parse_target(cleaned))
        except argparse.ArgumentTypeError as error:
            raise argparse.ArgumentTypeError(f"{path}:{line_no}: {error}") from None
    return targets


def load_cookies_from_netscape(path):
    _ensure_instaloader()
    jar = MozillaCookieJar(str(path))
    try:
        jar.load(ignore_discard=True, ignore_expires=True)
    except LoadError:
        raise InstaloaderException(
            f"Failed to parse Netscape cookies file {path}: invalid Netscape cookie format "
            "(details redacted to protect credentials)."
        ) from None
    except OSError as error:
        raise InstaloaderException(
            f"Failed to read cookies file {path}: {error.strerror or type(error).__name__}"
        ) from None
    except Exception:
        raise InstaloaderException(
            f"Failed to parse Netscape cookies file {path}: invalid Netscape cookie format "
            "(details redacted to protect credentials)."
        ) from None
    cookies = {c.name: c.value for c in jar if "instagram.com" in (c.domain or "").lower()}
    if not cookies:
        raise InstaloaderException(f"No instagram.com cookies found in {path}.")
    return cookies


def _find_firefox_cookie_dbs():
    roots = []
    appdata = os.environ.get("APPDATA")
    if appdata:
        roots.append(Path(appdata) / "Mozilla" / "Firefox" / "Profiles")
    home = Path.home()
    roots.append(home / "Library" / "Application Support" / "Firefox" / "Profiles")
    roots.append(home / ".mozilla" / "firefox")
    dbs = []
    for root in roots:
        if root.is_dir():
            dbs.extend(sorted(root.glob("*/cookies.sqlite"), key=lambda p: p.stat().st_mtime, reverse=True))
    return dbs


def load_cookies_from_firefox(db_path=None):
    _ensure_instaloader()
    candidates = [Path(db_path)] if db_path else _find_firefox_cookie_dbs()
    for candidate in candidates:
        if not candidate.is_file():
            continue
        with TemporaryDirectory() as tmpdir:
            tmp_db = Path(tmpdir) / "cookies.sqlite"
            shutil.copy2(candidate, tmp_db)
            for suffix in ("-wal", "-shm"):
                sidecar = candidate.with_name(candidate.name + suffix)
                if sidecar.is_file():
                    shutil.copy2(sidecar, tmp_db.with_name(tmp_db.name + suffix))
            conn = sqlite3.connect(str(tmp_db))
            try:
                rows = conn.execute(
                    "SELECT name, value FROM moz_cookies WHERE host LIKE '%instagram.com'"
                ).fetchall()
            finally:
                conn.close()
        cookies = {name: value for name, value in rows if name and value is not None}
        if cookies.get("sessionid"):
            return cookies
    raise InstaloaderException("No logged-in Instagram cookies found in Firefox profiles.")


def load_cookies_from_browser(browser):
    _ensure_instaloader()
    browser = browser.lower()
    if browser not in SUPPORTED_BROWSERS:
        raise InstaloaderException(f"Unsupported browser '{browser}'. Choose from: {', '.join(SUPPORTED_BROWSERS)}.")
    if browser == "firefox":
        return load_cookies_from_firefox()
    try:
        import browser_cookie3  # type: ignore
    except ImportError:
        raise InstaloaderException(
            f"Importing cookies from {browser} requires `browser-cookie3` (pip install browser-cookie3), "
            "or export a Netscape cookies.txt and pass --cookies-file."
        ) from None
    getter = getattr(browser_cookie3, browser, None)
    if getter is None:
        raise InstaloaderException(f"browser-cookie3 does not support '{browser}'.")
    jar = getter(domain_name="instagram.com")
    cookies = {c.name: c.value for c in jar if "instagram.com" in (c.domain or "").lower()}
    if not cookies:
        raise InstaloaderException(f"No instagram.com cookies found in {browser}.")
    return cookies


def zip_path_for(folder):
    """Build sibling .zip path without stripping dots from dotted usernames."""
    folder = Path(folder)
    return folder.parent / f"{folder.name}.zip"


def _iter_files_scandir(root, *, sorted_walk=False, reject_symlinks=False, on_error=None):
    """Yield (Path, stat_result) recursively using os.scandir without extra stat calls."""
    root_path = Path(root)
    if not root_path.is_dir():
        return

    def _walk(current_dir):
        try:
            with os.scandir(current_dir) as it:
                entries = list(it)
        except OSError as exc:
            if on_error is not None:
                on_error(Path(current_dir), exc)
            return
        if sorted_walk:
            entries.sort(key=lambda e: e.name)
        for entry in entries:
            if reject_symlinks and entry.is_symlink():
                raise OSError(f"Unexpected symbolic link in media folder: {Path(entry.path)}")
            try:
                is_dir = entry.is_dir(follow_symlinks=False)
            except OSError as exc:
                if on_error is not None:
                    on_error(Path(entry.path), exc)
                continue
            if is_dir:
                yield from _walk(entry.path)
            else:
                try:
                    is_file = entry.is_file(follow_symlinks=False)
                    if not is_file:
                        continue
                    st = entry.stat(follow_symlinks=False)
                except OSError as exc:
                    if on_error is not None:
                        on_error(Path(entry.path), exc)
                    continue
                yield Path(entry.path), st

    yield from _walk(root_path)


def _is_preview_image(path, match=None):
    """Return True for video preview/thumbnail JPEGs tagged with a trailing 'p' before extension."""
    if path.suffix.lower() not in IMAGE_EXTENSIONS:
        return False
    m = match if match is not None else ITEM_FILE_RE.match(path.name)
    if not m:
        return False
    return (m.group("rest") or "").lower().startswith("p.")


def collect_existing_media_ids(*directories):
    """Collect archived numeric media IDs backed by non-empty media files."""
    ids = set()
    for directory in directories:
        path = Path(directory)
        if not path.is_dir():
            continue
        for entry, st in _iter_files_scandir(path):
            if entry.name.endswith(TEMP_SUFFIXES) or st.st_size <= 0:
                continue
            if entry.suffix.lower() not in MEDIA_EXTENSIONS:
                continue
            m_file = ITEM_FILE_RE.match(entry.name)
            if m_file:
                if _is_preview_image(entry, m_file):
                    continue
                ids.add(int(m_file.group("mediaid")))
            elif entry.parent != path:
                m_dir = CAROUSEL_DIR_RE.match(entry.parent.name)
                if m_dir and not entry.stem.lower().endswith("p"):
                    ids.add(int(m_dir.group("mediaid")))
    return ids


def _move_file(src, dst):
    dst.parent.mkdir(parents=True, exist_ok=True)
    if src.resolve() == dst.resolve():
        return
    os.replace(src, dst)


def _prune_empty_dirs(root):
    if not root.is_dir():
        return
    for path in sorted(root.rglob("*"), reverse=True):
        if path.is_dir():
            try:
                path.rmdir()
            except OSError:
                pass


def _read_profile_metadata(folder):
    for candidate_dir in (folder / SECTION_DIRS["profile"], folder / "profile"):
        if not candidate_dir.is_dir():
            continue
        for pjson in sorted(candidate_dir.rglob("*.json.xz")):
            try:
                with lzma.open(pjson, "rt", encoding="utf-8") as handle:
                    data = json.load(handle)
                node = data.get("node", data)
                if isinstance(node, dict) and node.get("username"):
                    return node
            except Exception:
                continue
    return {}


def _organize_profile_section(folder, profile_obj=None):
    raw_dir = folder / "profile"
    dest_dir = folder / SECTION_DIRS["profile"]
    if raw_dir.is_dir():
        for item in sorted(raw_dir.iterdir()):
            if not item.is_file() or item.name.endswith(".temp"):
                continue
            if item.suffix.lower() in IMAGE_EXTENSIONS:
                _move_file(item, dest_dir / item.name)
            else:
                _move_file(item, dest_dir / "metadata" / item.name)
        _prune_empty_dirs(raw_dir)
        try:
            raw_dir.rmdir()
        except OSError:
            pass

    meta = _read_profile_metadata(folder)
    username = getattr(profile_obj, "username", None) or meta.get("username")
    userid = getattr(profile_obj, "userid", None) or meta.get("id") or meta.get("pk")
    full_name = getattr(profile_obj, "full_name", None) or meta.get("full_name") or ""
    bio = getattr(profile_obj, "biography", None) or meta.get("biography") or ""
    followers = getattr(profile_obj, "followers", None)
    if followers is None:
        followers = meta.get("follower_count") or (meta.get("edge_followed_by") or {}).get("count")
    followees = getattr(profile_obj, "followees", None)
    if followees is None:
        followees = meta.get("following_count") or (meta.get("edge_follow") or {}).get("count")
    mediacount = getattr(profile_obj, "mediacount", None)
    if mediacount is None:
        mediacount = meta.get("media_count") or (meta.get("edge_owner_to_timeline_media") or {}).get("count")
    external_url = getattr(profile_obj, "external_url", None) or meta.get("external_url") or ""

    if username and dest_dir.is_dir():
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
        (dest_dir / "profile_info.txt").write_text("\n".join(lines) + "\n", encoding="utf-8")


def _organize_media_section(raw_dir, dest_dir, allow_carousels=True):
    """Categorize flat Instaloader media files into photos/, videos/, carousels/, thumbnails/, metadata/."""
    if not raw_dir.is_dir():
        return
    groups = {}
    others = []
    for item in sorted(raw_dir.iterdir()):
        if not item.is_file() or item.name.endswith(".temp"):
            continue
        match = ITEM_FILE_RE.match(item.name)
        if not match:
            others.append(item)
            continue
        key = (match.group("date"), match.group("mediaid"))
        groups.setdefault(key, []).append((item, match))

    for (date_prefix, mediaid), entries in sorted(groups.items()):
        has_slides = allow_carousels and any(m.group("slide") is not None for _, m in entries)
        has_video = any(p.suffix.lower() in VIDEO_EXTENSIONS for p, _ in entries)

        if has_slides:
            carousel_dir = dest_dir / "carousels" / f"{date_prefix}_{mediaid}"
            slide_videos = {
                int(m.group("slide"))
                for p, m in entries
                if m.group("slide") is not None and p.suffix.lower() in VIDEO_EXTENSIONS
            }
            for item, match in sorted(entries, key=lambda pair: pair[0].name):
                slide = match.group("slide")
                ext = item.suffix.lower()
                if slide is not None and ext in MEDIA_EXTENSIONS:
                    slide_num = int(slide)
                    if _is_preview_image(item, match) or (ext in IMAGE_EXTENSIONS and slide_num in slide_videos):
                        _move_file(item, dest_dir / "thumbnails" / f"{date_prefix}_{mediaid}_{slide_num:02d}{ext}")
                    else:
                        _move_file(item, carousel_dir / f"{slide_num:02d}{ext}")
                else:
                    _move_file(item, dest_dir / "metadata" / item.name)
        elif has_video:
            for item, _ in sorted(entries, key=lambda pair: pair[0].name):
                ext = item.suffix.lower()
                if ext in VIDEO_EXTENSIONS:
                    _move_file(item, dest_dir / "videos" / item.name)
                elif ext in IMAGE_EXTENSIONS:
                    _move_file(item, dest_dir / "thumbnails" / item.name)
                else:
                    _move_file(item, dest_dir / "metadata" / item.name)
        else:
            for item, match in sorted(entries, key=lambda pair: pair[0].name):
                ext = item.suffix.lower()
                if _is_preview_image(item, match):
                    _move_file(item, dest_dir / "thumbnails" / item.name)
                elif ext in IMAGE_EXTENSIONS:
                    _move_file(item, dest_dir / "photos" / item.name)
                else:
                    _move_file(item, dest_dir / "metadata" / item.name)

    for item in others:
        ext = item.suffix.lower()
        if ext in VIDEO_EXTENSIONS:
            _move_file(item, dest_dir / "videos" / item.name)
        elif ext in IMAGE_EXTENSIONS:
            _move_file(item, dest_dir / "photos" / item.name)
        else:
            _move_file(item, dest_dir / "metadata" / item.name)

    _prune_empty_dirs(raw_dir)
    try:
        raw_dir.rmdir()
    except OSError:
        pass


def _organize_highlights_section(folder):
    raw_root = folder / "highlights"
    dest_root = folder / SECTION_DIRS["highlights"]
    if not raw_root.is_dir():
        return
    highlight_dirs = sorted(p for p in raw_root.iterdir() if p.is_dir())
    existing_count = len([p for p in dest_root.iterdir() if p.is_dir()]) if dest_root.is_dir() else 0
    existing_by_id = {}
    if dest_root.is_dir():
        for existing in dest_root.iterdir():
            if existing.is_dir():
                m = HIGHLIGHT_DIR_RE.match(existing.name)
                if m:
                    existing_by_id[m.group("hid")] = existing

    next_index = existing_count + 1
    for hl_dir in highlight_dirs:
        hid = hl_dir.name
        title_file = hl_dir / "title.txt"
        title = title_file.read_text(encoding="utf-8").strip() if title_file.is_file() else ""
        if hid in existing_by_id:
            target_dir = existing_by_id[hid]
        else:
            safe_title = sanitize_label(title, fallback="highlight")
            target_dir = dest_root / f"{next_index:02d}_{safe_title}_{hid}"
            next_index += 1
        target_dir.mkdir(parents=True, exist_ok=True)
        if title_file.is_file():
            _move_file(title_file, target_dir / "title.txt")
        for item in sorted(hl_dir.iterdir()):
            if not item.is_file() or item.name.endswith(".temp"):
                continue
            ext = item.suffix.lower()
            if "cover" in item.name.lower() and ext in IMAGE_EXTENSIONS:
                _move_file(item, target_dir / f"cover{ext}")
            elif ext in VIDEO_EXTENSIONS:
                _move_file(item, target_dir / "videos" / item.name)
            elif ext in IMAGE_EXTENSIONS:
                _move_file(item, target_dir / "photos" / item.name)
            else:
                _move_file(item, target_dir / "metadata" / item.name)
        _prune_empty_dirs(hl_dir)
        try:
            hl_dir.rmdir()
        except OSError:
            pass

    _prune_empty_dirs(raw_root)
    try:
        raw_root.rmdir()
    except OSError:
        pass


def write_index_markdown(folder, profile_obj=None, stats=None):
    """Write a tidy INDEX.md catalog inside the archive folder."""
    if stats is None:
        stats = summarize_folder(folder)
    meta = _read_profile_metadata(folder)
    username = getattr(profile_obj, "username", None) or meta.get("username") or folder.name
    userid = getattr(profile_obj, "userid", None) or meta.get("id") or meta.get("pk") or ""
    title = f"@{username}" if username != folder.name else folder.name
    lines = [
        f"# Instagram Archive: {title}",
        "",
        f"- **Folder:** `{folder.name}`",
    ]
    if userid:
        lines.append(f"- **User ID:** `{userid}`")
    lines.extend([
        f"- **Updated (UTC):** {datetime.now(timezone.utc).strftime('%Y-%m-%d %H:%M:%S UTC')}",
        f"- **Total Media Files:** {stats['total_media']}",
        f"- **Total Size:** {format_bytes(stats['total_bytes'])}",
        "",
        "## Categorized Contents",
        "",
        "| Category | Media Files | Total Files | Size |",
        "| --- | ---: | ---: | ---: |",
    ])
    for section_name, info in sorted(stats["sections"].items()):
        if section_name == "root":
            continue
        lines.append(
            f"| `{section_name}/` | {info['media_files']} | {info['files']} | {format_bytes(info['bytes'])} |"
        )
    lines.append("")
    (folder / "INDEX.md").write_text("\n".join(lines), encoding="utf-8")


def organize_archive(folder, profile_obj=None, write_index=True):
    """Organize an archive folder into numbered, categorized, chronologically ordered directories."""
    folder = Path(folder)
    if not folder.is_dir():
        return folder
    _organize_profile_section(folder, profile_obj=profile_obj)
    _organize_media_section(folder / "posts", folder / SECTION_DIRS["posts"], allow_carousels=True)
    _organize_media_section(folder / "reels", folder / SECTION_DIRS["reels"], allow_carousels=False)
    _organize_media_section(folder / "stories", folder / SECTION_DIRS["stories"], allow_carousels=False)
    _organize_highlights_section(folder)
    _organize_media_section(folder / "tagged", folder / SECTION_DIRS["tagged"], allow_carousels=True)
    _organize_media_section(folder / "igtv", folder / SECTION_DIRS["igtv"], allow_carousels=False)
    _organize_media_section(folder / "saved", folder / SECTION_DIRS["saved"], allow_carousels=True)
    if write_index:
        write_index_markdown(folder, profile_obj=profile_obj)
    return folder


def summarize_folder(folder):
    folder = Path(folder)
    sections = {}
    total_files = 0
    total_media = 0
    total_bytes = 0
    if not folder.is_dir():
        return {"total_files": 0, "total_media": 0, "total_bytes": 0, "sections": {}}
    for path, st in _iter_files_scandir(folder):
        if path.name.endswith(TEMP_SUFFIXES):
            continue
        rel = path.relative_to(folder)
        section = rel.parts[0] if len(rel.parts) > 1 else "root"
        size = st.st_size
        bucket = sections.setdefault(section, {"files": 0, "media_files": 0, "bytes": 0})
        bucket["files"] += 1
        total_files += 1
        if path.suffix.lower() in MEDIA_EXTENSIONS:
            bucket["media_files"] += 1
            total_media += 1
        bucket["bytes"] += size
        total_bytes += size
    return {
        "total_files": total_files,
        "total_media": total_media,
        "total_bytes": total_bytes,
        "sections": sections,
    }


def _is_junction(path):
    fn = getattr(os.path, "isjunction", None)
    if callable(fn):
        try:
            return bool(fn(path))
        except OSError:
            return False
    return False


def _has_non_symlink_dir(path):
    return path.is_dir() and not path.is_symlink() and not _is_junction(path)


def _has_instagram_archive_artifact(entry):
    if (entry / "profile" / "profile_info.txt").is_file() or (entry / "00_profile" / "profile_info.txt").is_file():
        return True
    for candidate_dir in (entry, entry / "profile", entry / "posts", entry / "reels"):
        if not _has_non_symlink_dir(candidate_dir):
            continue
        try:
            with os.scandir(candidate_dir) as it:
                for sub in it:
                    name = sub.name
                    if name.endswith(".json.xz") or "_profile_pic." in name or ITEM_FILE_RE.match(name):
                        return True
        except OSError:
            continue
    return False


def _find_archive_folders(root):
    folders = []
    numbered_dirs = tuple(dict.fromkeys([*SECTION_DIRS.values(), "08_reposts"]))
    for entry in sorted(root.iterdir()):
        if not _has_non_symlink_dir(entry):
            continue
        index_file = entry / "INDEX.md"
        has_reelvault_index = False
        if index_file.is_file() and not index_file.is_symlink():
            try:
                with open(index_file, "r", encoding="utf-8", errors="ignore") as fh:
                    first_line = fh.read(128)
                has_reelvault_index = first_line.lstrip("\ufeff").startswith("# Instagram Archive:")
            except OSError:
                has_reelvault_index = False

        has_numbered_section = any(_has_non_symlink_dir(entry / sec_dir) for sec_dir in numbered_dirs)
        has_sibling_artifact = any(
            (root / f"{entry.name}{suffix}").is_file()
            for suffix in (".reelvault.sqlite3", ".reelvault.state.json", ".manifest.json")
        )
        has_legacy_marker = (
            entry.name.startswith("instagram-")
            or _has_non_symlink_dir(entry / "profile")
            or _has_non_symlink_dir(entry / "posts")
        )
        if has_reelvault_index or has_numbered_section or has_sibling_artifact or (
            has_legacy_marker and _has_instagram_archive_artifact(entry)
        ):
            folders.append(entry)
    return folders


def _is_corrupt_json_xz(item):
    rel, path = item
    try:
        with lzma.open(path, "rt", encoding="utf-8") as handle:
            json.load(handle)
        return None
    except Exception:
        return rel


def audit_archive_folder(folder, verify_json=True):
    folder = Path(folder)
    sections = {}
    total_files = 0
    total_media = 0
    total_bytes = 0
    zero_byte_files = []
    temp_files = []
    corrupt_json_files = []
    unreadable_paths = []
    json_xz_items = []
    latest_mtime = 0.0

    def _on_scan_error(err_path, exc):
        try:
            rel_err = str(err_path.relative_to(folder))
        except ValueError:
            rel_err = str(err_path)
        unreadable_paths.append(f"{rel_err}: {exc.strerror or type(exc).__name__}")

    for path, st in _iter_files_scandir(folder, on_error=_on_scan_error):
        latest_mtime = max(latest_mtime, st.st_mtime)
        rel_path = path.relative_to(folder)
        rel = str(rel_path)
        if path.name.endswith(TEMP_SUFFIXES):
            if path.name.endswith(".temp"):
                temp_files.append(rel)
            continue

        section = rel_path.parts[0] if len(rel_path.parts) > 1 else "root"
        size = st.st_size
        bucket = sections.setdefault(section, {"files": 0, "media_files": 0, "bytes": 0})
        bucket["files"] += 1
        total_files += 1
        if path.suffix.lower() in MEDIA_EXTENSIONS:
            bucket["media_files"] += 1
            total_media += 1
        bucket["bytes"] += size
        total_bytes += size

        if size == 0:
            zero_byte_files.append(rel)
            continue
        if verify_json and path.name.endswith(".json.xz"):
            json_xz_items.append((rel, path))

    if verify_json and json_xz_items:
        if len(json_xz_items) >= 8:
            workers = min(4, os.cpu_count() or 2)
            with ThreadPoolExecutor(max_workers=workers) as pool:
                corrupt_json_files = sorted(res for res in pool.map(_is_corrupt_json_xz, json_xz_items) if res is not None)
        else:
            corrupt_json_files = sorted(res for res in map(_is_corrupt_json_xz, json_xz_items) if res is not None)

    stats = {
        "total_files": total_files,
        "total_media": total_media,
        "total_bytes": total_bytes,
        "sections": sections,
    }
    meta = _read_profile_metadata(folder)
    username = meta.get("username")
    zip_path = zip_path_for(folder)
    manifest_path = folder.parent / f"{folder.name}.manifest.json"
    return {
        "folder": folder.name,
        "path": str(folder),
        "username": username,
        "stats": stats,
        "has_zip": zip_path.is_file(),
        "has_manifest": manifest_path.is_file(),
        "latest_mtime": datetime.fromtimestamp(latest_mtime).isoformat(timespec="seconds") if latest_mtime else None,
        "zero_byte_files": zero_byte_files,
        "temp_files": temp_files,
        "corrupt_json_files": corrupt_json_files,
        "unreadable_paths": unreadable_paths,
        "healthy": not zero_byte_files and not corrupt_json_files and not unreadable_paths,
    }


def run_audit(output_dir, clean_temp=False):
    root = Path(output_dir).expanduser().resolve()
    if not root.is_dir():
        print(f"Archive directory not found: {root}", file=sys.stderr)
        return 1
    folders = _find_archive_folders(root)
    if not folders:
        print(f"No Instagram archive folders found in {root}.")
        return 0
    unhealthy = 0
    cleaned = 0
    for folder in folders:
        report = audit_archive_folder(folder)
        if clean_temp and report["temp_files"]:
            for rel in report["temp_files"]:
                cand = folder / rel
                if not cand.is_symlink():
                    cand.unlink(missing_ok=True)
                    cleaned += 1
            report["temp_files"] = []
        stats = report["stats"]
        label = f"@{report['username']}" if report["username"] else report["folder"]
        section_summary = ", ".join(
            f"{sec}={info['media_files']}" for sec, info in sorted(stats["sections"].items()) if info["media_files"]
        ) or "no media"
        flags = []
        if report["has_zip"]:
            flags.append("ZIP")
        if report["has_manifest"]:
            flags.append("MANIFEST")
        if report["temp_files"]:
            flags.append(f"{len(report['temp_files'])} .temp")
        if report["zero_byte_files"]:
            flags.append(f"{len(report['zero_byte_files'])} 0-byte")
        if report["corrupt_json_files"]:
            flags.append(f"{len(report['corrupt_json_files'])} corrupt-json")
        if report.get("unreadable_paths"):
            flags.append(f"{len(report['unreadable_paths'])} unreadable")
        status = "OK" if report["healthy"] else "ISSUES"
        if not report["healthy"]:
            unhealthy += 1
        flag_text = f" [{' | '.join(flags)}]" if flags else ""
        print(
            f"[{status}] {label} ({report['folder']}): {stats['total_media']} media, "
            f"{format_bytes(stats['total_bytes'])} ({section_summary}), "
            f"last={report['latest_mtime'] or '-'}{flag_text}"
        )
    if cleaned:
        print(f"Cleaned {cleaned} leftover .temp file(s).")
    return 1 if unhealthy else 0


def run_organize_existing(output_dir):
    root = Path(output_dir).expanduser().resolve()
    if not root.is_dir():
        print(f"Archive directory not found: {root}", file=sys.stderr)
        return 1
    folders = _find_archive_folders(root)
    if not folders:
        print(f"No Instagram archive folders found in {root}.")
        return 0
    for folder in folders:
        organize_archive(folder)
        stats = summarize_folder(folder)
        print(f"Organized {folder.name}: {stats['total_media']} media ({format_bytes(stats['total_bytes'])})")
    return 0


def write_manifest(folder, payload):
    manifest_path = folder.parent / f"{folder.name}.manifest.json"
    temporary = None
    try:
        with NamedTemporaryFile("w", dir=folder.parent, suffix=".manifest.part", encoding="utf-8", delete=False) as file:
            temporary = Path(file.name)
            json.dump(payload, file, indent=2, sort_keys=True)
            file.write("\n")
            file.flush()
        os.replace(temporary, manifest_path)
    finally:
        if temporary is not None:
            temporary.unlink(missing_ok=True)
    return manifest_path


def write_archive(folder, progress_cb=None):
    folder = Path(folder)
    destination = zip_path_for(folder)
    files_to_pack = []
    total_bytes = 0

    def _raise_scan_error(_path, err):
        raise err

    for path, st in _iter_files_scandir(folder, sorted_walk=True, reject_symlinks=True, on_error=_raise_scan_error):
        if not path.name.endswith(TEMP_SUFFIXES):
            arcname = path.relative_to(folder.parent).as_posix()
            files_to_pack.append((path, arcname, st.st_size))
            total_bytes += st.st_size

    temporary = None
    try:
        with NamedTemporaryFile(dir=folder.parent, suffix=".zip.part", delete=False) as file:
            temporary = Path(file.name)
        bytes_done = 0
        chunk_size = 1048576  # 1 MiB streaming buffer
        with ZipFile(temporary, "w", compression=ZIP_STORED, allowZip64=True) as archive:
            for path, arcname, size in files_to_pack:
                zinfo = ZipInfo.from_file(path, arcname)
                zinfo.compress_type = ZIP_STORED
                with open(path, "rb", buffering=chunk_size) as src, archive.open(zinfo, "w") as dst:
                    while True:
                        chunk = src.read(chunk_size)
                        if not chunk:
                            break
                        dst.write(chunk)
                        if progress_cb is not None:
                            bytes_done += len(chunk)
                            progress_cb(path.name, len(chunk), bytes_done, total_bytes)
                if progress_cb is not None and size == 0:
                    progress_cb(path.name, 0, bytes_done, total_bytes)
        os.replace(temporary, destination)
    finally:
        if temporary is not None:
            temporary.unlink(missing_ok=True)
    return destination


def authenticate_loader(loader, args):
    _ensure_instaloader()
    cookies_file = getattr(args, "cookies_file", None)
    cookies_browser = getattr(args, "cookies_from_browser", None)
    sessionfile = getattr(args, "sessionfile", None)

    if cookies_file is not None or cookies_browser is not None:
        cookies = (
            load_cookies_from_netscape(cookies_file)
            if cookies_file is not None
            else load_cookies_from_browser(cookies_browser)
        )
        loader.context._session.cookies.update(cookies)
        detected = (loader.test_login() or "").lower()
        if not detected:
            raise InstaloaderException("Imported cookies are expired or not logged in to Instagram.")
        if args.login and detected != args.login:
            raise InstaloaderException(f"Imported cookies belong to @{detected}, not @{args.login}.")
        loader.context.username = detected
        args.login = detected
        if getattr(args, "save_session", False):
            if sessionfile is not None:
                loader.save_session_to_file(str(sessionfile))
            else:
                loader.save_session_to_file()
        return

    if not args.login:
        return
    try:
        if sessionfile is not None:
            loader.load_session_from_file(args.login, str(sessionfile))
        else:
            loader.load_session_from_file(args.login)
    except (EOFError, UnpicklingError):
        raise InstaloaderException("Saved Instaloader session is corrupt. Create a new session.") from None
    except FileNotFoundError:
        if not sys.stdin.isatty():
            raise InstaloaderException("No saved login session. Run in an interactive terminal.") from None
        loader.interactive_login(args.login)
        if getattr(args, "save_session", False):
            if sessionfile is not None:
                loader.save_session_to_file(str(sessionfile))
            else:
                loader.save_session_to_file()
    if (loader.test_login() or "").lower() != args.login:
        raise InstaloaderException("Login session is invalid or belongs to another account.")


def _make_loader(args):
    _ensure_instaloader()
    delay = float(getattr(args, "delay", 0.0) or 0.0)
    kwargs = {
        "filename_pattern": "{date_utc}_{mediaid}",
        "sanitize_paths": True,
        "resume_prefix": "iterator" if getattr(args, "resume", False) else None,
        "fatal_status_codes": [429],
    }
    if getattr(args, "comments", False):
        kwargs["download_comments"] = True
    if getattr(args, "geotags", False):
        kwargs["download_geotags"] = True
    if getattr(args, "no_thumbnails", False):
        kwargs["download_video_thumbnails"] = False
    if delay > 0.0:
        kwargs["rate_controller"] = lambda ctx: PacedRateController(ctx, min_delay=delay)
    return ArchiveLoader(**kwargs)


def _build_post_filter(args, skip_ids=None):
    until_dt = getattr(args, "until", None)
    only_videos = bool(getattr(args, "only_videos", False))
    only_photos = bool(getattr(args, "only_photos", False))
    checks = []
    if skip_ids:
        checks.append(lambda post, seen=skip_ids: post.mediaid not in seen)
    if until_dt is not None:
        checks.append(lambda post, cutoff=until_dt: post.date_utc <= cutoff)
    if only_videos:
        checks.append(lambda post: bool(post.is_video))
    elif only_photos:
        checks.append(lambda post: not bool(post.is_video))
    if not checks:
        return None
    if len(checks) == 1:
        return checks[0]
    return lambda post: all(check(post) for check in checks)


def _resolve_profile_folder(output_root, profile, mode, flat_layout=False):
    """Use a clean username folder by default, or reuse an existing legacy folder if present."""
    if flat_layout:
        return output_root / f"instagram-{profile.userid}-{mode}"
    safe_user = sanitize_label(profile.username, fallback=f"user_{profile.userid}")
    tidy_folder = output_root / safe_user
    legacy_folder = output_root / f"instagram-{profile.userid}-{mode}"
    if legacy_folder.is_dir() and not tidy_folder.exists():
        return legacy_folder
    return tidy_folder


def _archive_single_media(loader, target, args, post_obj=None):
    _ensure_instaloader()
    post = post_obj if post_obj is not None else Post.from_shortcode(loader.context, target.shortcode)
    if getattr(args, "dry_run", False):
        kind = "video" if post.is_video else "photo/carousel"
        print(f"[DRY RUN] {target.kind} {post.shortcode} (mediaid={post.mediaid}, type={kind}, date={post.date_utc})")
        return None
    mode = "authenticated" if args.login else "public"
    folder = args.output.resolve() / f"media_{target.kind}_{post.shortcode}"
    if folder.is_symlink() or getattr(folder, "is_junction", lambda: False)():
        raise OSError(f"Media folder must be a regular directory: {folder}")
    folder.mkdir(parents=True, exist_ok=True)
    base = str(folder).replace("{", "{{").replace("}", "}}")
    started_at = datetime.now(timezone.utc).isoformat()
    t0 = time.monotonic()
    print(f"Saving {target.kind} {post.shortcode} to {folder}", flush=True)
    loader.dirname_pattern = base + "/{target}"
    loader.download_post(post, target.kind)
    if loader.context.has_stored_errors:
        raise InstaloaderException(f"Download reported errors. Files retained in {folder}. Rerun to retry.")
    if not getattr(args, "flat", False):
        _organize_media_section(folder / target.kind, folder / f"01_{target.kind}", allow_carousels=True)
        stats = summarize_folder(folder)
        write_index_markdown(folder, stats=stats)
    else:
        stats = summarize_folder(folder)
    destination = folder if getattr(args, "no_zip", False) else write_archive(folder)
    elapsed = time.monotonic() - t0
    print(
        f"Summary [{post.shortcode}]: {stats['total_media']} media ({format_bytes(stats['total_bytes'])}) in {elapsed:.1f}s",
        flush=True,
    )
    if getattr(args, "manifest", False):
        write_manifest(folder, {
            "schema_version": 1,
            "kind": target.kind,
            "shortcode": post.shortcode,
            "mediaid": post.mediaid,
            "mode": mode,
            "started_at": started_at,
            "finished_at": datetime.now(timezone.utc).isoformat(),
            "complete": True,
            "stats": stats,
            "output": str(destination),
        })
    return destination


def _archive_profile(loader, target, args):
    _ensure_instaloader()
    fast_update = bool(getattr(args, "fast_update", False))
    dedupe_reels = bool(getattr(args, "dedupe_reels", False))
    allow_private = bool(getattr(args, "allow_private", False))
    explicit_include = getattr(args, "include", None) is not None
    flat_layout = bool(getattr(args, "flat", False))
    since_dt = getattr(args, "since", None)
    max_count = getattr(args, "max_count", None)

    if isinstance(target, int):
        profile = Profile.from_id(loader.context, target)
    else:
        profile = Profile.from_username(loader.context, target)

    is_own_account = bool(args.login and profile.username.lower() == args.login)
    sections = resolve_sections(args, is_own_account=is_own_account)

    if profile.is_private and not (args.login and allow_private):
        raise InstaloaderException("This tool supports public profiles only. Use --login --allow-private for authorized private profiles.")
    if profile.is_private and args.login and allow_private and not (profile.followed_by_viewer or is_own_account):
        raise InstaloaderException(f"@{profile.username} is private and not accessible by @{args.login}.")

    if getattr(args, "dry_run", False):
        visibility = "private" if profile.is_private else "public"
        print(
            f"[DRY RUN] @{profile.username} (id={profile.userid}, {visibility}, "
            f"posts={profile.mediacount}, igtv={profile.igtvcount}) -> sections: {', '.join(sections)}"
        )
        return None

    mode = "authenticated" if args.login else "public"
    folder = _resolve_profile_folder(args.output.resolve(), profile, mode, flat_layout=flat_layout)
    if folder.is_symlink() or getattr(folder, "is_junction", lambda: False)():
        raise OSError(f"Media folder must be a regular directory: {folder}")
    folder.mkdir(parents=True, exist_ok=True)
    # Absolute output paths may contain literal braces.
    base = str(folder).replace("{", "{{").replace("}", "}}")
    started_at = datetime.now(timezone.utc).isoformat()
    t0 = time.monotonic()
    completed_sections = []
    print(f"Saving @{profile.username} ({profile.userid}) to {folder}", flush=True)
    if not args.login:
        print("Public download (profile, posts, reels): add --login, --cookies-file, or --cookies-from-browser to also download stories, highlights, tagged posts, IGTV, and highest-quality mobile variants.")

    takewhile_fn = (lambda post, cutoff=since_dt: post.date_utc >= cutoff) if since_dt is not None else None

    def loop_options(section_name, extra_skip_ids=None):
        opts = {}
        if fast_update:
            opts["fast_update"] = True
        if max_count is not None:
            opts["max_count"] = max_count
        if takewhile_fn is not None:
            opts["takewhile"] = takewhile_fn
        skip_ids = set(extra_skip_ids or ())
        if not flat_layout:
            skip_ids.update(collect_existing_media_ids(folder / SECTION_DIRS[section_name]))
        flt = _build_post_filter(args, skip_ids=skip_ids or None)
        if flt is not None:
            opts["post_filter"] = flt
        return opts

    try:
        if "profile" in sections:
            loader.dirname_pattern = base + "/profile"
            loader.download_profiles({profile}, posts=False, raise_errors=True)
            completed_sections.append("profile")

        loader.dirname_pattern = base + "/{target}"

        if "posts" in sections:
            post_kwargs = {"owner_profile": profile, "total_count": profile.mediacount}
            post_kwargs.update(loop_options("posts"))
            loader.posts_download_loop(profile.get_posts(), "posts", **post_kwargs)
            completed_sections.append("posts")

        if "reels" in sections:
            reel_kwargs = {"owner_profile": profile}
            extra_skip = (
                collect_existing_media_ids(folder / "posts", folder / SECTION_DIRS["posts"])
                if dedupe_reels
                else None
            )
            reel_kwargs.update(loop_options("reels", extra_skip_ids=extra_skip))
            loader.posts_download_loop(profile.get_reels(), "reels", **reel_kwargs)
            completed_sections.append("reels")

        if args.login:
            if "stories" in sections:
                loader.download_stories([profile], filename_target="stories")
                completed_sections.append("stories")

            if "highlights" in sections:
                existing_hl_ids = (
                    collect_existing_media_ids(folder / SECTION_DIRS["highlights"])
                    if not flat_layout
                    else set()
                )
                for highlight in loader.get_highlights(profile):
                    hl_target = Path("highlights") / str(highlight.unique_id)
                    directory = folder / hl_target
                    directory.mkdir(parents=True, exist_ok=True)
                    (directory / "title.txt").write_text(highlight.title, encoding="utf-8")
                    with loader.context.error_catcher(f"Highlight {highlight.unique_id} cover"):
                        loader.download_highlight_cover(highlight, hl_target)
                    for item in highlight.get_items():
                        if item.mediaid in existing_hl_ids:
                            continue
                        with loader.context.error_catcher(f"Highlight {highlight.unique_id} item {item.mediaid}"):
                            loader.download_storyitem(item, hl_target)
                completed_sections.append("highlights")

            if "tagged" in sections:
                tagged_kwargs = {"target": "tagged"}
                if fast_update:
                    tagged_kwargs["fast_update"] = True
                skip_ids = collect_existing_media_ids(folder / SECTION_DIRS["tagged"]) if not flat_layout else None
                flt = _build_post_filter(args, skip_ids=skip_ids or None)
                if flt is not None:
                    tagged_kwargs["post_filter"] = flt
                loader.download_tagged(profile, **tagged_kwargs)
                completed_sections.append("tagged")

            if "igtv" in sections and (profile.igtvcount or explicit_include):
                igtv_kwargs = {"owner_profile": profile}
                igtv_kwargs.update(loop_options("igtv"))
                loader.posts_download_loop(profile.get_igtv_posts(), "igtv", **igtv_kwargs)
                completed_sections.append("igtv")

            if "saved" in sections:
                if not is_own_account:
                    raise InstaloaderException("Saved posts can only be downloaded for the logged-in account.")
                saved_kwargs = {"owner_profile": profile}
                saved_kwargs.update(loop_options("saved"))
                loader.posts_download_loop(profile.get_saved_posts(), "saved", **saved_kwargs)
                completed_sections.append("saved")

        if not flat_layout:
            organize_archive(folder, profile_obj=profile)

        if loader.context.has_stored_errors:
            raise InstaloaderException(f"Download reported errors. Files retained in {folder}. Rerun to retry.")

        destination = folder if getattr(args, "no_zip", False) else write_archive(folder)
        stats = summarize_folder(folder)
        elapsed = time.monotonic() - t0
        print(
            f"Summary [@{profile.username}]: {stats['total_media']} media "
            f"({format_bytes(stats['total_bytes'])}) in {elapsed:.1f}s",
            flush=True,
        )
        if getattr(args, "manifest", False):
            write_manifest(folder, {
                "schema_version": 1,
                "kind": "profile",
                "username": profile.username,
                "userid": profile.userid,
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
    except Exception as error:
        if not flat_layout and folder.is_dir():
            # Keep whatever was downloaded so far tidy and organized even on interruption/rate-limit.
            organize_archive(folder, profile_obj=profile)
        if getattr(args, "manifest", False):
            write_manifest(folder, {
                "schema_version": 1,
                "kind": "profile",
                "username": profile.username,
                "userid": profile.userid,
                "mode": mode,
                "started_at": started_at,
                "finished_at": datetime.now(timezone.utc).isoformat(),
                "complete": False,
                "sections_requested": sections,
                "sections_completed": completed_sections,
                "stats": summarize_folder(folder),
                "error": str(error),
            })
        raise


def _clear_stored_errors(loader):
    error_log = getattr(getattr(loader, "context", None), "error_log", None)
    if isinstance(error_log, list):
        error_log.clear()


def _run_with_retries(func, retries, retry_wait, label, on_retry=None):
    _ensure_instaloader()
    attempts = max(1, int(retries) + 1)
    for attempt in range(1, attempts + 1):
        try:
            return func()
        except (AbortDownloadException, InstaloaderException) as error:
            if attempt >= attempts:
                raise
            if on_retry is not None:
                on_retry()
            wait = max(1.0, float(retry_wait) * (2 ** (attempt - 1))) * random.uniform(0.9, 1.1)
            print(
                f"[{label}] attempt {attempt}/{attempts} failed ({error}); retrying in {wait:.0f}s...",
                file=sys.stderr,
                flush=True,
            )
            time.sleep(wait)


def download(args):
    _ensure_instaloader()
    targets = getattr(args, "targets", None)
    if not targets:
        targets = [args.profile]
    retries = getattr(args, "retries", 0) or 0
    retry_wait = getattr(args, "retry_wait", 60.0) or 60.0

    with _make_loader(args) as loader:
        authenticate_loader(loader, args)
        clear_errors = lambda: _clear_stored_errors(loader)
        if len(targets) == 1:
            target = targets[0]
            if isinstance(target, MediaTarget):
                return _run_with_retries(
                    lambda: _archive_single_media(loader, target, args),
                    retries=retries,
                    retry_wait=retry_wait,
                    label=target.shortcode,
                    on_retry=clear_errors,
                )
            return _run_with_retries(
                lambda: _archive_profile(loader, target, args),
                retries=retries,
                retry_wait=retry_wait,
                label=str(target),
                on_retry=clear_errors,
            )

        results = []
        failures = []
        for index, target in enumerate(targets, start=1):
            label = target.shortcode if isinstance(target, MediaTarget) else str(target)
            print(f"=== [{index}/{len(targets)}] Archiving {label} ===", flush=True)
            try:
                if isinstance(target, MediaTarget):
                    dest = _run_with_retries(
                        lambda t=target: _archive_single_media(loader, t, args),
                        retries=retries,
                        retry_wait=retry_wait,
                        label=label,
                        on_retry=clear_errors,
                    )
                else:
                    dest = _run_with_retries(
                        lambda t=target: _archive_profile(loader, t, args),
                        retries=retries,
                        retry_wait=retry_wait,
                        label=label,
                        on_retry=clear_errors,
                    )
                results.append((label, dest))
                if dest is not None:
                    print(f"Saved: {dest}", flush=True)
            except (AbortDownloadException, InstaloaderException, OSError, ValueError, KeyError) as error:
                failures.append((label, str(error)))
                print(f"Failed [{label}]: {error}", file=sys.stderr, flush=True)
                clear_errors()
        if failures:
            summary = "; ".join(f"{label}: {msg}" for label, msg in failures)
            raise InstaloaderException(f"{len(failures)}/{len(targets)} target(s) failed ({summary})")
        return results


def build_parser():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "targets",
        nargs="*",
        type=parse_target,
        help="One or more @handles, numeric profile IDs, profile links, or post/Reel/TV links",
    )
    parser.add_argument("--from-file", type=Path, help="Text file with one target per line (# comments ignored)")
    parser.add_argument("--login", type=parse_handle, help="Instagram username for authenticated downloads")
    parser.add_argument("--sessionfile", type=Path, help="Path to an Instaloader session file")
    parser.add_argument("--save-session", action="store_true", help="Save a new login/cookie session to disk")
    parser.add_argument("--cookies-file", type=Path, help="Netscape cookies.txt exported from your browser")
    parser.add_argument(
        "--cookies-from-browser",
        choices=SUPPORTED_BROWSERS,
        help="Import Instagram login cookies from a local browser (firefox works out of the box)",
    )
    parser.add_argument("--output", type=Path, help="Output destination folder (default: instagram-archives)")
    parser.add_argument(
        "--include",
        type=parse_sections,
        help=f"Comma-separated sections to download ({', '.join(ALL_SECTIONS)}, all)",
    )
    parser.add_argument(
        "--exclude",
        type=parse_sections,
        help=f"Comma-separated sections to skip ({', '.join(ALL_SECTIONS)})",
    )
    parser.add_argument("--since", type=parse_since, help="Only download items on/after UTC date (YYYY-MM-DD)")
    parser.add_argument("--until", type=parse_until, help="Only download items on/before UTC date (YYYY-MM-DD)")
    parser.add_argument("--max-count", type=int, help="Maximum items to download per section")
    media_group = parser.add_mutually_exclusive_group()
    media_group.add_argument("--only-videos", action="store_true", help="Only download video posts/Reels")
    media_group.add_argument("--only-photos", action="store_true", help="Only download photo/non-video posts")
    parser.add_argument("--allow-private", action="store_true", help="Allow archiving authorized private profiles with --login")
    parser.add_argument("--fast-update", action="store_true", help="Stop scanning once already-downloaded items are reached")
    parser.add_argument("--resume", action="store_true", help="Save/resume Instaloader pagination iterators across interrupted runs")
    parser.add_argument("--dedupe-reels", action="store_true", help="Skip downloading Reels already archived in posts")
    parser.add_argument("--comments", action="store_true", help="Download post comments JSON")
    parser.add_argument("--geotags", action="store_true", help="Download post location geotags")
    parser.add_argument("--no-thumbnails", action="store_true", help="Skip downloading .jpg video thumbnails")
    parser.add_argument("--no-zip", action="store_true", help="Keep folder output without creating a duplicate .zip")
    parser.add_argument("--flat", action="store_true", help="Keep legacy flat Instaloader folder layout instead of categorized folders")
    parser.add_argument("--manifest", action="store_true", help="Write a sibling .manifest.json summary file")
    parser.add_argument("--dry-run", action="store_true", help="Inspect targets and planned sections without downloading")
    parser.add_argument("--audit", action="store_true", help="Audit existing archives in --output for completeness and corrupt files")
    parser.add_argument("--clean-temp", action="store_true", help="With --audit, delete leftover .temp files")
    parser.add_argument("--organize", action="store_true", help="Organize existing archive folders in --output into the tidy categorized layout")
    parser.add_argument("--retries", type=int, default=0, help="Automatic retries per target on transient/429 errors (default: 0)")
    parser.add_argument("--retry-wait", type=float, default=60.0, help="Base backoff seconds between retries (default: 60)")
    parser.add_argument("--delay", type=float, default=0.0, help="Minimum jittered delay in seconds between API queries")
    return parser


def main(argv=None):
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        args.output = (args.output or Path("instagram-archives")).expanduser()
        if args.organize:
            return run_organize_existing(args.output)
        if args.audit:
            return run_audit(args.output, clean_temp=args.clean_temp)
        if args.cookies_file is not None and args.cookies_from_browser is not None:
            parser.error("Use either --cookies-file or --cookies-from-browser, not both.")
        if args.max_count is not None and args.max_count <= 0:
            parser.error("--max-count must be positive.")
        if args.since and args.until and args.since > args.until:
            parser.error("--since must be on or before --until.")
        targets = list(args.targets)
        if args.from_file is not None:
            targets.extend(load_targets_from_file(args.from_file))
        if not targets:
            if "--output" not in (argv if argv is not None else sys.argv[1:]):
                entered = input("ZIP destination folder [instagram-archives]: ").strip().strip('"')
                args.output = Path(entered or "instagram-archives").expanduser()
            targets.append(parse_target(input("Instagram profile, post, or Reel link / @handle / numeric ID: ")))
            if isinstance(targets[0], int) and args.login is None and not args.cookies_file and not args.cookies_from_browser:
                args.login = parse_handle(input("Instagram login username (required for numeric ID lookup): ").strip())
        if any(isinstance(t, int) for t in targets) and not (args.login or args.cookies_file or args.cookies_from_browser):
            parser.error("Numeric profile IDs require --login, --cookies-file, or --cookies-from-browser.")
        if args.retries < 0:
            parser.error("--retries must be 0 or greater.")
        if args.retry_wait < 0 or args.delay < 0:
            parser.error("--retry-wait and --delay must be 0 or greater.")
        args.targets = targets
        args.profile = targets[0]
        destination = download(args)
    except argparse.ArgumentTypeError as error:
        parser.error(str(error))
    except EOFError:
        print("Input ended before all prompts were answered.", file=sys.stderr)
        return 2
    except KeyboardInterrupt:
        print("Interrupted. Rerun to reuse downloaded files.", file=sys.stderr)
        return 130
    except Exception as error:
        is_known = isinstance(error, (OSError, ValueError, KeyError)) or (
            _INSTALOADER_LOADED and isinstance(error, (AbortDownloadException, InstaloaderException))
        )
        if not is_known:
            raise
        print(f"Archive failed: {error}", file=sys.stderr)
        return 1
    if args.dry_run:
        return 0
    if isinstance(destination, list):
        print(f"Archived {len(destination)} target(s).")
    elif getattr(args, "no_zip", False):
        print(f"Folder saved: {destination}")
    else:
        print(f"ZIP saved: {destination}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
