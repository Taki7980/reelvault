# ReelVault

One command to archive Instagram profiles, Reels, posts, active stories, highlights, and reposts — combining **gallery-dl**, **yt-dlp**, bundled **FFmpeg**, and **Instaloader** with resumable SQLite state and a clean terminal UI.

> **Python 3.11+** · **Windows / macOS / Linux** · **Zero-setup FFmpeg DASH muxing**

## Why ReelVault?

- **Automatic multi-engine routing (`--engine auto`):** Uses `gallery-dl` for fast bulk sections (`profile`, `posts`, `reels`, `stories`, `highlights`, `reposts`, `tagged`) and `Instaloader` for `igtv`, `saved`, single post/Reel URLs, and full fallback (`--engine instaloader`).
- **DASH video + audio merging out of the box:** Bundles `imageio-ffmpeg` + `yt-dlp` so high-bitrate video + audio streams merge cleanly without manual FFmpeg installation.
- **Uncluttered terminal UI & live progress bars:** Replaces raw path dumps with a structured Rich profile card, transient scan spinner, dual-row download progress bar (overall sections + active file bytes/speed/ETA), byte-accurate ZIP progress, and clean audit/organize tables — with automatic plain-text fallback for pipes and CI.
- **Resumable & self-healing:** Maintains sibling SQLite + atomic cursor state alongside your folder, reconciles missing or 0-byte files (including incomplete carousels) before resuming, and preserves `.part`/`.ytdl` partials on `Ctrl+C` without writing partial ZIPs.
- **Interactive lookup first:** Inspects profile details and paginated counts *before* prompting for a destination directory.

---

## Installation

### One-line installer (recommended)

Automatically prefers **`uv`**, falls back to **`pipx`**, or creates an isolated `~/.reelvault/.venv` with a `reelvault` command wrapper — then runs `reelvault --doctor`.

**Windows (PowerShell):**

```powershell
irm https://raw.githubusercontent.com/Taki7980/reelvault/main/install.ps1 | iex
```

**macOS & Linux:**

```sh
curl -fsSL https://raw.githubusercontent.com/Taki7980/reelvault/main/install.sh | sh
```

To include optional Chromium cookie extraction (`browser-cookie3` for Chrome/Edge/Brave; Firefox works out of the box):

```powershell
# Windows PowerShell:
& ([scriptblock]::Create((irm https://raw.githubusercontent.com/Taki7980/reelvault/main/install.ps1))) -WithBrowserCookies
```

```sh
# macOS / Linux:
curl -fsSL https://raw.githubusercontent.com/Taki7980/reelvault/main/install.sh | sh -s -- --with-browser-cookies
```

### Using `uv` or `uvx` (zero-install instant run)

```bash
# Run immediately without installing globally:
uvx --from git+https://github.com/Taki7980/reelvault.git reelvault --dry-run @example_creator

# Or install persistently to PATH:
uv tool install git+https://github.com/Taki7980/reelvault.git
```

### Alternative: `pipx` or local clone

```bash
# With pipx:
pipx install git+https://github.com/Taki7980/reelvault.git

# Or from a local checkout:
git clone https://github.com/Taki7980/reelvault.git
cd reelvault
pip install .
```

### Verify your installation

```bash
reelvault --doctor
```

---

## Terminal UI Preview

```text
╭─ @example_creator ✓ (Example Creator) ────────────────────────────────╮
│ ID: 123456789  •  Public  •  Followers: 142,800  •  Following: 318    │
│                                                                       │
│ Instagram reported       284  exact                                   │
│ Posts (grid)              36+ partial (quick preview limit 36)        │
│ Reels tab                 36+ partial (quick preview limit 36)        │
│ Videos (incl. carousel)   29+ partial (incl. 4 carousel video(s))     │
│                                                                       │
│ Sections: profile • posts • reels                                     │
╰───────────────────────────────────────────────────────────────────────╯
⠋ Overall  02_reels    ━━━━━━━━━━━━━━━━━━━━━━━╸━━━━━━━━━━  2/3 sec  ↓ 44  ↷ 12  00:18
⠋ 02_reels  2026-04-12_…3812.mp4 ━━━━━━━━━━━━━╸━━━━━━━━━━  4.2/7.8 MB  3.6 MB/s  ETA 00:01
```

---

## Quick Start

```bash
# Interactive guided mode (target lookup & preview counts first, then destination)
reelvault

# Non-destructive lookup & count inspection (quick preview caps at 36 items/tab)
reelvault --dry-run @example_creator

# Full paginated preview across every page
reelvault --dry-run --full-preview @example_creator

# Archive a public profile into ./archives/<username>/ + sibling <username>.zip
reelvault https://www.instagram.com/example_creator/ --output ./archives

# Keep folder only (skip .zip) and write a .manifest.json summary
reelvault @example_creator --output ./archives --no-zip --manifest

# Authenticated run including tagged posts (excluded by default)
reelvault @example_creator --cookies-from-browser firefox --include profile,posts,reels,stories,highlights,reposts,tagged --output ./archives

# Archive a single post, Reel, or TV link
reelvault https://www.instagram.com/reel/SHORTCODE/ --output ./archives

# Batch targets from a file (one target per line; # comments ignored)
reelvault --from-file targets.txt --output ./archives

# Diagnostics, audit & repair, and re-organization
reelvault --doctor
reelvault --audit --clean-temp --output ./archives
reelvault --organize --output ./archives

# Run the legacy Instaloader-only CLI directly
reelvault legacy @example_creator --output ./archives
```

If `--output` is omitted in non-interactive mode, archives save under `./reelvault-archives`.

---

## CLI Reference

