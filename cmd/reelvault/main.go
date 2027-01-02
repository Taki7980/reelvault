package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Taki7980/reelvault/internal/browserlogin"
	"github.com/Taki7980/reelvault/internal/companions"
	"github.com/Taki7980/reelvault/internal/config"
	"github.com/Taki7980/reelvault/internal/cookies"
	"github.com/Taki7980/reelvault/internal/dedupe"
	"github.com/Taki7980/reelvault/internal/doctor"
	"github.com/Taki7980/reelvault/internal/fsutil"
	"github.com/Taki7980/reelvault/internal/gallery"
	"github.com/Taki7980/reelvault/internal/importer"
	"github.com/Taki7980/reelvault/internal/instagram"
	"github.com/Taki7980/reelvault/internal/layout"
	"github.com/Taki7980/reelvault/internal/login"
	"github.com/Taki7980/reelvault/internal/store"
	"github.com/Taki7980/reelvault/internal/target"
	"github.com/Taki7980/reelvault/internal/tui"
	"github.com/Taki7980/reelvault/internal/updater"
	"github.com/Taki7980/reelvault/internal/version"
	"golang.org/x/term"
)

type cliFlags struct {
	output             string
	fromFile           string
	cookiesFile        string
	cookiesFromBrowser string
	noCookies          bool
	include            string
	exclude            string
	since              string
	until              string
	maxCount           int
	onlyVideos         bool
	onlyPhotos         bool
	allowPrivate       bool
	fastUpdate         bool
	noResume           bool
	dedupeReels        bool
	noThumbnails       bool
	noMetadata         bool
	noZip              bool
	format             string
	layoutMode         string
	flat               bool
	manifest           bool
	dryRun             bool
	fullPreview        bool
	audit              bool
	cleanTemp          bool
	organize           bool
	doctor             bool
	version            bool
	quiet              bool
	verbose            bool
	noColor            bool
	noTUI              bool
	jsonMode           bool
	retries            int
	retryWait          float64
	delay              float64
	workers            int
	mode               string
	proxyURL           string
	noTLSFingerprint   bool
	extractAudio       bool
	embedMetadata      bool
	transcribe         bool
	hardlinkDedupe     bool
	ytdlpFallback      bool
	noGallery          bool
}

