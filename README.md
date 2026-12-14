# ReelVault

Unified Instagram archiver CLI combining **gallery-dl** (`yt-dlp` + `imageio-ffmpeg` for merged DASH video/audio) and **Instaloader** (profile/media lookups, IGTV/saved sections, single-item links, and ZIP archiving) under a single command: `reelvault`.

> **Note:** ReelVault is distributed from source via GitHub (not published on PyPI).

## Requirements

- **Python 3.11 or newer**
- Optional: [`pipx`](https://pipx.pypa.io/) for isolated global CLI installation
- Optional: `browser-cookie3` (via the `browser-cookies` extra) when importing cookies directly from `chrome`, `edge`, or `brave` (`firefox` works out of the box via built-in SQLite reading)

## Installation

### Recommended: Install with `pipx` from GitHub

```bash
pipx install git+https://github.com/Taki7980/reelvault.git
```

To include optional browser cookie extraction for Chromium-based browsers:

```bash
pipx install "reelvault[browser-cookies] @ git+https://github.com/Taki7980/reelvault.git"
```

### Alternative: Install with `pip` in a virtual environment

```bash
python -m venv .venv
# Linux / macOS:
source .venv/bin/activate
# Windows PowerShell:
.\.venv\Scripts\Activate.ps1

pip install git+https://github.com/Taki7980/reelvault.git
```

### Local source install (from a cloned checkout)

```bash
git clone https://github.com/Taki7980/reelvault.git
cd reelvault
pipx install .
# or inside an activated virtual environment:
pip install .
```

Verify the CLI from any directory:

```bash
reelvault --help
```

## Quick Start & Examples

```bash
# Interactive guided mode:
# 1) Prompts first for an Instagram URL, @handle, or numeric ID
# 2) Looks up profile details & paginated counts
# 3) Prompts for a destination folder
reelvault

# Non-destructive lookup & count inspection (quick preview stops at 36 items/tab)
reelvault --dry-run @example_creator

# Full paginated preview scan across all pages
reelvault --dry-run --full-preview @example_creator

# Archive a public profile into ./archives/<username>/ + sibling <username>.zip
reelvault https://www.instagram.com/example_creator/ --output ./archives

# Keep folder output without creating a .zip file, and write a manifest
reelvault @example_creator --output ./archives --no-zip --manifest

# Explicitly include tagged posts (excluded by default)
reelvault @example_creator --cookies-from-browser firefox --include profile,posts,reels,stories,highlights,reposts,tagged --output ./archives

# Archive a single post, Reel, or TV link
reelvault https://www.instagram.com/reel/SHORTCODE/ --output ./archives

# Batch targets from a file (one target per line; # comments ignored)
reelvault --from-file targets.txt --output ./archives

# Force the Instaloader engine or invoke the original legacy CLI directly
reelvault @example_creator --engine instaloader --output ./archives
reelvault legacy @example_creator --output ./archives
```

If `--output` is omitted in non-interactive mode, archives are written under `./reelvault-archives` in the current working directory.

## Interactive Workflow (`reelvault` with no arguments)

1. Prompts **first** for an Instagram URL, `@handle`, or numeric profile ID and validates it.
2. Performs an actual profile lookup and clearly distinguishes **not found**, **blocked/restricted**, **authentication required**, **rate-limited**, and **private**.
3. Displays profile details, **Instagram reported posts** separately, and paginated counts from `gallery-dl` raw `user_feed()` / `user_reels()` pages (without per-Reel `media()` expansion, deduplicating grid + Reels, and counting each carousel video slide) — labeled `exact`, `partial` (quick preview stops at **36 items** per tab with live progress), or `unknown`. On large profiles in an interactive terminal, ReelVault offers an optional `[y/N]` full paginated scan before asking for a destination (or pass `--full-preview` up front).
4. **Only then** prompts for the destination folder, validates the path, and saves organized files per profile and section with no pre-destination media writes.

## Sections & Organized Output Layout

- **Public (unauthenticated) defaults:** `profile, posts, reels`
- **Authenticated defaults:** `profile, posts, reels, stories, highlights, reposts` (plus `saved` when targeting your own logged-in account)
- **`tagged` is excluded by default** unless requested via `--include tagged` or `--include all`.
- **Engine routing (`--engine auto`, default):** `gallery-dl` handles `profile`, `posts`, `reels`, `stories`, `highlights`, `reposts`, and `tagged`; Instaloader handles `igtv`, `saved`, single-media links, and full fallback with `--engine instaloader`.

Standard organized layout (pass `--flat` to keep an uncategorized layout):

```text
<output>/<username>/
  INDEX.md
  00_profile/       # profile picture, profile_info.txt, metadata/
  01_posts/         # photos/, videos/, carousels/<date>_<post_id>/, thumbnails/, metadata/
  02_reels/         # videos/, thumbnails/, metadata/
  03_stories/       # active stories (authenticated)
  04_highlights/    # <index>_<title>_<id>/ (authenticated)
  05_tagged/        # only when explicitly requested with --include
  06_igtv/          # Instaloader section when requested
  07_saved/         # own account when requested
  08_reposts/       # reposts tab (gallery-dl)
```

Unless `--no-zip` is passed, ReelVault writes a sibling `<folder>.zip` archive excluding temporary `.temp`, `.part`, and `.ytdl` files. Passing `--manifest` writes `<folder>.manifest.json`.

## Preview Fidelity, FFmpeg, Recovery & Retries

### Profile Count Fidelity (`--full-preview` vs Quick Preview 36)
During interactive lookup or `--dry-run`, ReelVault runs a quick preview inspecting up to **36 items** per tab (`gallery-dl` raw `user_feed()` / `user_reels()` pages, or up to **12 items** on Instaloader fallback) to avoid expensive full-account scans. Pass `--full-preview` to run a full paginated scan across all pages. Each metric (**Posts**, **Reels tab**, **Videos (incl. carousel)**) is labeled:
- `exact`: Known total from profile metadata or complete paginated inspection.
- `partial`: Derived from the quick-preview sample (stopped at 36 items per tab; full scan skipped).
- `unknown`: Not exposed (e.g., private profile, logged-out Reels tab, or unavailable endpoint).

### Merged DASH Video (FFmpeg)
`gallery-dl` + `yt-dlp` automatically use the bundled `imageio-ffmpeg` binary (or system `ffmpeg` on `PATH`) for DASH video+audio merging, falling back to progressive merged streams if FFmpeg is unavailable.

### Safe Resume, Reconciliation & Recovery
- **Resume state:** By default, ReelVault maintains a sibling SQLite archive (`<folder>.reelvault.sqlite3`) and cursor state (`<folder>.reelvault.state.json`) alongside the target folder. Pass `--no-resume` to disable resume tracking.
- **Reconciliation & recovery:** Before each section runs, ReelVault reconciles stale SQLite archive entries and cursors against actual local media files (detecting missing or 0-byte files) so deleted or incomplete items are re-fetched instead of skipped. On interruption, partial `.part` / `.ytdl` files and incomplete manifests (`complete: false`) are preserved without creating partial ZIPs.
- **Audit & organize utilities:** Run `reelvault --audit --clean-temp --output ./archives` to inspect existing archives and clean leftover `.temp` / `.part` files, or `reelvault --organize --output ./archives` to organize existing archive folders.

### Bounded Retries & Filtering
- `--retries N` (default: `2`, capped at `5`): Bounded exponential backoff (`--retry-wait`, default `30.0s` with +/-10% jitter, minimum `1.0s`) for `transient` and `rate_limited` (HTTP 429) errors only. Restriction categories (`blocked`, `auth_required`, `private`, `not_found`, `validation`) stop immediately without retry or bypass attempts.
- `--delay SECONDS` (default: `0.0`): Minimum delay between API queries.
- `--max-count N`, `--since YYYY-MM-DD`, `--until YYYY-MM-DD`, `--only-videos` / `--only-photos`, `--fast-update`, `--dedupe-reels`.

## Safe Authentication (`REELVAULT_COOKIES_FILE` & CLI Flags)

Never commit cookie exports, session files, or `.env` files to version control, and never paste raw cookie values into bug reports or logs.

- **Exported Netscape cookies (`--cookies-file PATH`):** Reads the specified `cookies.txt` file in memory without copying, modifying (`cookies-update` is disabled), or printing cookie values.
- **Optional environment cookie path (`REELVAULT_COOKIES_FILE`):** When set to an existing Netscape `cookies.txt` path, ReelVault uses it automatically unless overridden by `--cookies-file`, `--cookies-from-browser`, `--login`, or disabled with `--no-cookies`.
- **Browser cookies (`--cookies-from-browser firefox|chrome|edge|brave`):** Reads local browser cookies in memory. `firefox` uses built-in SQLite reading; `chrome`, `edge`, and `brave` require the `browser-cookies` extra (`browser-cookie3`).
- **Instaloader session (`--login USER`):** Reuses or creates a local Instaloader session file (optionally specify `--sessionfile PATH` and `--save-session`).
- **Force public-only mode (`--no-cookies`):** Ignores `REELVAULT_COOKIES_FILE` so runs stay strictly public-only.

Note: Numeric profile ID lookups and `stories`, `highlights`, `tagged`, `igtv`, and `saved` sections require authentication. Accessible private accounts require authentication plus `--allow-private`.

## Troubleshooting

- **`auth_required` / expired cookies or `Reels tab: unknown`:** Export a fresh Netscape `cookies.txt` (`--cookies-file` or `REELVAULT_COOKIES_FILE`) or pass `--cookies-from-browser firefox` after logging into Instagram in that browser.
- **`private` profile error:** Authenticate with an account that follows the private profile and pass `--allow-private`.
- **`rate_limited` (HTTP 429) or transient failures:** Wait before retrying, add `--delay 2` (or higher), increase `--retry-wait`, or narrow scope with `--max-count` / `--since`.
- **`blocked` / checkpoint / challenge encountered:** ReelVault stops immediately without attempting to bypass challenges. Resolve any account notice in your browser before running again.
- **`browser-cookie3` ImportError on Chrome/Edge/Brave:** Install with `pipx install "reelvault[browser-cookies] @ git+https://github.com/Taki7980/reelvault.git"` or export a Netscape `cookies.txt` and pass `--cookies-file`.
- **Leftover `.temp` / `.part` files or unorganized folders:** Run `reelvault --audit --clean-temp --output ./archives` or `reelvault --organize --output ./archives`.

## Offline Verification

```bash
python -m unittest discover -s . -v
```
