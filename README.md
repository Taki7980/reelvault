# ReelVault

A **single-binary, zero-runtime-dependency Go** Instagram archiver CLI with a persistent vault-themed terminal UI, interactive Windows/Unix drive & folder browser, effortless `cookies.txt` & Firefox cookie setup, live contextual progress bars (`"We have X% of 100% remaining"`), pure-Go SQLite resume state, and streaming ZIP archives.

> **Single Binary (`CGO_ENABLED=0`, ~13.8 MB)** · **Windows / macOS / Linux** · **Zero Python/pip dependencies required**

---

## Highlights

- **Persistent Vault ASCII TUI:** Launches into a forged-vault ASCII command center powered by **Charm Bubble Tea v2** & **Lipgloss v2**. Navigating menus, cancelling previews, or finishing archives always returns to the Vault — **only `Ctrl+C` exits** (and during an active download, `Ctrl+C` waits for SQLite to close and `.part` files to flush cleanly before exiting; a second `Ctrl+C` force-exits).
- **Contextual Progress Bar:** Shows live dual-row progress including **`We have X% of 100% remaining (Y% complete)`**, active file bytes/speed/ETA, downloaded/skipped/failed counts, elapsed time, and native terminal taskbar progress (`tea.ProgressBar`).
- **Interactive Drive & Folder Browser:** Lists all local drives with free disk space (`C:\`, `D:\`, `V:\`, etc. on Windows; `/` & home on macOS/Linux). Browse folders, jump up/back, create new subfolders inline (`n`), or paste any path directly (`p`).
- **Easy Cookies Vault (Authorized Sessions):** Attach a Netscape `cookies.txt` file via the interactive file picker or 1-click **Firefox** import (`cookies.sqlite` copied to a temporary directory and deleted immediately). Cookie **values are never logged, printed, or modified**.
- **Full Profile & Media Archiving:** Pure-Go HTTP/2 client supporting profiles (`00_profile`), posts & multi-slide carousels (`01_posts`), Reels (`02_reels`), active stories (`03_stories`), highlights with covers & titles (`04_highlights`), tagged posts (`05_tagged`), IGTV (`06_igtv`), saved posts (`07_saved`), reposts (`08_reposts`), and single post/Reel/TV URLs.
- **Resumable & Race-Free:**
  - Pure-Go embedded SQLite (`modernc.org/sqlite`, WAL mode, compatible with existing `.reelvault.sqlite3` `archive` tables) + atomic `state.json` cursors.
  - Exact 64-bit Instagram `pk`/media ID preservation (`json.Number` decoding).
  - HTTP `Range` `.part` resume with `sync.Pool` 64 KB buffers, streaming SHA-256 checksums, and byte verification.
  - Streaming `ZIP_STORED` Zip64 writer (atomic `.zip.part` → `.zip`, never overwrites a clean previous ZIP on error or cancel).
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

### Updating Later

Just run:

```bash
reelvault update          # Download, verify SHA-256, and replace in place
reelvault update --check  # Check if a newer release is available without installing
reelvault update --force  # Reinstall the latest release
reelvault version         # Print the installed version
```

Every push to `main` that passes CI automatically publishes a new GitHub Release via `.github/workflows/release.yml` (cross-compiled static binaries + `SHA256SUMS`), so `reelvault update` always pulls the latest version — matching the `ai-workflow update` workflow.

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

# Archive a public profile (posts, reels, profile pic/info + sibling .zip):
reelvault https://www.instagram.com/example_creator/ --output "D:\Archives"

# Authenticated run with Netscape cookies.txt (stories, highlights, reposts, etc.):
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
```

---

## CLI Reference

| Flag | Default | Purpose |
| --- | --- | --- |
| `--output PATH` | `reelvault-archives` | Destination folder for archives and ZIP files |
| `--from-file PATH` | `""` | Batch targets file (validated upfront before network calls) |
| `--include SECTIONS` | mode default | Comma-separated sections (`profile,posts,reels,stories,highlights,reposts,tagged,igtv,saved,all`) |
| `--exclude SECTIONS` | `""` | Comma-separated sections to skip |
| `--since` / `--until` | `""` | Inclusive UTC bounds (`YYYY-MM-DD`, `YYYY-MM-DDTHH:MM:SS`, or `RFC3339`) |
| `--max-count N` | `0` | Max items per section (`0` = unlimited) |
| `--only-videos` / `--only-photos` | `false` | Filter to video-only or photo-only items |
| `--workers N` | `4` | Concurrent CDN download workers (`1..8`) |
| `--delay S` | `1.5` | Minimum jittered delay between Instagram API requests |
| `--retries N` / `--retry-wait S` | `2` / `20.0` | Bounded exponential backoff (`0..5`) for `transient` / `429` |
| `--fast-update` | `false` | Stop scanning once archived non-pinned items are reached |
| `--dedupe-reels` | `false` | Skip Reels already archived under `posts` |
| `--no-resume` | `false` | Disable SQLite/cursor resume tracking |
| `--no-zip` | `false` | Skip creating sibling `<folder>.zip` archive |
| `--no-thumbnails` / `--no-metadata` | `false` | Skip preview thumbnails or JSON sidecars |
| `--flat` | `false` | Keep flat layout instead of numbered folders |
| `--manifest` | `false` | Write `<folder>.manifest.json` (schema v2) |
| `--cookies-file PATH` | `""` | Netscape `cookies.txt` path (read in memory only) |
| `--cookies-from-browser firefox` | `""` | Import cookies from local Firefox profile |
| `--no-cookies` | `false` | Ignore saved/`REELVAULT_COOKIES_FILE` cookies |
| `--allow-private` | `false` | Allow archiving followed private accounts when authenticated |
| `--dry-run` / `--full-preview` | `false` | Preview profile/counts without downloading |
| `--audit` / `--clean-temp` / `--organize` | `false` | Audit health, clean `.part`/`.temp`/`.ytdl`, organize folders |
| `--doctor` / `--version` | `false` | Zero-network local diagnostics or version |
| `--no-tui` / `--json` / `--no-color` | `false` | Disable TUI, emit JSON/JSONL, or disable ANSI color |
| `-q, --quiet` / `-v, --verbose` | `false` | Control terminal verbosity |

---

## Archive Layout

```text
<output>/<username>/
  INDEX.md
  00_profile/       # profile pic, profile_info.txt, metadata/
  01_posts/         # photos/, videos/, carousels/<date>_<post_id>/, thumbnails/, metadata/
  02_reels/         # videos/, thumbnails/, metadata/
  03_stories/       # active stories (authenticated)
  04_highlights/    # <NN>_<title>_<id>/ (cover, title.txt, photos/, videos/, metadata/)
  05_tagged/        # tagged posts (authenticated)
  06_igtv/          # long-form video section
  07_saved/         # own saved posts (authenticated)
  08_reposts/       # reposts tab
```

Sibling files beside `<output>/<username>/`: `<username>.reelvault.sqlite3`, `<username>.reelvault.state.json` (cleared on clean completion), `<username>.zip`, and optional `<username>.manifest.json`.

---

## Verification

```bash
go vet ./...
go test ./...
go test -race ./...
CGO_ENABLED=0 go build -ldflags="-s -w" -o reelvault.exe ./cmd/reelvault
```

Optional: if `ffmpeg` is installed on `PATH`, `--doctor` detects it automatically for DASH muxing workflows; otherwise ReelVault uses Instagram's progressive MP4 streams with zero external dependencies.