func main() {
	if exe, err := os.Executable(); err == nil {
		updater.CleanupOld(exe)
	}
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) > 0 {
		switch strings.ToLower(args[0]) {
		case "update":
			return runUpdate(args[1:])
		case "login":
			return runLogin(args[1:])
		case "logout":
			return runLogout(args[1:])
		case "search":
			return runSearch(args[1:])
		case "serve":
			return runServe(args[1:])
		case "dedupe":
			return runDedupe(args[1:])
		case "watch":
			return runWatch(args[1:])
		case "sync-all":
			return runSyncAll(args[1:])
		case "import":
			return runImport(args[1:])
		case "version":
			fmt.Printf("reelvault %s (pure-go)\n", version.Version)
			return 0
		}
	}
	var f cliFlags
	fs := flag.NewFlagSet("reelvault", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "ReelVault %s, Instagram Archiver CLI (pure Go, single binary)\n\n", version.Version)
		fmt.Fprintln(os.Stderr, "Usage:")
		fmt.Fprintln(os.Stderr, "  reelvault                         Launch interactive Vault TUI")
		fmt.Fprintln(os.Stderr, "  reelvault [flags] <target...>     Archive Instagram profiles/posts/reels")
		fmt.Fprintln(os.Stderr, "  reelvault login [--check] [--out path] [--timeout 10m] [--browser path]")
		fmt.Fprintln(os.Stderr, "  reelvault logout                  Delete the saved login from this computer")
		fmt.Fprintln(os.Stderr, "  reelvault search [--dir root] [--limit 50] <query>")
		fmt.Fprintln(os.Stderr, "  reelvault serve [--addr 127.0.0.1:8765] [archive-dir]")
		fmt.Fprintln(os.Stderr, "  reelvault dedupe [--max-distance 6] [--apply] [--remove] [dir]")
		fmt.Fprintln(os.Stderr, "  reelvault watch add|remove|list [target]")
		fmt.Fprintln(os.Stderr, "  reelvault sync-all [--fast-update] [--output dir]")
		fmt.Fprintln(os.Stderr, "  reelvault import [--name name] [--output dir] <meta.zip|instaloader_dir>")
		fmt.Fprintln(os.Stderr, "  reelvault update [--check|--force|--version X.Y.Z]")
		fmt.Fprintln(os.Stderr, "                                    Update to the latest GitHub release (SHA-256 verified)")
		fmt.Fprintln(os.Stderr, "  reelvault version                 Print version")
		fmt.Fprintln(os.Stderr, "\nFlags:")
		fs.PrintDefaults()
	}
	fs.StringVar(&f.output, "output", "", "Destination folder for archives and ZIP files")
	fs.StringVar(&f.fromFile, "from-file", "", "Batch targets file (one URL/@handle/ID per line)")
	fs.StringVar(&f.cookiesFile, "cookies-file", "", "Netscape cookies.txt path (read in memory only)")
	fs.StringVar(&f.cookiesFromBrowser, "cookies-from-browser", "", "Import browser cookies (firefox)")
	fs.BoolVar(&f.noCookies, "no-cookies", false, "Ignore saved/env cookies and run public-only")
	fs.StringVar(&f.include, "include", "", "Comma-separated sections (profile,posts,reels,reposts,stories,highlights,tagged,saved,all)")
	fs.StringVar(&f.exclude, "exclude", "", "Comma-separated sections to skip")
	fs.StringVar(&f.since, "since", "", "Inclusive UTC start date (YYYY-MM-DD or RFC3339)")
	fs.StringVar(&f.until, "until", "", "Inclusive UTC end date (YYYY-MM-DD or RFC3339)")
	fs.IntVar(&f.maxCount, "max-count", 0, "Max items per section")
	fs.BoolVar(&f.onlyVideos, "only-videos", false, "Keep only video posts")
	fs.BoolVar(&f.onlyPhotos, "only-photos", false, "Keep only photo posts")
	fs.BoolVar(&f.allowPrivate, "allow-private", false, "Allow archiving followed private accounts when authenticated")
	fs.BoolVar(&f.fastUpdate, "fast-update", false, "Stop scanning once archived non-pinned items are reached")
	fs.BoolVar(&f.noResume, "no-resume", false, "Disable the local search and update index")
	fs.BoolVar(&f.dedupeReels, "dedupe-reels", false, "Skip Reels already archived under posts")
	fs.BoolVar(&f.noThumbnails, "no-thumbnails", false, "Skip downloading video preview thumbnails")
	fs.BoolVar(&f.noMetadata, "no-metadata", false, "Skip writing JSON sidecar metadata")
	fs.BoolVar(&f.noZip, "no-zip", false, "Alias for --format folder")
	fs.StringVar(&f.format, "format", "folder", "Save as folder or zip")
	fs.StringVar(&f.layoutMode, "layout", "clean", "Folder structure: clean, organized, or flat")
	fs.BoolVar(&f.flat, "flat", false, "Alias for --layout flat")
	fs.BoolVar(&f.manifest, "manifest", false, "Write <folder>.manifest.json run summary")
	fs.BoolVar(&f.dryRun, "dry-run", false, "Inspect profile/counts without downloading")
	fs.BoolVar(&f.fullPreview, "full-preview", false, "Scan all pages during preview")
	fs.BoolVar(&f.audit, "audit", false, "Audit archives under --output")
	fs.BoolVar(&f.cleanTemp, "clean-temp", false, "Remove leftover .part/.temp/.ytdl files during --audit")
	fs.BoolVar(&f.organize, "organize", false, "Organize flat media files into numbered folders")
	fs.BoolVar(&f.doctor, "doctor", false, "Run zero-network local environment diagnostics")
	fs.BoolVar(&f.version, "version", false, "Print version")
	fs.BoolVar(&f.version, "V", false, "Print version")
	fs.BoolVar(&f.quiet, "quiet", false, "Suppress non-error output")
	fs.BoolVar(&f.quiet, "q", false, "Suppress non-error output")
	fs.BoolVar(&f.verbose, "verbose", false, "Verbose progress output")
	fs.BoolVar(&f.verbose, "v", false, "Verbose progress output")
	fs.BoolVar(&f.noColor, "no-color", false, "Disable ANSI colors")
	fs.BoolVar(&f.noTUI, "no-tui", false, "Disable interactive Vault TUI")
	fs.BoolVar(&f.jsonMode, "json", false, "Emit JSON / JSONL output in non-interactive mode")
	fs.IntVar(&f.retries, "retries", 2, "Bounded retries for transient/429 errors (0..5)")
	fs.Float64Var(&f.retryWait, "retry-wait", 20.0, "Base retry backoff wait in seconds")
	fs.Float64Var(&f.delay, "delay", 1.5, "Minimum jittered delay between API calls in seconds")
	fs.IntVar(&f.workers, "workers", 4, "Concurrent CDN media download workers (1..8)")
	fs.StringVar(&f.mode, "mode", "balanced", "Throughput preset: safe (2w/2.5s/3r), balanced (4w/1.5s/2r), fast (8w/0.8s/2r)")
	fs.StringVar(&f.proxyURL, "proxy", "", "HTTP/HTTPS/SOCKS5 proxy URL")
	fs.BoolVar(&f.noTLSFingerprint, "no-tls-fingerprint", false, "Disable Chrome uTLS/HTTP2 fingerprint client")
	fs.BoolVar(&f.extractAudio, "extract-audio", false, "Extract .m4a audio sidecars via optional FFmpeg")
	fs.BoolVar(&f.embedMetadata, "embed-metadata", false, "Embed caption/date/location EXIF/XMP via optional ExifTool")
	fs.BoolVar(&f.transcribe, "transcribe", false, "Transcribe videos to .txt/.srt via optional Whisper CLI")
	fs.BoolVar(&f.hardlinkDedupe, "hardlink-dedupe", false, "Show Reels that are also posts in both folders without using extra space")
	fs.BoolVar(&f.ytdlpFallback, "ytdlp-fallback", false, "Fallback to optional yt-dlp if native media extraction fails")
	fs.BoolVar(&f.noGallery, "no-gallery", false, "Skip generating offline gallery.html after archiving")

	// The full help would bury a one-line mistake, so it is only shown when asked for.
	showHelp := fs.Usage
	fs.Usage = func() {}

	// Support both "reelvault --format zip @user" and "@user --format zip".
	var rawTargets []string
	for len(args) > 0 {
		if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
			showHelp()
			return 0
		} else if err != nil {
			fmt.Fprintln(os.Stderr, "Run \"reelvault --help\" to see every option.")
			return 2
		}
		rest := fs.Args()
		if len(rest) == 0 {
			break
		}
		if n := len(args) - len(rest); n > 0 && args[n-1] == "--" {
			rawTargets = append(rawTargets, rest...)
			break
		}
		rawTargets = append(rawTargets, rest[0])
		args = rest[1:]
	}
	if f.format != "folder" && f.format != "zip" || f.noZip && f.format == "zip" {
		fmt.Fprintln(os.Stderr, "Choose --format folder or --format zip. --no-zip requires folder.")
		return 2
	}
	switch strings.ToLower(strings.TrimSpace(f.layoutMode)) {
	case "clean", "organized", "flat":
		f.layoutMode = strings.ToLower(strings.TrimSpace(f.layoutMode))
	default:
		fmt.Fprintln(os.Stderr, "Choose --layout clean, organized, or flat.")
		return 2
	}
	if f.version {
		fmt.Printf("reelvault %s (pure-go)\n", version.Version)
		return 0
	}
	setFlags := make(map[string]bool)
	fs.Visit(func(fl *flag.Flag) {
		setFlags[fl.Name] = true
	})
	cfg := loadConfig()
	if !setFlags["format"] && !setFlags["no-zip"] && !cfg.NoZip {
		f.format = "zip"
	}
	if !setFlags["layout"] && !setFlags["flat"] && cfg.Layout != "" {
		f.layoutMode = layout.NormalizeLayout(cfg.Layout, false)
	}
	if f.flat {
		f.layoutMode = layout.LayoutFlat
	}
	if !setFlags["mode"] && cfg.Mode != "" {
		f.mode = cfg.Mode
	}
	if !setFlags["proxy"] && cfg.ProxyURL != "" {
		f.proxyURL = cfg.ProxyURL
	}
	if !setFlags["no-tls-fingerprint"] && !cfg.TLSFingerprint {
		f.noTLSFingerprint = true
	}
	if !setFlags["extract-audio"] && cfg.ExtractAudio {
		f.extractAudio = true
	}
	if !setFlags["embed-metadata"] && cfg.EmbedMetadata {
		f.embedMetadata = true
	}
	if !setFlags["transcribe"] && cfg.Transcribe {
		f.transcribe = true
	}
	if !setFlags["hardlink-dedupe"] && cfg.HardlinkDedupe {
		f.hardlinkDedupe = true
	}
	if !setFlags["ytdlp-fallback"] && cfg.UseYTDLPFallback {
		f.ytdlpFallback = true
	}
	tools := companions.Detect()
	if err := applyModePreset(&f, setFlags); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 2
	}
	if f.onlyVideos && f.onlyPhotos {
		fmt.Fprintln(os.Stderr, "error: --only-videos and --only-photos are mutually exclusive")
		return 2
	}
	if f.cookiesFile != "" && f.cookiesFromBrowser != "" {
		fmt.Fprintln(os.Stderr, "error: --cookies-file and --cookies-from-browser are mutually exclusive")
		return 2
	}
	if f.maxCount < 0 || f.retries < 0 || f.retries > 5 || f.retryWait < 0 || f.delay < 0 {
		fmt.Fprintln(os.Stderr, "error: invalid numeric flag (retries must be 0..5; max-count/retry-wait/delay must be >= 0)")
		return 2
	}
	if f.workers < 1 || f.workers > 8 {
		fmt.Fprintln(os.Stderr, "error: --workers must be between 1 and 8")
		return 2
	}

	if f.output == "" {
		if cfg.DefaultOutput != "" {
			f.output = cfg.DefaultOutput
		} else {
			f.output = "reelvault-archives"
		}
	}
	// A login named for this run wins over the saved one.
	namedLogin := f.cookiesFile != "" || f.cookiesFromBrowser != "" || os.Getenv("REELVAULT_COOKIES_FILE") != ""
	if !namedLogin && !f.noCookies && cfg.CookiesFile != "" {
		if _, err := os.Stat(cfg.CookiesFile); err == nil {
			f.cookiesFile = cfg.CookiesFile
		}
	}
	if f.noColor || os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		f.noColor = true
	}

	jar, cookieErr := cookies.Resolve(f.cookiesFile, f.cookiesFromBrowser, f.noCookies)
	if cookieErr != nil && !namedLogin {
		// A damaged saved login must not lock the user out of the screen where they can replace it.
		fmt.Fprintf(os.Stderr, "warning: the saved login could not be read, so this run is signed out: %v\n", cookieErr)
		jar, f.cookiesFile, cookieErr = nil, "", nil
	}
	if cookieErr != nil && (f.cookiesFile != "" || f.cookiesFromBrowser != "") {
		fmt.Fprintf(os.Stderr, "cookie error: %v\n", cookieErr)
		return 2
	}
	if jar == nil {
		jar = &cookies.Jar{SourceKind: cookies.SourceNone}
	}

	isTTY := term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))

	// Zero-network doctor
	if f.doctor {
		sum := jar.Summary(time.Now())
		drives := fsutil.ListDrives()
		dLabels := make([]string, 0, len(drives))
		for _, d := range drives {
			if d.TotalBytes > 0 {
				dLabels = append(dLabels, fmt.Sprintf("%s (%s free)", d.Root, fsutil.FormatBytesUint(d.FreeBytes)))
			} else {
				dLabels = append(dLabels, d.Root)
			}
		}
		tlsProf := "Chrome uTLS/HTTP2"
		if f.noTLSFingerprint {
			tlsProf = "stdlib HTTP/2"
		}
		checks := doctor.Run(doctor.Options{
			Version:        version.Version,
			OutputDir:      f.output,
			CookiesSummary: jar.String(),
			HasSessionID:   sum.HasSessionID && !sum.Expired,
			AuthSource:     sum.SourceKind,
			FFmpegPath:     tools.FFmpeg,
			YTDLPPath:      tools.YTDLP,
			ExifToolPath:   tools.ExifTool,
			WhisperPath:    tools.Whisper,
			TLSProfile:     tlsProf,
			IsTTY:          isTTY,
			ColorEnabled:   !f.noColor,
			Drives:         dLabels,
		})
		if f.jsonMode {
			_ = json.NewEncoder(os.Stdout).Encode(checks)
		} else {
			fmt.Print(doctor.FormatReport(checks))
		}
		if doctor.Healthy(checks) {
			return 0
		}
		return 1
	}

	// Audit / clean-temp
	if f.audit {
		folders, err := layout.FindArchiveFolders(f.output)
		if err != nil {
			fmt.Fprintf(os.Stderr, "audit error: %v\n", err)
			return 1
		}
		var reports []layout.AuditReport
		allHealthy := true
		for _, dir := range folders {
			rep, err := layout.AuditFolder(dir, f.cleanTemp)
			if err != nil {
				fmt.Fprintf(os.Stderr, "audit error on %s: %v\n", dir, err)
				return 1
			}
			if !rep.Healthy() {
				allHealthy = false
			}
			reports = append(reports, rep)
		}
		if f.jsonMode {
			_ = json.NewEncoder(os.Stdout).Encode(reports)
		} else if len(reports) == 0 {
			fmt.Printf("No archive folders found in %s\n", f.output)
		} else {
			for _, r := range reports {
				state := "OK"
				if !r.Healthy() {
					state = "WARN"
				}
				fmt.Printf("[%s] %s | media=%d size=%s zero=%d temp=%d bad_json=%d cleaned=%d\n",
					state, r.Folder, r.MediaFiles, fsutil.FormatBytes(r.TotalBytes),
					len(r.ZeroByteFiles), len(r.TempFiles), len(r.CorruptJSON), r.CleanedFiles)
			}
		}
		if allHealthy {
			return 0
		}
		return 1
	}

	// Organize
	if f.organize {
		folders, err := layout.FindArchiveFolders(f.output)
		if err != nil {
			fmt.Fprintf(os.Stderr, "organize error: %v\n", err)
			return 1
		}
		totalMoved := 0
		for _, dir := range folders {
			n, err := layout.OrganizeFlatFiles(dir, "posts")
			if err != nil {
				fmt.Fprintf(os.Stderr, "organize error on %s: %v\n", dir, err)
				return 1
			}
			totalMoved += n
		}
		fmt.Printf("Organized %d file(s) across %d archive(s)\n", totalMoved, len(folders))
		return 0
	}

	// Collect CLI targets
	if f.fromFile != "" {
		loaded, err := target.LoadTargetsFromFile(f.fromFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "from-file error: %v\n", err)
			return 2
		}
		rawTargets = append(rawTargets, loaded...)
	}

	// Interactive Vault TUI mode when no targets given and running in a TTY
	if len(rawTargets) == 0 && isTTY && !f.noTUI {
		if setFlags["format"] || f.noZip {
			cfg.NoZip = f.format == "folder"
		}
		m := tui.NewModel(version.Version, cfg, jar, f.noColor)
		p := tea.NewProgram(m)
		if _, err := p.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "tui error: %v\n", err)
			return 1
		}
		return 0
	}

	if len(rawTargets) == 0 {
		fmt.Fprintln(os.Stderr, "No targets specified. Run interactively in a terminal or pass a target (e.g. reelvault --dry-run @username).")
		return 2
	}

	since, err := parseDateBound(f.since, false)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid --since: %v\n", err)
		return 2
	}
	until, err := parseDateBound(f.until, true)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid --until: %v\n", err)
		return 2
	}
	if since != nil && until != nil && since.After(*until) {
		fmt.Fprintln(os.Stderr, "error: --since cannot be after --until")
		return 2
	}

	var incSecs, excSecs []string
	if f.include != "" {
		incSecs, err = target.ParseSections(f.include)
		if err != nil {
			fmt.Fprintf(os.Stderr, "invalid --include: %v\n", err)
			return 2
		}
	}
	if f.exclude != "" {
		excSecs, err = target.ParseSections(f.exclude)
		if err != nil {
			fmt.Fprintf(os.Stderr, "invalid --exclude: %v\n", err)
			return 2
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	client := instagram.NewClient(instagram.ClientOptions{
		Cookies:           jar,
		DelaySeconds:      f.delay,
		MaxRetries:        f.retries,
		RetryWait:         time.Duration(f.retryWait * float64(time.Second)),
		ProxyURL:          f.proxyURL,
		UseTLSFingerprint: !f.noTLSFingerprint,
	})
	sink := tui.NewPlainProgressSink(os.Stderr, f.jsonMode, f.quiet)

	// Validate ALL targets upfront before making any network calls.
	parsedTargets := make([]target.Target, 0, len(rawTargets))
	for _, raw := range rawTargets {
		t, err := target.ParseTarget(raw)
		if err != nil {
			fmt.Fprintf(os.Stderr, "invalid target %q: %v\n", raw, err)
			return 2
		}
		parsedTargets = append(parsedTargets, t)
	}

	if !jar.IsAuthenticated() && !f.noCookies && !f.quiet && !f.jsonMode {
		fmt.Fprintln(os.Stderr, signedOutHint(jar))
	}

	actionNeeded := false
	defer func() {
		if err := login.Refresh(f.cookiesFile, jar, client.Jar()); err != nil {
			fmt.Fprintf(os.Stderr, "warning: the renewed login could not be saved: %v\n", err)
		}
		if actionNeeded {
			fmt.Fprintln(os.Stderr, "Run \"reelvault login\" to finish what Instagram asks for. Until then, --no-cookies still saves public posts and reels.")
		}
	}()

	exitCode := 0
	for _, t := range parsedTargets {
		raw := t.Raw
		if f.dryRun {
			sum, err := client.LookupProfile(ctx, t, f.fullPreview, sink)
			if err != nil {
				actionNeeded = actionNeeded || instagram.NeedsAccountAction(err.Error())
				fmt.Fprintf(os.Stderr, "lookup error for %s: %v\n", raw, err)
				exitCode = 1
				continue
			}
			if f.jsonMode {
				_ = json.NewEncoder(os.Stdout).Encode(sum)
			} else if sum.Profile != nil {
				p := sum.Profile
				fmt.Printf("@%s (%s) | ID=%d | private=%t verified=%t | followers=%d media=%d\n",
					p.Username, p.FullName, p.ID, p.IsPrivate, p.IsVerified, p.FollowerCount, p.MediaCount)
				fmt.Printf("  posts=%d (partial=%t) reels=%d videos=%d carousels=%d\n",
					sum.PostsCount.Count, sum.PostsCount.Partial, sum.ReelsCount.Count, sum.VideosCount.Count, sum.CarouselCount)
			} else if sum.SingleMedia != nil {
				fmt.Printf("media %s (%s) by @%s | slides=%d\n",
					t.Shortcode, t.MediaKind, sum.SingleMedia.OwnerUser, len(sum.SingleMedia.Slides))
			}
			continue
		}

		var secs []string
		if len(incSecs) > 0 || len(excSecs) > 0 {
			secs = target.ResolveSections(incSecs, excSecs, jar.IsAuthenticated())
		}
		opts := instagram.SyncOptions{
			OutputDir:        f.output,
			Sections:         secs,
			Since:            since,
			Until:            until,
			MaxCount:         f.maxCount,
			OnlyVideos:       f.onlyVideos,
			OnlyPhotos:       f.onlyPhotos,
			AllowPrivate:     f.allowPrivate,
			FastUpdate:       f.fastUpdate,
			DedupeReels:      f.dedupeReels,
			HardlinkDedupe:   f.hardlinkDedupe,
			NoResume:         f.noResume,
			ZipOnly:          f.format == "zip",
			NoThumbnails:     f.noThumbnails,
			NoMetadata:       f.noMetadata,
			NoGallery:        f.noGallery,
			Flat:             f.flat || f.layoutMode == layout.LayoutFlat,
			Layout:           f.layoutMode,
			WriteManifest:    f.manifest,
			ExtractAudio:     f.extractAudio,
			EmbedMetadata:    f.embedMetadata,
			Transcribe:       f.transcribe,
			UseYTDLPFallback: f.ytdlpFallback,
			MaxWorkers:       f.workers,
			DelaySeconds:     f.delay,
			MaxRetries:       f.retries,
			RetryWait:        time.Duration(f.retryWait * float64(time.Second)),
			FFmpegPath:       tools.FFmpeg,
			YTDLPPath:        tools.YTDLP,
			ExifToolPath:     tools.ExifTool,
			WhisperPath:      tools.Whisper,
			CookiesFile:      f.cookiesFile,
			IsAuthenticated:  jar.IsAuthenticated(),
		}
		res, err := client.SyncTarget(ctx, t, opts, sink)
		if err != nil {
			if ctx.Err() != nil {
				return 130
			}
			actionNeeded = actionNeeded || instagram.NeedsAccountAction(err.Error())
			fmt.Fprintf(os.Stderr, "archive error for %s: %v\n", raw, err)
			exitCode = 1
			continue
		}
		for _, msg := range res.SectionErrors {
			actionNeeded = actionNeeded || instagram.NeedsAccountAction(msg)
		}
		if f.jsonMode {
			_ = json.NewEncoder(os.Stdout).Encode(res)
		} else if !f.quiet {
			status := "Complete"
			if !res.Complete {
				status = "Partial"
			}
			fmt.Printf("%s  @%s  %s\n%d saved  %d skipped  %d failed\n", status, res.Username, res.OutputPath(), res.Downloaded, res.Skipped, res.Failed)
			if len(res.SectionItems) > 0 {
				var parts []string
				for _, sec := range res.SectionsRequested {
					if n, ok := res.SectionItems[sec]; ok {
						parts = append(parts, fmt.Sprintf("%s=%d", sec, n))
					}
				}
				if len(parts) > 0 {
					fmt.Printf("sections: %s\n", strings.Join(parts, "  "))
				}
			}
			for _, note := range res.Notes {
				fmt.Printf("note: %s\n", note)
			}
			if len(res.Unavailable) > 0 {
				fmt.Printf("unavailable (deleted on Instagram): %d\n", len(res.Unavailable))
			}
			for section, msg := range res.SectionErrors {
				fmt.Fprintf(os.Stderr, "%s: %s\n", section, msg)
			}
		}
		if !res.Complete {
			exitCode = 1
		}
	}
	return exitCode
}

func applyModePreset(f *cliFlags, explicit map[string]bool) error {
	switch strings.ToLower(strings.TrimSpace(f.mode)) {
	case "", "balanced":
		// Defaults already match balanced (4 workers, 1.5s delay, 2 retries).
		return nil
	case "safe":
		if !explicit["workers"] {
			f.workers = 2
		}
		if !explicit["delay"] {
			f.delay = 2.5
		}
		if !explicit["retries"] {
			f.retries = 3
		}
		return nil
	case "fast":
		if !explicit["workers"] {
			f.workers = 8
		}
		if !explicit["delay"] {
			f.delay = 0.8
		}
		if !explicit["retries"] {
			f.retries = 2
		}
		return nil
	default:
		return fmt.Errorf("invalid --mode %q (expected safe, balanced, or fast)", f.mode)
	}
}

func parseDateBound(raw string, endOfDay bool) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		u := t.UTC()
		return &u, nil
	}
	if t, err := time.Parse("2006-01-02T15:04:05", raw); err == nil {
		u := t.UTC()
		return &u, nil
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		if endOfDay {
			t = t.Add(23*time.Hour + 59*time.Minute + 59*time.Second)
		}
		u := t.UTC()
		return &u, nil
	}
	return nil, fmt.Errorf("expected YYYY-MM-DD, YYYY-MM-DDTHH:MM:SS, or RFC3339, got %q", raw)
}

