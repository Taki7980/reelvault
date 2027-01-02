# ReelVault

ReelVault saves Instagram posts and Reels to a folder or ZIP file. Run `reelvault` for the interactive menu, or use the commands below.

> **Single Binary (`CGO_ENABLED=0`, ~13.9 MB)** · **Windows / macOS / Linux** · **Zero Python/pip dependencies required**

---

## Highlights

- **Apple-Inspired Vault TUI:** Launches into a calm, high-contrast dark command center powered by **Charm Bubble Tea v2** & **Lipgloss v2** — alabaster/graphite typography, SF Blue (`#0A84FF`) focus & progress accents, hairline dividers, breadcrumb wayfinding (`Vault › Archive › Target`), and semantic status dots (`● On` / `○ Off`). Navigating menus, cancelling previews, or finishing archives always returns to the Vault — **only `Ctrl+C` exits** (and during an active download, `Ctrl+C` waits for SQLite to close and `.part` files to flush cleanly before exiting; a second `Ctrl+C` force-exits).
- **Progress:** See the current section, transfer speed, time remaining, and saved, skipped and failed file counts.
- **Interactive Drive & Folder Browser:** Lists all local drives with free disk space (`C:\`, `D:\`, `V:\`, etc. on Windows; `/` & home on macOS/Linux). Browse folders, jump up/back, create new subfolders inline (`n`), or paste any path directly (`p`).
- **Protected login:** ReelVault keeps only the cookies Instagram hands out after you sign in. On Windows the file (`login.dat`) is encrypted for your Windows user; on macOS and Linux only your user can read it. Your **password is typed on Instagram's own page and never reaches ReelVault**. Cookie values are never printed. You can also import a login from **Firefox** or a Netscape `cookies.txt`.
- **Highest-Quality Media & Resilient Engine:**
  - Works **out of the box without cookies** on public profiles, posts, multi-slide carousels, and Reels — extracting session tokens & rotating GraphQL `doc_id`s dynamically from Instagram SSR HTML (no hardcoded `doc_id`s).
  - **Logged-in Polaris GraphQL + Dynamic JS-Bundle `doc_id` Discovery** (cached 12h) automatically backs up REST v1 endpoints when Instagram gates or deprecates `/api/v1/*` routes.
  - **Chrome uTLS / HTTP2 Fingerprinting** (`bogdanfinn/tls-client`) with optional `--proxy` support (HTTP/HTTPS/SOCKS5) and disable toggle (`--no-tls-fingerprint`).
  - Always selects **original uncropped highest-resolution photos** (`hd_profile_pic_url_info`, `image_versions2`, `se=` stripped) and **highest-resolution/bitrate video or DASH streams** (built-in pure-Go lossless MP4 muxer — **no FFmpeg required** for HD Reels; never silently drops audio).
  - **Trial Reels:** Instagram hides most trial reels from logged-in visitors but still lists them on the Reels tab that logged-out visitors of a public profile see. ReelVault reads both lists, saves every reel in full quality and marks the hidden ones `_trial`. Without a login the same reels are saved, but cannot be told apart, so they have no mark. For your own account it also reads your trial reels list. Private profiles of other people only show their normal reels.
  - **Reposts, `/share/` & Highlight Links:** Fetches Reposts (`PolarisProfileRepostsTabContentQuery`), follows `/share/` redirects, and downloads `/stories/highlights/<id>/` albums.
  - **Flat-by-Section `clean` Layout (Default):** One folder per section (`posts/`, `reels/`, `reposts/`, `stories/`, `highlights/`, `tagged/`, `saved/`) with zero nested subfolders and clear filename markings (dates, `_01` carousel slides, `_trial`, `_from-<user>`, highlight title). Sidecars and thumbnails live in `.meta/`.
  - **Auto-Retry & Waiting Countdown:** Retries failed downloads with a live countdown and refreshes expired media URLs before giving up. Posts Instagram reports as deleted are listed under `unavailable` instead of failing the run.
  - **Pagination:** Follows new cursors through duplicate pages. Missing or repeated cursors and known count shortfalls produce a partial result.
- **Archive summary:** Shows the output path and any incomplete sections.
- **One-Click Browser Login (`reelvault login`):** Opens a Chrome, Edge or Brave window where you sign in yourself, including two-factor codes. The window closes once Instagram accepts the login, and every later run uses it until you sign out. If Instagram pauses your account until you confirm something, such as your email address, ReelVault says so and opens that page for you. It never bypasses such a step.
- **SQLite FTS5 Full-Text Search (`reelvault search`):** Instant BM25-ranked search across captions, `#hashtags`, locations, usernames, dates, and Whisper transcripts directly in the CLI or TUI.
- **Offline HTML Gallery (`gallery.html` & `reelvault serve`):** Generates a self-contained Apple-styled dark/light gallery with section tabs, search, lightbox keyboard navigation, and video scrubbing — plus a loopback-only HTTP server (`127.0.0.1:8765`).
- **Smart Deduplication (`reelvault dedupe` & `--hardlink-dedupe`):** Fast-path SHA-256 + DCT perceptual hash (`goimagehash`) duplicate detection that keeps the highest-quality copy and hardlinks duplicates with zero extra disk usage.
- **Watchlist & Archive Importer:** Track favorite creators (`reelvault watch add/remove/list` + `reelvault sync-all --fast-update`) and import official Meta `.zip` exports (zip-slip safe) or Instaloader folders (`reelvault import`).
- **Optional Companion Tools:** Zero-dependency by default (including pure-Go HD MP4 DASH muxing), automatically enhanced when `ffmpeg` (optional mux fallback & `--extract-audio`), `yt-dlp` (`--ytdlp-fallback`), `exiftool` (`--embed-metadata`), or `whisper-cli` (`--transcribe`) are on `PATH`.
- **Resumable & Race-Free:**
  - Folder downloads keep the SQLite search and update index in the user cache. A normal run rescans from the first page and reuses existing files.
  - Exact 64-bit Instagram `pk`/media ID preservation (`json.Number` decoding).
  - HTTP `Range` `.part` resume with pooled **256 KB** copy & file writers, directory creation caching, flattened carousel slide parallelism, streaming SHA-256 checksums, and byte verification.
  - Streaming `ZIP_STORED` Zip64 writer with pooled **256 KB** copy buffers and **512 KB** buffered writer (atomic `.zip.part` → `.zip`, never overwrites a clean previous ZIP on error or cancel).
  - Zero-bypass safety: stops cleanly on `login_required`, `challenge`/`checkpoint`, `private`, `not_found`, and bounded retries only for `transient` & `429`.

---

## Install & Self-Update

### One-Line Install (SHA-256 Verified GitHub Releases)

**Windows (PowerShell):**

```powershell
irm https://raw.githubusercontent.com/Taki7980/reelvault/main/install.ps1 | iex
```

**macOS / Linux:**

```sh
curl -fsSL https://raw.githubusercontent.com/Taki7980/reelvault/main/install.sh | sh
```

The installer places `reelvault` in `~/.local/bin` (or upgrades the copy already on your `PATH`) and verifies the binary against the release `SHA256SUMS`.

**Android (arm64 phones, Android 8 or newer):** open the [latest release](https://github.com/Taki7980/reelvault/releases/latest) on your phone, download the file ending in `android-arm64.apk`, and open it to install.

### Updating Later

Just run:

```bash
reelvault update          # Download, verify SHA-256, and replace in place
reelvault update --check  # Check if a newer release is available without installing
reelvault update --force  # Reinstall the latest release
reelvault version         # Print the installed version
```

Every push to `main` that passes CI automatically publishes a new GitHub Release via `.github/workflows/release.yml` (cross-compiled static binaries + `SHA256SUMS` + the Android app), so `reelvault update` always pulls the latest version — matching the `ai-workflow update` workflow.

### Build from Source

Requires Go 1.24+ (tested on Go 1.27.4):

```bash
# Single zero-CGO static binary (Windows):
CGO_ENABLED=0 go build -ldflags="-s -w" -o reelvault.exe ./cmd/reelvault

# macOS / Linux:
CGO_ENABLED=0 go build -ldflags="-s -w" -o reelvault ./cmd/reelvault
```

---

## Quick Start

```bash
# Launch the persistent interactive Vault TUI (stays open until Ctrl+C):
reelvault

# Non-interactive lookup & preview (plain text or JSON):
reelvault --dry-run @example_creator
reelvault --dry-run --full-preview --json @example_creator

# Save one folder (default) or a single ZIP file:
reelvault --format folder --output "D:\Archives" @example_creator
reelvault --format zip --output "D:\Archives" @example_creator

# Archive using a performance preset (safe | balanced | fast):
reelvault @example_creator --mode fast --output "D:\Archives"

# Authenticated run with Netscape cookies.txt (stories and highlights):
reelvault @example_creator --cookies-file "D:\cookies.txt" --include all --output "D:\Archives" --manifest

# One-click Firefox session import:
reelvault @example_creator --cookies-from-browser firefox --output "D:\Archives"

# Single post, Reel, or TV link:
reelvault https://www.instagram.com/reel/SHORTCODE/ --output "D:\Archives"

# Batch targets from a file (# comments ignored):
reelvault --from-file targets.txt --output "D:\Archives"

# Diagnostics, audit/repair, folder organization, and self-update:
reelvault --doctor
reelvault --audit --clean-temp --output "D:\Archives"
reelvault --organize --output "D:\Archives"
reelvault update

# v1.1.0 Power Tools:
reelvault login                                     # Sign in, or finish a step Instagram asks for
reelvault login --check                             # Ask Instagram whether the saved login works
reelvault login --out "D:\cookies.txt"              # Write a readable cookies.txt for other tools
reelvault logout                                    # Delete the saved login
reelvault search "sunset" --dir "D:\Archives"       # SQLite FTS5 full-text caption/transcript search
reelvault serve "D:\Archives\example_creator"       # Local offline HTML gallery at http://127.0.0.1:8765
reelvault dedupe "D:\Archives\example_creator"      # Scan exact SHA-256 + pHash near-duplicates
reelvault dedupe --apply "D:\Archives\example"      # Hardlink duplicates (keeps highest quality)
reelvault watch add @example_creator                # Add creator to watchlist
reelvault sync-all --fast-update                    # Incremental sync all watched profiles
reelvault import "meta_export.zip" --output "D:\Archives"
```

---

## Integrated Open-Source Libraries & Sources

ReelVault builds on and adapts proven patterns from the Go and archiving ecosystem (100% `CGO_ENABLED=0` pure Go core):

- **[Charm Bubble Tea v2 / Bubbles v2 / Lipgloss v2](https://charm.land)** — persistent alt-screen Vault TUI & styling
- **[`modernc.org/sqlite`](https://pkg.go.dev/modernc.org/sqlite)** — pure-Go embedded SQLite with built-in FTS5 search
- **[`bogdanfinn/tls-client`](https://github.com/bogdanfinn/tls-client)** (`uTLS` + `fhttp`) — Chrome TLS & HTTP/2 fingerprinting
- **[`go-rod/rod`](https://github.com/go-rod/rod)** — user-driven interactive Chromium login flow
- **[`corona10/goimagehash`](https://github.com/corona10/goimagehash)** — DCT perceptual image hashing (`pHash`)
- **`gallery-dl` & `yt-dlp` patterns** — dynamic JS-bundle Polaris GraphQL `doc_id` discovery & optional `yt-dlp` fallback
- **`offgram`-inspired offline gallery** — self-contained static `gallery.html` + loopback viewer
- **Optional external companions** (detected via `PATH`, reported in `--doctor`): `ffmpeg`, `yt-dlp`, `exiftool`, `whisper-cli`/`whisper`

---

## Performance Modes (`--mode`)

Use `--mode` to tune throughput vs. politeness in one flag. Explicit `--workers`, `--delay`, or `--retries` flags always override the selected preset.

| Mode | Workers | API Delay | Retries | Best For |
| --- | :---: | :---: | :---: | --- |
| `safe` | `2` | `2.5s` | `3` | Large authenticated accounts or stricter rate-limit sensitivity |
| `balanced` *(default)* | `4` | `1.5s` | `2` | Everyday archiving with solid speed and polite pacing |
| `fast` | `8` | `0.8s` | `2` | High-throughput CDN downloads (carousels, media-heavy profiles) |

---

## Measured Performance & Benchmarks

All numbers below were measured directly on `windows/amd64` (`11th Gen Intel(R) Core(TM) i3-1125G4 @ 2.00GHz`, 8 logical CPUs, Go `1.27.4`).

### Runtime & Real-World Measurements

| Metric | Measured Value |
| --- | --- |
| Static binary size (`CGO_ENABLED=0`) | **13.86 MiB** (`14,530,560` bytes), zero runtime dependencies |
| CLI startup latency (`reelvault version`, 10 runs) | **21.0 ms** median (min `19.1 ms`, max `32.3 ms`) |
| Real local archive audit (1,338 media files, 1.1 GiB) | **216.7 ms** (`zero=0 temp=0 bad_json=0`) |

### Before vs. After Optimization Benchmarks (`-count=3` median)

| Workload | Before | After | Improvement |
| --- | --- | --- | --- |
| **Incremental skip** (40 existing posts w/ JSON sidecars) | `85.2 ms` (`194,632 B`, `2,016 allocs`) | **`2.46 ms`** (`147,750 B`, `1,253 allocs`) | **34.6× faster** (−97.1% latency, −24.1% mem, −37.8% allocs) |
| **SQLite `fast-update` lookup** (1,000 archive keys) | `18.57 ms` (`640,008 B`, `15,000 allocs`) | **`0.85 ms`** (`118,184 B`, `2,032 allocs`) | **21.8× faster** (−95.4% latency, −81.5% mem, −86.5% allocs) |
| **Multi-slide carousel download** (2 × 8 slides, `workers=8`, 15 ms simulated CDN TTFB, `f.Sync()` kept) | `165.9 ms` | **`75.9 ms`** | **2.19× faster** (−54.2% wall time) |
| **Streaming `zip.Store` Zip64** (40 × 1 MiB = 40 MiB) | `53.0 ms` (`791.7 MB/s`) | **`48.8 ms`** (`858.7 MB/s`, peak `870.7 MB/s`) | **+8.5% throughput** |

Reproduce the microbenchmarks locally:

```bash
go test -run '^$' -bench . -benchmem ./internal/store ./internal/zipper ./internal/instagram
```

---

## CLI Reference

| Flag | Default | Purpose |
| --- | --- | --- |
| `--mode safe\|balanced\|fast` | `balanced` | Preset tuning for `--workers`, `--delay`, and `--retries` (explicit flags override) |
| `--output PATH` | `reelvault-archives` | Destination folder for archives and ZIP files |
| `--from-file PATH` | `""` | Batch targets file (validated upfront before network calls) |
| `--include SECTIONS` | mode default | Comma-separated sections (`profile,posts,reels,stories,highlights,tagged,igtv,saved,all`) |
| `--exclude SECTIONS` | `""` | Comma-separated sections to skip |
| `--since` / `--until` | `""` | Inclusive UTC bounds (`YYYY-MM-DD`, `YYYY-MM-DDTHH:MM:SS`, or `RFC3339`) |
| `--max-count N` | `0` | Max items per section (`0` = unlimited) |
| `--only-videos` / `--only-photos` | `false` | Filter to video-only or photo-only items |
| `--workers N` | `4` | Concurrent CDN download workers (`1..8`) |
| `--delay S` | `1.5` | Minimum jittered delay between Instagram API requests |
| `--retries N` / `--retry-wait S` | `2` / `20.0` | Bounded exponential backoff (`0..5`) for `transient` / `429` |
| `--fast-update` | `false` | Stop scanning once archived non-pinned items are reached. A section that never finished is scanned in full first |
| `--dedupe-reels` | `false` | Skip Reels already archived under `posts` |
| `--no-resume` | `false` | Disable the local search and update index |
| `--format` | `folder` | Choose `folder` or `zip`. Press `z` on the menu or preview to switch. |
| `--layout` | `clean` | Folder structure: `clean`, `organized`, or `flat`. Press `l` in the TUI to cycle. |
| `--no-zip` | `false` | Alias for `--format folder` |
| `--no-thumbnails` / `--no-metadata` | `false` | Skip preview thumbnails or JSON sidecars (`catalog.json` / `.meta/`) |
| `--flat` | `false` | Alias for `--layout flat` |
| `--manifest` | `false` | Write `<folder>.manifest.json` (schema v2) |
| `--cookies-file PATH` | `""` | Netscape `cookies.txt` path (read in memory only) |
| `--cookies-from-browser firefox` | `""` | Import cookies from local Firefox profile |
| `--no-cookies` | `false` | Ignore saved/`REELVAULT_COOKIES_FILE` cookies |
| `--allow-private` | `false` | Allow archiving followed private accounts when authenticated |
| `--dry-run` / `--full-preview` | `false` | Preview profile/counts without downloading |
| `--audit` / `--clean-temp` / `--organize` | `false` | Audit health, clean `.part`/`.temp`/`.ytdl`, organize folders |
| `--doctor` / `--version` | `false` | Zero-network local diagnostics or version |
| `--proxy URL` | `""` | HTTP/HTTPS/SOCKS5 proxy URL |
| `--no-tls-fingerprint` | `false` | Disable Chrome uTLS/HTTP2 fingerprint client |
| `--extract-audio` | `false` | Extract `.m4a` audio sidecars via optional FFmpeg |
| `--embed-metadata` | `false` | Embed caption/date/location EXIF/XMP via optional ExifTool |
| `--transcribe` | `false` | Transcribe videos to `.txt`/`.srt` via optional Whisper CLI |
| `--hardlink-dedupe` | `false` | Show Reels that are also posts in both folders without using extra space |
| `--ytdlp-fallback` | `false` | Fallback to optional `yt-dlp` if native media extraction fails |
| `--no-gallery` | `false` | Skip generating offline `gallery.html` after archiving |
| `--no-tui` / `--json` / `--no-color` | `false` | Disable TUI, emit JSON/JSONL, or disable ANSI color |
| `-q, --quiet` / `-v, --verbose` | `false` | Control terminal verbosity |

---

## Archive Layout

Default (`--layout clean`):

```text
<output>/<username>/
  INDEX.md          # Profile summary, photo/video breakdown & quick links
  gallery.html      # Offline visual gallery (search, filters, sort, lightbox)
  catalog.json      # Clean normalized metadata (URLs, captions, hashtags, stats, files)
  profile/          # Profile pic & profile_info.txt
  posts/            # Photos, videos & carousel folders (<date>_<post_id>/01.jpg, 02.jpg)
  reels/            # Reels videos
  stories/          # Active stories (authenticated)
  highlights/       # <NN>_<title>/ (cover, title.txt, media)
  .meta/            # Hidden raw JSON sidecars & video poster thumbnails
```

Use `--layout organized` for the classic numbered `00_profile/`..`07_saved/` subdirectories, or `--layout flat` for a single flat folder.

The default profile scan includes posts and Reels, excludes reposts and keeps carousel slides numbered together. Signed-in downloads also include stories and highlights. Use `--include posts,reels` for just those two sections.

Folder mode supports search and incremental updates. ZIP mode builds a new ZIP and removes its temporary folder after success. If a run stops early, the files stay at the reported path, the next run continues from them, and any existing ZIP is left untouched. `--manifest` adds a separate summary when requested.

Instagram can restrict which posts are visible. For a full scan, omit `--fast-update`, count limits and filters. If the scan stops early, check the reported sections and retry with an authorized session.

---

## Verification

```bash
go vet ./...
go test ./...
go test -race ./...
CGO_ENABLED=0 go build -ldflags="-s -w" -o reelvault.exe ./cmd/reelvault
```

Optional: if `ffmpeg` is installed on `PATH`, `--doctor` detects it automatically for DASH muxing workflows; otherwise ReelVault uses Instagram's progressive MP4 streams with zero external dependencies.
