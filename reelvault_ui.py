"""Clean, non-cluttered terminal UI and progress bars for ReelVault.

Rich is imported strictly lazily when rendering in an interactive TTY so CLI
startup stays fast and non-TTY / test outputs remain clean plain text.
"""

from __future__ import annotations

from contextlib import contextmanager
from contextvars import ContextVar
from dataclasses import dataclass
import logging
import os
import sys
import time
from typing import Any, Callable, Iterable, Iterator, Optional


@dataclass(frozen=True)
class Symbols:
    ok: str
    err: str
    warn: str
    down: str
    skip: str
    dot: str
    arrow: str
    ellipsis: str
    verified: str
    bullet_on: str
    bullet_off: str
    use_ascii_box: bool


UNICODE_SYMBOLS = Symbols(
    ok="✓",
    err="✗",
    warn="!",
    down="↓",
    skip="↷",
    dot="•",
    arrow="→",
    ellipsis="…",
    verified="✓",
    bullet_on="●",
    bullet_off="○",
    use_ascii_box=False,
)

ASCII_SYMBOLS = Symbols(
    ok="[OK]",
    err="[ERR]",
    warn="[!]",
    down="dl",
    skip="skip",
    dot="*",
    arrow="->",
    ellipsis="...",
    verified="[verified]",
    bullet_on="*",
    bullet_off="o",
    use_ascii_box=True,
)


@dataclass(frozen=True)
class DoctorCheck:
    name: str
    status: str  # "OK" | "INFO" | "WARN" | "FAIL"
    detail: str
    hint: str = ""


def is_tty(stream: Any = None) -> bool:
    """Dynamically check whether the target stream is an interactive TTY."""
    target = sys.stdout if stream is None else stream
    try:
        return bool(target is not None and target.isatty())
    except Exception:
        return False


def is_color_disabled(no_color_flag: bool = False) -> bool:
    """Check CLI flag and standard environment opt-outs for terminal color."""
    return bool(
        no_color_flag
        or os.environ.get("NO_COLOR")
        or os.environ.get("TERM", "").lower() == "dumb"
    )


def detect_symbols(stream: Any = None) -> Symbols:
    """Choose Unicode or Windows-safe ASCII symbols for the active stream encoding."""
    target = sys.stdout if stream is None else stream
    encoding = getattr(target, "encoding", None) or "utf-8"
    try:
        "✓✗↓↷…•→╭╮╰╯●○".encode(encoding)
        return UNICODE_SYMBOLS
    except (LookupError, UnicodeEncodeError):
        return ASCII_SYMBOLS


def ellipsize_middle(text: str, max_len: int = 28, ellipsis: str = "…") -> str:
    """Shorten long filenames in the middle so extensions stay visible."""
    if max_len <= 0:
        return ""
    if len(text) <= max_len:
        return text
    if max_len <= len(ellipsis) + 2:
        return text[:max_len]
    keep = max_len - len(ellipsis)
    left = keep // 2
    right = keep - left
    return f"{text[:left]}{ellipsis}{text[-right:]}"


def _format_bytes_compact(num_bytes: float) -> str:
    value = float(max(0.0, num_bytes))
    for unit in ("B", "KB", "MB", "GB", "TB"):
        if value < 1024.0 or unit == "TB":
            return f"{int(value)} B" if unit == "B" else f"{value:.1f} {unit}"
        value /= 1024.0
    return f"{int(num_bytes)} B"


def _format_duration_compact(seconds: float) -> str:
    secs = max(0, int(seconds))
    mins, rem = divmod(secs, 60)
    hours, mins = divmod(mins, 60)
    if hours:
        return f"{hours:d}:{mins:02d}:{rem:02d}"
    return f"{mins:02d}:{rem:02d}"


def _import_rich() -> Optional[dict[str, Any]]:
    """Lazily import Rich components; return None if Rich is unavailable."""
    try:
        from rich import box
        from rich.console import Console
        from rich.markup import escape
        from rich.panel import Panel
        from rich.progress import (
            BarColumn,
            DownloadColumn,
            Progress,
            ProgressColumn,
            SpinnerColumn,
            TextColumn,
            TimeElapsedColumn,
            TimeRemainingColumn,
            TransferSpeedColumn,
        )
        from rich.rule import Rule
        from rich.table import Table
        from rich.text import Text
        from rich.theme import Theme
    except ImportError:
        return None
    return {
        "box": box,
        "Console": Console,
        "escape": escape,
        "Panel": Panel,
        "Progress": Progress,
        "ProgressColumn": ProgressColumn,
        "SpinnerColumn": SpinnerColumn,
        "TextColumn": TextColumn,
        "BarColumn": BarColumn,
        "DownloadColumn": DownloadColumn,
        "TransferSpeedColumn": TransferSpeedColumn,
        "TimeElapsedColumn": TimeElapsedColumn,
        "TimeRemainingColumn": TimeRemainingColumn,
        "Rule": Rule,
        "Table": Table,
        "Text": Text,
        "Theme": Theme,
    }


def _esc(rich_mod: Optional[dict[str, Any]], value: Any) -> str:
    text = "" if value is None else str(value)
    if rich_mod is not None and "escape" in rich_mod:
        return rich_mod["escape"](text)
    return text.replace("[", "\\[")