func runUpdate(args []string) int {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	checkOnly := fs.Bool("check", false, "Check whether a newer release is available without installing")
	force := fs.Bool("force", false, "Reinstall even if already on the latest version")
	targetVer := fs.String("version", "", "Install a specific release version (e.g. 1.0.1)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "update: unexpected argument(s): %s\n", strings.Join(fs.Args(), " "))
		return 2
	}

	token := os.Getenv("GITHUB_TOKEN")
	if token == "" {
		token = os.Getenv("GH_TOKEN")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	res, err := updater.Run(ctx, updater.Options{
		CurrentVersion: version.Version,
		TargetVersion:  *targetVer,
		CheckOnly:      *checkOnly,
		Force:          *force,
		AuthToken:      token,
		Progress: func(downloaded, total int64) {
			if total > 0 {
				pct := float64(downloaded) * 100 / float64(total)
				rem := 100 - pct
				if rem < 0 {
					rem = 0
				}
				fmt.Fprintf(os.Stderr, "\rDownloading update: %.1f%% (%.1f%% remaining) [%s / %s]",
					pct, rem, fsutil.FormatBytes(downloaded), fsutil.FormatBytes(total))
			}
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "\nupdate error: %v\n", err)
		return 1
	}
	if res.Updated {
		fmt.Fprintln(os.Stderr)
		fmt.Printf("Updated reelvault %s -> %s at %s (SHA-256 verified: %s)\n",
			res.CurrentVersion, res.LatestVersion, res.ExecutablePath, res.SHA256[:12])
		return 0
	}
	if *checkOnly {
		if res.UpdateAvail {
			fmt.Printf("Update available: reelvault %s -> %s (run: reelvault update)\n",
				res.CurrentVersion, res.LatestVersion)
		} else {
			fmt.Printf("reelvault %s is up to date (latest: %s)\n",
				res.CurrentVersion, res.LatestVersion)
		}
		return 0
	}
	fmt.Printf("reelvault %s is already the latest release\n", res.CurrentVersion)
	return 0
}

// signedOutHint explains why a run will find less than the user may expect.
func signedOutHint(jar *cookies.Jar) string {
	why := "Not signed in"
	if jar.HasSessionID() {
		why = "Your saved Instagram login has expired"
	}
	return why + ": only public posts and reels can be saved. Run \"reelvault login\" to also get reposts, stories, highlights and tagged posts."
}

func runLogin(args []string) int {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	check := fs.Bool("check", false, "Ask Instagram whether the saved login works, then exit")
	outPath := fs.String("out", "", "Write the login to this cookies.txt as readable text instead of saving it in ReelVault")
	timeout := fs.Duration("timeout", 10*time.Minute, "Maximum time to wait for the login in the browser")
	browser := fs.String("browser", "", "Optional explicit path to Chrome/Edge/Brave binary")
	noSave := fs.Bool("no-save-config", false, "Do not write the login path to config.json (a login at the default path is still found)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	cfg := loadConfig()
	checkLogin := func(ctx context.Context, jar *cookies.Jar) instagram.SessionStatus {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return instagram.NewClient(instagram.ClientOptions{
			Cookies: jar, ProxyURL: cfg.ProxyURL, UseTLSFingerprint: cfg.TLSFingerprint,
		}).CheckSession(ctx)
	}
	saved := &cookies.Jar{SourceKind: cookies.SourceNone}
	if cfg.CookiesFile != "" {
		jar, err := cookies.LoadFile(cfg.CookiesFile)
		switch {
		case err == nil:
			saved = jar
		case !errors.Is(err, os.ErrNotExist):
			fmt.Fprintf(os.Stderr, "warning: the saved login could not be read: %v\n", err)
		}
	}
	state := instagram.SessionStatus{State: instagram.SessionSignedOut, Message: "Not signed in. Run \"reelvault login\"."}
	if saved.IsAuthenticated() {
		state = checkLogin(ctx, saved)
	} else if saved.HasSessionID() {
		state.Message = "Your saved login has expired. Run \"reelvault login\"."
	}
	if *check {
		if state.State == instagram.SessionOK {
			fmt.Println("Signed in. Instagram accepted the saved login.")
			return 0
		}
		fmt.Println(state.Message)
		if state.State == instagram.SessionNeedsAction {
			fmt.Println("Run \"reelvault login\" to open that page.")
		}
		return 1
	}

	res, err := browserlogin.InteractiveLogin(ctx, browserlogin.Options{
		Timeout: *timeout,
		Browser: *browser,
		Saved:   saved,
		Resume:  state.State == instagram.SessionNeedsAction,
		Check:   checkLogin,
		Status: func(msg string) {
			fmt.Fprintln(os.Stderr, msg)
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "login error: %v\n", err)
		return 1
	}
	dest := strings.TrimSpace(*outPath)
	if dest != "" {
		err = cookies.WriteNetscape(dest, res.Jar)
	} else {
		dest, err = login.Save(res.Jar)
	}
	if err == nil && !*noSave {
		cfg.RememberLogin(dest)
		err = config.Save(cfg)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "login error: signed in, but the login could not be saved: %v\n", err)
		return 1
	}
	fmt.Printf("Signed in. Login saved to %s\n", dest)
	return 0
}

func runLogout(args []string) int {
	if len(args) > 0 {
		fmt.Fprintln(os.Stderr, "usage: reelvault logout")
		return 2
	}
	cfg := loadConfig()
	ownFile := cfg.CookiesFile != "" && !login.Owns(cfg.CookiesFile)
	cfg.CookiesFile = ""
	cfg.SignedOut = true
	if err := errors.Join(login.Delete(), config.Save(cfg)); err != nil {
		fmt.Fprintf(os.Stderr, "logout error: %v\n", err)
		return 1
	}
	if ownFile {
		fmt.Println("Signed out. Your own cookies file was left alone.")
	} else {
		fmt.Println("Signed out. No login is saved on this computer.")
	}
	return 0
}

// loadConfig reads the settings and moves a login from an older release into the protected file.
func loadConfig() config.Config {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not load saved config (%v); using defaults\n", err)
		return cfg
	}
	changed, err := login.Upgrade(&cfg)
	if err == nil && changed {
		err = config.Save(cfg)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: the saved login could not be moved to the protected file: %v\n", err)
	} else if changed {
		fmt.Fprintf(os.Stderr, "Your saved login is now protected in %s. The old cookies.txt was removed.\n", cfg.CookiesFile)
	}
	return cfg
}

func runSearch(args []string) int {
	fs := flag.NewFlagSet("search", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dir := fs.String("dir", "", "Root folder containing downloaded profiles")
	limit := fs.Int("limit", 50, "Max results per archive")
	jsonOut := fs.Bool("json", false, "Output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	query := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if query == "" {
		fmt.Fprintln(os.Stderr, "usage: reelvault search [--dir root] [--limit 50] <query>")
		return 2
	}
	root := *dir
	if root == "" {
		cfg, cfgErr := config.Load()
		if cfgErr != nil {
			fmt.Fprintf(os.Stderr, "warning: could not load saved config (%v); using defaults\n", cfgErr)
		}
		if cfg.DefaultOutput != "" {
			root = cfg.DefaultOutput
		} else {
			root = "reelvault-archives"
		}
	}
	paths, err := store.IndexPaths(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "search error: %v\n", err)
		return 1
	}
	ctx := context.Background()
	var all []store.SearchResult
	for _, dbPath := range paths {
		st, oErr := store.Open(dbPath)
		if oErr != nil {
			continue
		}
		hits, sErr := st.Search(ctx, query, *limit)
		if sErr == nil && len(hits) == 0 {
			archName := strings.TrimSuffix(filepath.Base(dbPath), ".reelvault.sqlite3")
			archDir := filepath.Join(root, archName)
			if fi, dErr := os.Stat(archDir); dErr == nil && fi.IsDir() {
				_, _ = st.RebuildFTSFromArchive(ctx, archDir, archName)
				hits, _ = st.Search(ctx, query, *limit)
			}
		}
		_ = st.Close()
		all = append(all, hits...)
	}
	if *jsonOut {
		_ = json.NewEncoder(os.Stdout).Encode(all)
		return 0
	}
	if len(all) == 0 {
		fmt.Printf("No matches for %q in %s\n", query, root)
		return 0
	}
	for _, h := range all {
		fmt.Printf("@%s [%s] %s | %s\n", h.Username, h.Section, h.TakenAt, h.Snippet)
	}
	return 0
}

func runServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	addr := fs.String("addr", "127.0.0.1:8765", "Loopback bind address for offline gallery viewer")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	dir := ""
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	} else {
		cfg, cfgErr := config.Load()
		if cfgErr != nil {
			fmt.Fprintf(os.Stderr, "warning: could not load saved config (%v); using defaults\n", cfgErr)
		}
		dir = cfg.DefaultOutput
		if dir == "" {
			dir = "reelvault-archives"
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	fmt.Fprintf(os.Stderr, "Serving offline ReelVault gallery at http://%s (Ctrl+C to stop)\n", *addr)
	if err := gallery.Serve(ctx, dir, *addr); err != nil {
		fmt.Fprintf(os.Stderr, "serve error: %v\n", err)
		return 1
	}
	return 0
}

func runDedupe(args []string) int {
	fs := flag.NewFlagSet("dedupe", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	maxDist := fs.Int("max-distance", 2, "Maximum pHash Hamming distance for near-duplicates (0 = exact SHA-256 only)")
	allowCarousel := fs.Bool("allow-same-carousel", false, "Allow pHash matching of slides inside the same carousel folder")
	apply := fs.Bool("apply", false, "Replace duplicate files with hardlinks to the highest-quality copy")
	removeOnly := fs.Bool("remove", false, "When combined with --apply, delete duplicate files instead of hardlinking")
	jsonOut := fs.Bool("json", false, "Output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	dir := ""
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	} else {
		cfg, cfgErr := config.Load()
		if cfgErr != nil {
			fmt.Fprintf(os.Stderr, "warning: could not load saved config (%v); using defaults\n", cfgErr)
		}
		dir = cfg.DefaultOutput
		if dir == "" {
			dir = "reelvault-archives"
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	rep, err := dedupe.Scan(ctx, dir, dedupe.Options{
		MaxDistance:       *maxDist,
		AllowSameCarousel: *allowCarousel,
		Apply:             *apply,
		RemoveOnly:        *removeOnly,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "dedupe error: %v\n", err)
		return 1
	}
	if *jsonOut {
		_ = json.NewEncoder(os.Stdout).Encode(rep)
		return 0
	}
	fmt.Printf("Scanned %d image(s) in %s: %d duplicate(s) across %d group(s) (%s reclaimable, %d applied)\n",
		rep.ScannedFiles, rep.Root, rep.TotalDupes, len(rep.Groups), fsutil.FormatBytes(rep.SavedBytes), rep.Applied)
	for _, g := range rep.Groups {
		if g.Reason == "phash" {
			fmt.Printf("  [phash d<=%d] keep %s (%s) -> %d dup(s)\n", g.MaxDist, filepath.Base(g.Keep), fsutil.FormatBytes(g.KeepBytes), len(g.Duplicates))
		} else {
			fmt.Printf("  [%s] keep %s (%s) -> %d dup(s)\n", g.Reason, filepath.Base(g.Keep), fsutil.FormatBytes(g.KeepBytes), len(g.Duplicates))
		}
	}
	return 0
}

func runWatch(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: reelvault watch add|remove|list [target]")
		return 2
	}
	cfg, cfgErr := config.Load()
	if cfgErr != nil {
		fmt.Fprintf(os.Stderr, "warning: could not load saved config (%v); using defaults\n", cfgErr)
	}
	action := strings.ToLower(args[0])
	switch action {
	case "list":
		if len(cfg.Watchlist) == 0 {
			fmt.Println("Watchlist is empty. Add targets with: reelvault watch add @username")
			return 0
		}
		for _, w := range cfg.Watchlist {
			fmt.Println(w)
		}
		return 0
	case "add":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: reelvault watch add <@username|url>")
			return 2
		}
		if _, err := target.ParseTarget(args[1]); err != nil {
			fmt.Fprintf(os.Stderr, "invalid target %q: %v\n", args[1], err)
			return 2
		}
		cfg.AddWatchTarget(args[1])
		if err := config.Save(cfg); err != nil {
			fmt.Fprintf(os.Stderr, "save config error: %v\n", err)
			return 1
		}
		fmt.Printf("Added %s to watchlist (%d total)\n", args[1], len(cfg.Watchlist))
		return 0
	case "remove", "rm", "del":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: reelvault watch remove <@username|url>")
			return 2
		}
		if cfg.RemoveWatchTarget(args[1]) {
			if err := config.Save(cfg); err != nil {
				fmt.Fprintf(os.Stderr, "save config error: %v\n", err)
				return 1
			}
			fmt.Printf("Removed %s from watchlist (%d remaining)\n", args[1], len(cfg.Watchlist))
		} else {
			fmt.Printf("%s was not in watchlist\n", args[1])
		}
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown watch action %q (expected add, remove, or list)\n", action)
		return 2
	}
}

func runSyncAll(args []string) int {
	cfg, cfgErr := config.Load()
	if cfgErr != nil {
		fmt.Fprintf(os.Stderr, "warning: could not load saved config (%v); using defaults\n", cfgErr)
	}
	if len(cfg.Watchlist) == 0 {
		fmt.Fprintln(os.Stderr, "Watchlist is empty. Add targets with: reelvault watch add @username")
		return 0
	}
	forwarded := append([]string{"--no-tui"}, args...)
	forwarded = append(forwarded, cfg.Watchlist...)
	return run(forwarded)
}

func runImport(args []string) int {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	name := fs.String("name", "", "Target archive folder name")
	out := fs.String("output", "", "Destination root folder")
	jsonOut := fs.Bool("json", false, "Output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: reelvault import [--name name] [--output dir] <meta.zip|instaloader_dir>")
		return 2
	}
	dest := *out
	if dest == "" {
		cfg, cfgErr := config.Load()
		if cfgErr != nil {
			fmt.Fprintf(os.Stderr, "warning: could not load saved config (%v); using defaults\n", cfgErr)
		}
		dest = cfg.DefaultOutput
		if dest == "" {
			dest = "reelvault-archives"
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	res, err := importer.Import(ctx, fs.Arg(0), dest, *name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "import error: %v\n", err)
		return 1
	}
	if *jsonOut {
		_ = json.NewEncoder(os.Stdout).Encode(res)
		return 0
	}
	fmt.Printf("Imported %d item(s) (%d skipped, %s) from %s -> %s\n",
		res.Imported, res.Skipped, fsutil.FormatBytes(res.BytesCopied), res.SourceKind, res.ArchiveDir)
	if res.GalleryPath != "" {
		fmt.Printf("Gallery: %s\n", res.GalleryPath)
	}
	return 0
}