| Flag | Default | Purpose |
| --- | --- | --- |
| `--output PATH` | `./reelvault-archives` | Destination folder for archives and ZIP files |
| `--from-file PATH` | `None` | Batch targets file (one URL/@handle/ID per line) |
| `--engine {auto,gallery-dl,instaloader}` | `auto` | Download engine routing |
| `--include SECTIONS` | mode default | Comma-separated sections (`profile,posts,reels,stories,highlights,reposts,tagged,igtv,saved,all`) |
| `--exclude SECTIONS` | `None` | Comma-separated sections to skip |
| `--since` / `--until` | `None` | Inclusive UTC date bounds (`YYYY-MM-DD` or `YYYY-MM-DDTHH:MM:SS`) |
| `--max-count N` | `None` | Max items per section |
| `--only-videos` / `--only-photos` | `False` | Keep only video or only photo posts |
| `--fast-update` | `False` | Stop scanning once archived items are reached |
| `--dedupe-reels` | `False` | Skip Reels already archived under `posts` |
| `--no-resume` | `False` | Disable SQLite/cursor resume tracking |
| `--no-zip` | `False` | Skip creating the sibling `<folder>.zip` archive |
| `--flat` | `False` | Keep flat layout instead of numbered folders |
| `--manifest` | `False` | Write `<folder>.manifest.json` run summary |
| `--dry-run` / `--full-preview` | `False` | Inspect profile/counts without downloading (`--full-preview` scans all pages) |
| `--cookies-file PATH` | `None` | Netscape `cookies.txt` path (read in memory only) |
| `--cookies-from-browser NAME` | `None` | Import browser cookies (`firefox`, `chrome`, `edge`, `brave`) |
| `--login USER` | `None` | Instaloader session username (`--sessionfile`, `--save-session`) |
| `--no-cookies` | `False` | Ignore `REELVAULT_COOKIES_FILE` and run public-only |
| `--allow-private` | `False` | Allow archiving followed private accounts when authenticated |
| `--retries N` / `--retry-wait S` | `2` / `30.0` | Bounded exponential backoff (max 5 retries) for `transient` / `429` |
| `--delay S` | `0.0` | Minimum query delay override (honors upstream floor) |
| `--audit` / `--clean-temp` / `--organize` | `False` | Audit, clean leftover temp/partial files, or organize folders |
| `--doctor` / `--version` | `False` | Run local environment self-checks or print version |
| `-q, --quiet` / `-v, --verbose` / `--no-color` | `False` | Control terminal verbosity and color output |

---

## Sections & Organized Layout

- **Public defaults:** `profile, posts, reels`
- **Authenticated defaults:** `profile, posts, reels, stories, highlights, reposts` (+ `saved` on own account; `reposts` requires `gallery-dl` and is omitted under `--engine instaloader`)
- **`tagged` is excluded by default** unless requested with `--include tagged` or `--include all`.

```text
<output>/<username>/
  INDEX.md
  00_profile/       # profile picture, profile_info.txt, metadata/
  01_posts/         # photos/, videos/, carousels/<date>_<post_id>/, thumbnails/, metadata/
  02_reels/         # videos/, thumbnails/, metadata/
  03_stories/       # active stories (authenticated)
  04_highlights/    # <index>_<title>_<id>/ (authenticated)
  05_tagged/        # explicitly requested via --include
  06_igtv/          # Instaloader section
  07_saved/         # own account when requested
  08_reposts/       # reposts tab (gallery-dl)
```

---

## Reliability & Safe Authentication

- **SQLite + cursor resume:** Stores `<folder>.reelvault.sqlite3` and atomic `<folder>.reelvault.state.json` beside the archive folder. On failures, the resume cursor stays pinned to the earliest failed page and never jumps past missed items.
- **Pre-run reconciliation:** Verifies existing media (detecting missing, 0-byte, and incomplete carousel slides) and prunes stale SQLite rows automatically before re-fetching.
- **Ctrl+C safe:** Interrupted runs preserve `.part`/`.ytdl` partials, mark manifests `complete: false`, and never overwrite a clean previous ZIP.
- **Bounded retries:** Retries only `transient` and `rate_limited` (HTTP `429`) errors. `blocked`, `auth_required`, `private`, `not_found`, and `validation` errors stop immediately without bypass attempts.
- **Cookie privacy:** `--cookies-file` and `REELVAULT_COOKIES_FILE` load Netscape cookies directly in memory (`cookies-update` disabled). `--cookies-from-browser firefox` briefly copies Firefox's `cookies.sqlite` database (and `-wal`/`-shm` sidecars) into a private temporary directory that is deleted immediately after reading. Secret values are never printed or logged — including in `--doctor`, error messages, and `--verbose`.

---

## Troubleshooting & Development

| Symptom | Cause / Fix |
| --- | --- |
| `auth_required` or `Reels tab: unknown` | Export a fresh `cookies.txt` (`--cookies-file` or `REELVAULT_COOKIES_FILE`) or use `--cookies-from-browser firefox`. |
| `private` error | Authenticate as a follower of that account and pass `--allow-private`. |
| `rate_limited` (`429`) | Pause before retrying, pass `--delay 8` or higher, or narrow scope with `--max-count` / `--since`. |
| `blocked` / challenge | Resolve the account prompt in your browser; ReelVault never attempts challenge bypasses. |
| `browser-cookie3` missing on Chrome/Edge/Brave | Reinstall with `-WithBrowserCookies` / `--with-browser-cookies`, or export a `cookies.txt` file. |
| Leftover `.temp` / `.part` files | Run `reelvault --audit --clean-temp --output ./archives`. |

Run the offline verification suite:

```bash
python -m unittest discover -s . -v
```