class GalleryDLProgressAdapter:
    """Drop-in 4-method DownloadJob.out adapter routing progress to DownloadProgressTracker."""

    def __init__(self, tracker: "DownloadProgressTracker", section: str) -> None:
        self._tracker = tracker
        self._section = section

    def start(self, path: str) -> None:
        self._tracker.on_file_start(self._section, os.path.basename(path or ""))

    def progress(
        self,
        bytes_total: Optional[int],
        bytes_downloaded: int,
        bytes_per_second: int,
    ) -> None:
        self._tracker.on_file_progress(bytes_total, bytes_downloaded, bytes_per_second)

    def success(self, path: str) -> None:
        self._tracker.on_file_success(self._section, os.path.basename(path or ""))

    def skip(self, path: str) -> None:
        self._tracker.on_file_skip(self._section, os.path.basename(path or ""))


class DownloadProgressTracker:
    """Tracks overall section progress and active file byte progress without bar tearing."""

    def __init__(
        self,
        ui: "ReelVaultUI",
        username: str,
        sections: list[str],
        *,
        progress: Any = None,
        overall_task: Any = None,
        file_task: Any = None,
    ) -> None:
        self.ui = ui
        self.username = username
        self.sections = list(sections)
        self.total_sections = max(1, len(self.sections))
        self.completed_sections = 0
        self.current_section = ""
        self.downloaded = 0
        self.skipped = 0
        self.current_file = ""
        self.current_speed = 0
        self.started_at = time.monotonic()
        self._progress = progress
        self._overall_task = overall_task
        self._file_task = file_task

    def make_gdl_output(self, section: str) -> GalleryDLProgressAdapter:
        return GalleryDLProgressAdapter(self, section)

    def _refresh_overall_description(self) -> None:
        if self._progress is None or self._overall_task is None:
            return
        sec_label = _esc(self.ui._rich_mod, self.current_section or "done")
        self._progress.update(
            self._overall_task,
            description=f"[bold cyan]Overall[/bold cyan]  [dim]{sec_label:<10}[/dim]",
            downloaded=self.downloaded,
            skipped=self.skipped,
        )

    def start_section(self, section: str, engine: str) -> None:
        self.current_section = section
        self.current_file = ""
        self.current_speed = 0
        if self._progress is not None and self._file_task is not None:
            self._refresh_overall_description()
            sec_esc = _esc(self.ui._rich_mod, f"{section:<10}")
            eng_esc = _esc(self.ui._rich_mod, engine)
            self._progress.update(
                self._file_task,
                description=f"[magenta]{sec_esc}[/magenta] [dim]fetching via {eng_esc}{self.ui.symbols.ellipsis}[/dim]",
                total=None,
                completed=0,
                speed=0,
                is_overall=False,
            )
            return
        if not self.ui.quiet:
            print(f" -> [{section}] fetching via {engine}...", flush=True)

    def finish_section(self, section: str) -> None:
        self.completed_sections += 1
        if self._progress is not None and self._overall_task is not None:
            self._progress.update(
                self._overall_task,
                completed=min(self.completed_sections, self.total_sections),
                downloaded=self.downloaded,
                skipped=self.skipped,
            )
            self._refresh_overall_description()

    def on_file_start(self, section: str, filename: str) -> None:
        self.current_file = filename
        self.current_speed = 0
        if self._progress is not None and self._file_task is not None:
            short = _esc(
                self.ui._rich_mod,
                ellipsize_middle(filename or "media", max_len=30, ellipsis=self.ui.symbols.ellipsis),
            )
            sec_esc = _esc(self.ui._rich_mod, f"{section:<10}")
            self._progress.update(
                self._file_task,
                description=f"[magenta]{sec_esc}[/magenta] {short}",
                total=None,
                completed=0,
                speed=0,
                is_overall=False,
            )

    def on_file_progress(
        self,
        bytes_total: Optional[int],
        bytes_downloaded: int,
        bytes_per_second: int,
    ) -> None:
        self.current_speed = int(bytes_per_second or 0)
        if self._progress is not None and self._file_task is not None:
            self._progress.update(
                self._file_task,
                total=int(bytes_total) if bytes_total is not None and bytes_total > 0 else None,
                completed=max(0, int(bytes_downloaded or 0)),
                speed=self.current_speed,
                is_overall=False,
            )

    def on_file_success(self, section: str, filename: str) -> None:
        self.downloaded += 1
        if self._progress is not None and self._overall_task is not None:
            self._progress.update(self._overall_task, downloaded=self.downloaded, skipped=self.skipped)
            if self._file_task is not None:
                short = _esc(
                    self.ui._rich_mod,
                    ellipsize_middle(filename or "saved", max_len=30, ellipsis=self.ui.symbols.ellipsis),
                )
                sec_esc = _esc(self.ui._rich_mod, f"{section:<10}")
                self._progress.update(
                    self._file_task,
                    description=f"[magenta]{sec_esc}[/magenta] [green]{self.ui.symbols.ok}[/green] {short}",
                    speed=0,
                    is_overall=False,
                )
        if self.ui.verbose and filename:
            self.log(f"  {self.ui.symbols.ok} [{section}] {filename}", style="bold green")

    def on_file_skip(self, section: str, filename: str) -> None:
        self.skipped += 1
        if self._progress is not None and self._overall_task is not None:
            self._progress.update(self._overall_task, downloaded=self.downloaded, skipped=self.skipped)
        if self.ui.verbose and filename:
            self.log(f"  {self.ui.symbols.skip} [{section}] skipped {filename}", style="dim")

    def log(self, message: str, *, style: str = "", stderr: bool = False) -> None:
        if self.ui.quiet and style != "bold red":
            return
        if self._progress is not None:
            if style:
                self._progress.console.print(message, style=style, highlight=False, markup=False)
            else:
                self._progress.console.print(message, highlight=False, markup=False)
            return
        stream = sys.stderr if stderr else sys.stdout
        print(message, file=stream, flush=True)


class ReelVaultUI:
    """Unified UI facade supporting Rich TTY rendering and exact plain-text fallback."""

    def __init__(
        self,
        *,
        quiet: bool = False,
        verbose: bool = False,
        no_color: bool = False,
        _console: Any = None,
        _err_console: Any = None,
        _force_rich: Optional[bool] = None,
    ) -> None:
        self.quiet = bool(quiet)
        self.verbose = bool(verbose)
        self.no_color_flag = bool(no_color)
        self._injected_console = _console
        self._injected_err_console = _err_console
        self._force_rich = _force_rich
        self._active_tracker: Optional[DownloadProgressTracker] = None

    @property
    def _rich_mod(self) -> Optional[dict[str, Any]]:
        return _import_rich() if self.rich_enabled else None

    @property
    def no_color(self) -> bool:
        return is_color_disabled(self.no_color_flag)

    @property
    def symbols(self) -> Symbols:
        stream = getattr(self._injected_console, "file", None) if self._injected_console is not None else sys.stdout
        return detect_symbols(stream)

    @property
    def rich_enabled(self) -> bool:
        if self.quiet:
            return False
        if self._force_rich is not None:
            return bool(self._force_rich) and (_import_rich() is not None)
        if not (is_tty(sys.stdout) and is_tty(sys.stderr)):
            return False
        return _import_rich() is not None

    def _make_theme(self, rich_mod: dict[str, Any]) -> Any:
        return rich_mod["Theme"](
            {
                "brand": "bold cyan",
                "accent": "bright_magenta",
                "success": "bold green",
                "warning": "bold yellow",
                "error": "bold red",
                "muted": "dim",
            }
        )

    def get_console(self, *, stderr: bool = False) -> Any:
        if stderr and self._injected_err_console is not None:
            return self._injected_err_console
        if not stderr and self._injected_console is not None:
            return self._injected_console
        rich_mod = _import_rich()
        if rich_mod is None:
            return None
        return rich_mod["Console"](
            stderr=stderr,
            theme=self._make_theme(rich_mod),
            no_color=self.no_color,
            highlight=False,
            soft_wrap=True,
        )

    def _box(self, rich_mod: dict[str, Any], *, simple: bool = False) -> Any:
        if self.symbols.use_ascii_box:
            return rich_mod["box"].ASCII
        return rich_mod["box"].SIMPLE_HEAVY if simple else rich_mod["box"].ROUNDED

    def _spinner_name(self) -> str:
        return "line" if self.symbols.use_ascii_box else "dots"

    def print_banner(self, version: str, auth_label: str, is_authenticated: bool) -> None:
        if self.quiet or not self.rich_enabled:
            return
        rich_mod = _import_rich()
        console = self.get_console()
        if rich_mod is None or console is None:
            return
        sym = self.symbols
        grid = rich_mod["Table"].grid(expand=True)
        grid.add_column(justify="left", ratio=1)
        grid.add_column(justify="right")
        left = f"[bold cyan]ReelVault[/bold cyan] [dim]v{_esc(rich_mod, version)} {sym.dot} Instagram Archiver[/dim]"
        if is_authenticated:
            right = f"[bold green]{sym.bullet_on} {_esc(rich_mod, auth_label)}[/bold green]"
        else:
            right = f"[bold yellow]{sym.bullet_off} Public mode[/bold yellow]"
        grid.add_row(left, right)
        console.print(grid)
        console.print(rich_mod["Rule"](style="dim"))

    @contextmanager
    def status_spinner(self, initial_msg: str) -> Iterator[Callable[[str], None]]:
        """Display an in-place transient spinner during lookup/pagination."""
        if self.quiet:
            yield lambda _msg: None
            return
        if not self.rich_enabled:
            yield lambda msg: print(f"  {msg}", flush=True)
            return

        rich_mod = _import_rich()
        console = self.get_console()
        if rich_mod is None or console is None:
            yield lambda msg: print(f"  {msg}", flush=True)
            return

        progress = rich_mod["Progress"](
            rich_mod["SpinnerColumn"](spinner_name=self._spinner_name(), style="cyan"),
            rich_mod["TextColumn"]("[cyan]{task.description}[/cyan]"),
            rich_mod["TimeElapsedColumn"](),
            console=console,
            transient=True,
            refresh_per_second=10,
        )
        with progress:
            task_id = progress.add_task(_esc(rich_mod, initial_msg), total=None)

            def _update(msg: str) -> None:
                progress.update(task_id, description=_esc(rich_mod, msg))

            yield _update

    def render_batch_header(self, index: int, total: int, label: str) -> None:
        if self.quiet:
            return
        if not self.rich_enabled:
            print(f"=== [{index}/{total}] {label} ===", flush=True)
            return
        rich_mod = _import_rich()
        console = self.get_console()
        if rich_mod is None or console is None:
            print(f"=== [{index}/{total}] {label} ===", flush=True)
            return
        console.print(rich_mod["Rule"](f"[bold cyan][{index}/{total}] {_esc(rich_mod, label)}[/bold cyan]", style="cyan"))

    def render_profile_summary(
        self,
        summary: Any,
        planned_sections: Optional[list[str]],
        plain_formatter: Callable[[Any, Optional[list[str]]], str],
    ) -> None:
        if self.quiet:
            return
        if not self.rich_enabled:
            print(plain_formatter(summary, planned_sections), flush=True)
            return
        rich_mod = _import_rich()
        console = self.get_console()
        if rich_mod is None or console is None:
            print(plain_formatter(summary, planned_sections), flush=True)
            return

        sym = self.symbols
        border_color = "cyan"
        if summary.is_private:
            border_color = "yellow" if summary.is_accessible else "red"

        if summary.is_private:
            vis_text = (
                "[bold yellow]Private (accessible)[/bold yellow]"
                if summary.is_accessible
                else "[bold red]Private (access restricted)[/bold red]"
            )
        else:
            vis_text = "[bold green]Public[/bold green]"

        followers = f"{summary.followers:,}" if isinstance(summary.followers, int) else "unknown"
        following = f"{summary.followees:,}" if isinstance(summary.followees, int) else "unknown"
        uid = summary.userid if summary.userid is not None else "unknown"

        def _fmt_estimate(est: Any) -> tuple[str, str]:
            val_str = f"{est.value:,}" if isinstance(est.value, int) else "-"
            note_esc = _esc(rich_mod, est.note) if est.note else ""
            if est.precision == "exact":
                note = f" [dim]({note_esc})[/dim]" if note_esc else ""
                return f"[bold]{val_str}[/bold]", f"[green]exact[/green]{note}"
            if est.precision == "partial":
                note = f" [dim]({note_esc})[/dim]" if note_esc else ""
                return f"[bold]{val_str}+[/bold]", f"[yellow]partial[/yellow]{note}"
            note = f" [dim]({note_esc})[/dim]" if note_esc else ""
            return "[dim]-[/dim]", f"[dim]unknown[/dim]{note}"

        metrics = rich_mod["Table"].grid(padding=(0, 2))
        metrics.add_column(style="dim", no_wrap=True)
        metrics.add_column(justify="right", no_wrap=True)
        metrics.add_column()

        if summary.reported_posts_count is not None:
            c_val, c_prec = _fmt_estimate(summary.reported_posts_count)
            metrics.add_row("Instagram reported", c_val, c_prec)
        for label, est in (
            ("Posts (grid)", summary.posts_count),
            ("Reels tab", summary.reels_count),
            ("Videos (incl. carousel)", summary.videos_count),
        ):
            c_val, c_prec = _fmt_estimate(est)
            metrics.add_row(label, c_val, c_prec)

        header = rich_mod["Text"].from_markup(
            f"[dim]ID:[/dim] {uid}  {sym.dot}  {vis_text}  {sym.dot}  "
            f"[dim]Followers:[/dim] {followers}  {sym.dot}  [dim]Following:[/dim] {following}"
        )

        body_parts: list[Any] = [header, rich_mod["Text"](""), metrics]

        extra_lines: list[str] = []
        if summary.external_url:
            extra_lines.append(f"[dim]Website:[/dim] [cyan]{_esc(rich_mod, summary.external_url)}[/cyan]")
        if summary.biography:
            bio_one_line = " ".join(summary.biography.split())
            if len(bio_one_line) > 140:
                bio_one_line = bio_one_line[:137] + "..."
            extra_lines.append(f"[dim]Bio:[/dim] [dim]{_esc(rich_mod, bio_one_line)}[/dim]")
        if planned_sections is not None:
            sec_str = f" {sym.dot} ".join(f"[cyan]{_esc(rich_mod, s)}[/cyan]" for s in planned_sections)
            extra_lines.append(f"[dim]Sections:[/dim] {sec_str}")
        if extra_lines:
            body_parts.append(rich_mod["Text"](""))
            for line in extra_lines:
                body_parts.append(rich_mod["Text"].from_markup(line))

        from rich.console import Group  # lazy import safe here since rich_mod succeeded

        title_badge = f" [bold bright_blue]{sym.verified}[/bold bright_blue]" if summary.is_verified else ""
        title_name = f" [dim]({_esc(rich_mod, summary.full_name)})[/dim]" if summary.full_name else ""
        title = f"[bold]@{_esc(rich_mod, summary.username)}[/bold]{title_badge}{title_name}"

        panel = rich_mod["Panel"](
            Group(*body_parts),
            title=title,
            title_align="left",
            border_style=border_color,
            box=self._box(rich_mod),
            padding=(0, 1),
            expand=False,
        )
        console.print(panel)

    def render_media_summary(self, media_summary: Any) -> None:
        if self.quiet:
            return
        kind_desc = (
            "carousel"
            if media_summary.is_carousel
            else ("video" if media_summary.is_video else "photo")
        )
        plain = (
            f"Media: {media_summary.kind} {media_summary.shortcode} "
            f"(id={media_summary.mediaid}, type={kind_desc}, date={media_summary.date_utc})"
        )
        if not self.rich_enabled:
            print(plain, flush=True)
            return
        rich_mod = _import_rich()
        console = self.get_console()
        if rich_mod is None or console is None:
            print(plain, flush=True)
            return
        sym = self.symbols
        owner = (
            f" [dim]{sym.dot} @{_esc(rich_mod, media_summary.owner_username)}[/dim]"
            if media_summary.owner_username
            else ""
        )
        body = (
            f"[bold]{_esc(rich_mod, media_summary.kind.upper())}[/bold] "
            f"[cyan]{_esc(rich_mod, media_summary.shortcode)}[/cyan]{owner}\n"
            f"[dim]ID:[/dim] {_esc(rich_mod, media_summary.mediaid)}  {sym.dot}  "
            f"[dim]Type:[/dim] {kind_desc}  {sym.dot}  "
            f"[dim]Date:[/dim] {_esc(rich_mod, media_summary.date_utc)}"
        )
        console.print(
            rich_mod["Panel"](
                body,
                title="[bold cyan]Media Target[/bold cyan]",
                title_align="left",
                border_style="cyan",
                box=self._box(rich_mod),
                padding=(0, 1),
                expand=False,
            )
        )

    @contextmanager
    def download_progress(self, username: str, sections: list[str]) -> Iterator[DownloadProgressTracker]:
        """Context manager managing dual-row Rich download progress or clean plain mode."""
        if not self.rich_enabled:
            tracker = DownloadProgressTracker(self, username, sections)
            self._active_tracker = tracker
            try:
                yield tracker
            finally:
                self._active_tracker = None
            return

        rich_mod = _import_rich()
        console = self.get_console()
        if rich_mod is None or console is None:
            tracker = DownloadProgressTracker(self, username, sections)
            self._active_tracker = tracker
            try:
                yield tracker
            finally:
                self._active_tracker = None
            return

        ProgressColumn = rich_mod["ProgressColumn"]
        Text = rich_mod["Text"]
        sym = self.symbols

        class _AdaptiveMetricsColumn(ProgressColumn):
            def render(self, task: Any) -> Any:
                if task.fields.get("is_overall"):
                    total_sec = int(task.total or 0)
                    done_sec = int(task.completed or 0)
                    dl = int(task.fields.get("downloaded", 0))
                    sk = int(task.fields.get("skipped", 0))
                    elapsed = _format_duration_compact(task.elapsed or 0.0)
                    return Text.from_markup(
                        f"[bold]{done_sec}/{total_sec}[/bold] [dim]sec[/dim]  "
                        f"[green]{sym.down} {dl}[/green]  [dim]{sym.skip} {sk}  {elapsed}[/dim]"
                    )
                total_b = task.total
                done_b = int(task.completed or 0)
                spd = int(task.fields.get("speed", 0))
                if total_b is not None and total_b > 0:
                    spd_txt = f"  {_format_bytes_compact(spd)}/s" if spd > 0 else ""
                    rem = task.time_remaining
                    eta_txt = f"  ETA {_format_duration_compact(rem)}" if rem is not None else ""
                    return Text.from_markup(
                        f"[cyan]{_format_bytes_compact(done_b)}[/cyan]/[dim]{_format_bytes_compact(total_b)}{spd_txt}{eta_txt}[/dim]"
                    )
                if done_b > 0:
                    spd_txt = f"  {_format_bytes_compact(spd)}/s" if spd > 0 else ""
                    return Text.from_markup(f"[cyan]{_format_bytes_compact(done_b)}[/cyan][dim]{spd_txt}[/dim]")
                return Text.from_markup(f"[dim]waiting{sym.ellipsis}[/dim]")

        progress = rich_mod["Progress"](
            rich_mod["SpinnerColumn"](spinner_name=self._spinner_name(), style="cyan"),
            rich_mod["TextColumn"]("{task.description}"),
            rich_mod["BarColumn"](bar_width=None, complete_style="cyan", finished_style="green"),
            _AdaptiveMetricsColumn(),
            console=console,
            transient=True,
            refresh_per_second=10,
            expand=True,
        )

        with progress:
            overall_task = progress.add_task(
                f"[bold cyan]Overall[/bold cyan]  [dim]@{_esc(rich_mod, username)}[/dim]",
                total=max(1, len(sections)),
                is_overall=True,
                downloaded=0,
                skipped=0,
            )
            file_task = progress.add_task(
                f"[dim]starting{sym.ellipsis}[/dim]",
                total=None,
                is_overall=False,
                speed=0,
            )
            tracker = DownloadProgressTracker(
                self,
                username,
                sections,
                progress=progress,
                overall_task=overall_task,
                file_task=file_task,
            )
            self._active_tracker = tracker
            try:
                yield tracker
            finally:
                self._active_tracker = None

    @contextmanager
    def zip_progress(self, label: str) -> Iterator[Optional[Callable[[str, int, int, int], None]]]:
        """Transient byte-accurate progress bar while writing a ZIP archive."""
        if not self.rich_enabled:
            yield None
            return
        rich_mod = _import_rich()
        console = self.get_console()
        if rich_mod is None or console is None:
            yield None
            return

        sym = self.symbols
        progress = rich_mod["Progress"](
            rich_mod["SpinnerColumn"](spinner_name=self._spinner_name(), style="cyan"),
            rich_mod["TextColumn"]("[bold cyan]{task.description}[/bold cyan]"),
            rich_mod["BarColumn"](bar_width=None, complete_style="cyan", finished_style="green"),
            rich_mod["DownloadColumn"](),
            rich_mod["TransferSpeedColumn"](),
            rich_mod["TimeRemainingColumn"](),
            console=console,
            transient=True,
            refresh_per_second=10,
            expand=True,
        )
        with progress:
            label_esc = _esc(rich_mod, label)
            task_id = progress.add_task(f"Packing {label_esc}", total=None)

            def _on_chunk(filename: str, _chunk_len: int, bytes_done: int, total_bytes: int) -> None:
                short = _esc(rich_mod, ellipsize_middle(filename, max_len=24, ellipsis=sym.ellipsis))
                progress.update(
                    task_id,
                    description=f"Packing {label_esc} [dim]{short}[/dim]",
                    total=max(1, int(total_bytes)) if total_bytes >= 0 else None,
                    completed=max(0, int(bytes_done)),
                )

            yield _on_chunk

    @contextmanager
    def local_task_progress(self, label: str, total: int) -> Iterator[Callable[[str], None]]:
        """Transient progress bar over local folders for organize/audit."""
        if not self.rich_enabled or total <= 0:
            yield lambda _item: None
            return
        rich_mod = _import_rich()
        console = self.get_console()
        if rich_mod is None or console is None:
            yield lambda _item: None
            return

        progress = rich_mod["Progress"](
            rich_mod["SpinnerColumn"](spinner_name=self._spinner_name(), style="cyan"),
            rich_mod["TextColumn"]("[bold cyan]{task.description}[/bold cyan]"),
            rich_mod["BarColumn"](bar_width=None, complete_style="cyan", finished_style="green"),
            rich_mod["TextColumn"]("{task.completed}/{task.total}"),
            rich_mod["TimeElapsedColumn"](),
            console=console,
            transient=True,
            refresh_per_second=10,
            expand=True,
        )
        with progress:
            label_esc = _esc(rich_mod, label)
            task_id = progress.add_task(label_esc, total=total)

            def _advance(item_name: str) -> None:
                progress.update(task_id, advance=1, description=f"{label_esc} [dim]{_esc(rich_mod, item_name)}[/dim]")

            yield _advance

    def render_completion_summary(
        self,
        *,
        username: str,
        stats: dict[str, Any],
        elapsed: float,
        destination: Any,
        no_zip: bool,
        downloaded: int = 0,
        skipped: int = 0,
        manifest_path: Optional[Any] = None,
        plain_size_str: str = "",
    ) -> None:
        if self.quiet:
            if destination is not None:
                print(str(destination), flush=True)
            return
        size_str = plain_size_str or _format_bytes_compact(stats.get("total_bytes", 0))
        if not self.rich_enabled:
            print(
                f"Summary [@{username}]: {stats['total_media']} media ({size_str}) in {elapsed:.1f}s",
                flush=True,
            )
            return
        rich_mod = _import_rich()
        console = self.get_console()
        if rich_mod is None or console is None:
            print(
                f"Summary [@{username}]: {stats['total_media']} media ({size_str}) in {elapsed:.1f}s",
                flush=True,
            )
            return

        sym = self.symbols
        grid = rich_mod["Table"].grid(padding=(0, 2))
        grid.add_column(style="dim", no_wrap=True)
        grid.add_column()
        grid.add_row("Media", f"[bold]{stats['total_media']}[/bold] file(s) ({_esc(rich_mod, size_str)})")
        if downloaded or skipped:
            grid.add_row(
                "Session",
                f"[green]{sym.down} {downloaded} new[/green]  [dim]{sym.skip} {skipped} skipped[/dim]  in {elapsed:.1f}s",
            )
        else:
            grid.add_row("Elapsed", f"{elapsed:.1f}s")
        out_label = "Folder" if no_zip else "ZIP"
        grid.add_row(out_label, f"[cyan]{_esc(rich_mod, destination)}[/cyan]")
        if manifest_path is not None:
            grid.add_row("Manifest", f"[dim]{_esc(rich_mod, manifest_path)}[/dim]")

        panel = rich_mod["Panel"](
            grid,
            title=f"[bold green]{sym.ok} Archived @{_esc(rich_mod, username)}[/bold green]",
            title_align="left",
            border_style="green",
            box=self._box(rich_mod),
            padding=(0, 1),
            expand=False,
        )
        console.print(panel)

    def render_audit_table(
        self,
        reports: list[dict[str, Any]],
        *,
        format_bytes_fn: Callable[[int], str],
        cleaned_temp: int = 0,
        cleaned_parts: int = 0,
    ) -> None:
        if not self.rich_enabled:
            if cleaned_parts:
                print(f"Cleaned {cleaned_parts} leftover .part file(s).")
            for report in reports:
                stats = report["stats"]
                label = f"@{report['username']}" if report["username"] else report["folder"]
                section_summary = ", ".join(
                    f"{sec}={info['media_files']}"
                    for sec, info in sorted(stats["sections"].items())
                    if info["media_files"]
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
                flag_text = f" [{' | '.join(flags)}]" if flags else ""
                print(
                    f"[{status}] {label} ({report['folder']}): {stats['total_media']} media, "
                    f"{format_bytes_fn(stats['total_bytes'])} ({section_summary}), "
                    f"last={report['latest_mtime'] or '-'}{flag_text}"
                )
            if cleaned_temp:
                print(f"Cleaned {cleaned_temp} leftover .temp file(s).")
            return

        rich_mod = _import_rich()
        console = self.get_console()
        if rich_mod is None or console is None:
            return

        sym = self.symbols
        table = rich_mod["Table"](
            title="[bold cyan]ReelVault Archive Audit[/bold cyan]",
            box=self._box(rich_mod, simple=True),
            header_style="bold",
            pad_edge=False,
        )
        table.add_column("Status", no_wrap=True)
        table.add_column("Account / Folder", style="cyan")
        table.add_column("Media", justify="right", no_wrap=True)
        table.add_column("Size", justify="right", no_wrap=True)
        table.add_column("Artifacts", no_wrap=True)
        table.add_column("Issues / Notes")

        for report in reports:
            stats = report["stats"]
            label = f"@{report['username']}" if report["username"] else report["folder"]
            if report["username"] and report["username"] != report["folder"]:
                label = f"@{report['username']} ({report['folder']})"
            status_cell = f"[bold green]{sym.ok} OK[/bold green]" if report["healthy"] else f"[bold red]{sym.err} ISSUES[/bold red]"
            artifacts = []
            if report["has_zip"]:
                artifacts.append("ZIP")
            if report["has_manifest"]:
                artifacts.append("MANIFEST")
            issues = []
            if report["temp_files"]:
                issues.append(f"{len(report['temp_files'])} temp")
            if report["zero_byte_files"]:
                issues.append(f"{len(report['zero_byte_files'])} 0-byte")
            if report["corrupt_json_files"]:
                issues.append(f"{len(report['corrupt_json_files'])} corrupt-json")
            if report.get("unreadable_paths"):
                issues.append(f"{len(report['unreadable_paths'])} unreadable")
            table.add_row(
                status_cell,
                _esc(rich_mod, label),
                str(stats["total_media"]),
                format_bytes_fn(stats["total_bytes"]),
                ", ".join(artifacts) or "[dim]-[/dim]",
                "[bold yellow]" + _esc(rich_mod, ", ".join(issues)) + "[/bold yellow]" if issues else "[dim]-[/dim]",
            )

        console.print(table)
        if cleaned_temp or cleaned_parts:
            console.print(
                f"[bold green]{sym.ok}[/bold green] Cleaned {cleaned_temp} .temp and {cleaned_parts} .part/.ytdl file(s)."
            )

    def render_organize_table(
        self,
        rows: list[tuple[str, dict[str, Any]]],
        *,
        format_bytes_fn: Callable[[int], str],
    ) -> None:
        if self.quiet:
            return
        if not self.rich_enabled:
            for name, stats in rows:
                print(f"Organized {name}: {stats['total_media']} media ({format_bytes_fn(stats['total_bytes'])})")
            return
        rich_mod = _import_rich()
        console = self.get_console()
        if rich_mod is None or console is None:
            return
        sym = self.symbols
        table = rich_mod["Table"](
            title="[bold cyan]Organized Archives[/bold cyan]",
            box=self._box(rich_mod, simple=True),
            header_style="bold",
            pad_edge=False,
        )
        table.add_column("Folder", style="cyan")
        table.add_column("Media", justify="right", no_wrap=True)
        table.add_column("Size", justify="right", no_wrap=True)
        table.add_column("Status", no_wrap=True)
        for name, stats in rows:
            table.add_row(
                _esc(rich_mod, name),
                str(stats["total_media"]),
                format_bytes_fn(stats["total_bytes"]),
                f"[bold green]{sym.ok} Ready[/bold green]",
            )
        console.print(table)

    def render_doctor_report(self, checks: list[DoctorCheck]) -> None:
        if not self.rich_enabled:
            for chk in checks:
                line = f"[{chk.status:<4}] {chk.name:<18} {chk.detail}"
                if chk.hint:
                    line += f"  (hint: {chk.hint})"
                print(line, flush=True)
            return

        rich_mod = _import_rich()
        console = self.get_console()
        if rich_mod is None or console is None:
            for chk in checks:
                print(f"[{chk.status:<4}] {chk.name:<18} {chk.detail}", flush=True)
            return

        sym = self.symbols
        table = rich_mod["Table"](box=self._box(rich_mod, simple=True), pad_edge=False, show_header=True)
        table.add_column("Check", style="bold", no_wrap=True)
        table.add_column("Status", no_wrap=True)
        table.add_column("Details")

        style_map = {
            "OK": f"[bold green]{sym.ok} OK[/bold green]",
            "INFO": "[bold cyan]INFO[/bold cyan]",
            "WARN": f"[bold yellow]{sym.warn} WARN[/bold yellow]",
            "FAIL": f"[bold red]{sym.err} FAIL[/bold red]",
        }
        hints: list[str] = []
        counts = {"OK": 0, "INFO": 0, "WARN": 0, "FAIL": 0}
        for chk in checks:
            counts[chk.status] = counts.get(chk.status, 0) + 1
            table.add_row(
                _esc(rich_mod, chk.name),
                style_map.get(chk.status, _esc(rich_mod, chk.status)),
                _esc(rich_mod, chk.detail),
            )
            if chk.hint:
                hints.append(f"[dim]{sym.arrow} {_esc(rich_mod, chk.name)}: {_esc(rich_mod, chk.hint)}[/dim]")

        panel = rich_mod["Panel"](
            table,
            title="[bold cyan]ReelVault Doctor[/bold cyan]",
            title_align="left",
            border_style="red" if counts["FAIL"] else ("yellow" if counts["WARN"] else "cyan"),
            box=self._box(rich_mod),
            padding=(0, 1),
            expand=False,
        )
        console.print(panel)
        for hint_line in hints:
            console.print(hint_line)
        summary_style = "bold red" if counts["FAIL"] else ("bold yellow" if counts["WARN"] else "bold green")
        console.print(
            f"[{summary_style}]Summary:[/{summary_style}] "
            f"{counts['OK']} ok, {counts['INFO']} info, {counts['WARN']} warn, {counts['FAIL']} fail"
        )

    def info(self, message: str) -> None:
        if self.quiet:
            return
        if self._active_tracker is not None:
            self._active_tracker.log(message)
            return
        if self.rich_enabled:
            console = self.get_console()
            if console is not None:
                console.print(message, markup=False)
                return
        print(message, flush=True)

    def verbose_log(self, message: str) -> None:
        if not self.verbose or self.quiet:
            return
        if self._active_tracker is not None:
            self._active_tracker.log(message, style="dim")
            return
        if self.rich_enabled:
            console = self.get_console()
            if console is not None:
                console.print(message, style="dim", markup=False)
                return
        print(message, flush=True)

    def log_warning(self, message: str) -> None:
        if self.quiet:
            return
        if self._active_tracker is not None:
            self._active_tracker.log(f"{self.symbols.warn} {message}", style="bold yellow", stderr=True)
            return
        if self.rich_enabled:
            rich_mod = _import_rich()
            console = self.get_console(stderr=True)
            if console is not None:
                console.print(f"[bold yellow]{self.symbols.warn}[/bold yellow] {_esc(rich_mod, message)}")
                return
        print(message, file=sys.stderr, flush=True)

    def log_error(self, message: str) -> None:
        if self._active_tracker is not None:
            self._active_tracker.log(f"{self.symbols.err} {message}", style="bold red", stderr=True)
            return
        if self.rich_enabled:
            rich_mod = _import_rich()
            console = self.get_console(stderr=True)
            if console is not None:
                console.print(f"[bold red]{self.symbols.err}[/bold red] {_esc(rich_mod, message)}")
                return
        print(message, file=sys.stderr, flush=True)

    def on_log_record(self, record: logging.LogRecord) -> None:
        """Route captured third-party logs cleanly without breaking active bars."""
        msg = record.getMessage()
        if not msg:
            return
        if record.levelno >= logging.ERROR:
            if self.verbose or not self.rich_enabled:
                self.log_error(msg)
        elif record.levelno >= logging.WARNING:
            if self.verbose:
                self.log_warning(msg)

    def render_error(self, category: str, message: str) -> None:
        plain = f"ReelVault error [{category}]: {message}"
        if not self.rich_enabled:
            print(plain, file=sys.stderr, flush=True)
            return
        rich_mod = _import_rich()
        console = self.get_console(stderr=True)
        if rich_mod is None or console is None:
            print(plain, file=sys.stderr, flush=True)
            return
        console.print(
            rich_mod["Panel"](
                f"[bold red]{_esc(rich_mod, message)}[/bold red]",
                title=f"[bold red]ReelVault error [{_esc(rich_mod, category)}][/bold red]",
                title_align="left",
                border_style="red",
                box=self._box(rich_mod),
                padding=(0, 1),
                expand=False,
            )
        )

    def render_interrupt(self, message: str) -> None:
        if not self.rich_enabled:
            print(message, file=sys.stderr, flush=True)
            return
        rich_mod = _import_rich()
        console = self.get_console(stderr=True)
        if console is not None:
            console.print(f"[bold yellow]{self.symbols.warn}[/bold yellow] {_esc(rich_mod, message)}")
            return
        print(message, file=sys.stderr, flush=True)


ACTIVE_UI: ContextVar[Optional[ReelVaultUI]] = ContextVar("ACTIVE_UI", default=None)
ACTIVE_GDL_ADAPTER: ContextVar[Optional[GalleryDLProgressAdapter]] = ContextVar(
    "ACTIVE_GDL_ADAPTER",
    default=None,
)


def get_ui() -> ReelVaultUI:
    """Return the active ReelVaultUI for the current execution context."""
    active = ACTIVE_UI.get()
    if active is not None:
        return active
    return ReelVaultUI()
