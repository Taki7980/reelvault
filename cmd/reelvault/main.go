package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Taki7980/reelvault/internal/config"
	"github.com/Taki7980/reelvault/internal/cookies"
	"github.com/Taki7980/reelvault/internal/doctor"
	"github.com/Taki7980/reelvault/internal/fsutil"
	"github.com/Taki7980/reelvault/internal/instagram"
	"github.com/Taki7980/reelvault/internal/layout"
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
		case "version":
			fmt.Printf("reelvault %s (pure-go)\n", version.Version)
			return 0
		}
	}
	var f cliFlags
	fs := flag.NewFlagSet("reelvault", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "ReelVault %s — Instagram Archiver CLI (pure Go, single binary)\n\n", version.Version)
		fmt.Fprintln(os.Stderr, "Usage:")
		fmt.Fprintln(os.Stderr, "  reelvault                         Launch interactive Vault TUI")
		fmt.Fprintln(os.Stderr, "  reelvault [flags] <target...>     Archive Instagram profiles/posts/reels")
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
	fs.StringVar(&f.include, "include", "", "Comma-separated sections (profile,posts,reels,stories,highlights,reposts,tagged,igtv,saved,all)")
	fs.StringVar(&f.exclude, "exclude", "", "Comma-separated sections to skip")
	fs.StringVar(&f.since, "since", "", "Inclusive UTC start date (YYYY-MM-DD or RFC3339)")
	fs.StringVar(&f.until, "until", "", "Inclusive UTC end date (YYYY-MM-DD or RFC3339)")
	fs.IntVar(&f.maxCount, "max-count", 0, "Max items per section")
	fs.BoolVar(&f.onlyVideos, "only-videos", false, "Keep only video posts")
	fs.BoolVar(&f.onlyPhotos, "only-photos", false, "Keep only photo posts")
	fs.BoolVar(&f.allowPrivate, "allow-private", false, "Allow archiving followed private accounts when authenticated")
	fs.BoolVar(&f.fastUpdate, "fast-update", false, "Stop scanning once archived non-pinned items are reached")
	fs.BoolVar(&f.noResume, "no-resume", false, "Disable SQLite/cursor resume tracking")
	fs.BoolVar(&f.dedupeReels, "dedupe-reels", false, "Skip Reels already archived under posts")
	fs.BoolVar(&f.noThumbnails, "no-thumbnails", false, "Skip downloading video preview thumbnails")
	fs.BoolVar(&f.noMetadata, "no-metadata", false, "Skip writing JSON sidecar metadata")
	fs.BoolVar(&f.noZip, "no-zip", false, "Skip creating sibling <folder>.zip archive")
	fs.BoolVar(&f.flat, "flat", false, "Keep flat layout instead of numbered folders")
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

	if err := fs.Parse(args); err != nil {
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
	cfg, _ := config.Load()
	if !setFlags["mode"] && cfg.Mode != "" {
		f.mode = cfg.Mode
	}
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
	if f.cookiesFile == "" && !f.noCookies && cfg.CookiesFile != "" {
		if _, err := os.Stat(cfg.CookiesFile); err == nil {
			f.cookiesFile = cfg.CookiesFile
		}
	}
	if f.noColor || os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		f.noColor = true
	}

	jar, cookieErr := cookies.Resolve(f.cookiesFile, f.cookiesFromBrowser, f.noCookies)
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
		checks := doctor.Run(doctor.Options{
			Version:        version.Version,
			OutputDir:      f.output,
			CookiesSummary: jar.String(),
			HasSessionID:   sum.HasSessionID && !sum.Expired,
			AuthSource:     sum.SourceKind,
			FFmpegPath:     fsutil.DetectFFmpeg(),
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
	rawTargets := fs.Args()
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
		Cookies:      jar,
		DelaySeconds: f.delay,
		MaxRetries:   f.retries,
		RetryWait:    time.Duration(f.retryWait * float64(time.Second)),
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

	exitCode := 0
	for _, t := range parsedTargets {
		raw := t.Raw
		if f.dryRun {
			sum, err := client.LookupProfile(ctx, t, f.fullPreview, sink)
			if err != nil {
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
			secs = target.ResolveSections(incSecs, excSecs, jar.IsAuthenticated(), false)
		}
		opts := instagram.SyncOptions{
			OutputDir:       f.output,
			Sections:        secs,
			Since:           since,
			Until:           until,
			MaxCount:        f.maxCount,
			OnlyVideos:      f.onlyVideos,
			OnlyPhotos:      f.onlyPhotos,
			AllowPrivate:    f.allowPrivate,
			FastUpdate:      f.fastUpdate,
			DedupeReels:     f.dedupeReels,
			NoResume:        f.noResume,
			NoZip:           f.noZip,
			NoThumbnails:    f.noThumbnails,
			NoMetadata:      f.noMetadata,
			Flat:            f.flat,
			WriteManifest:   f.manifest,
			MaxWorkers:      f.workers,
			DelaySeconds:    f.delay,
			MaxRetries:      f.retries,
			RetryWait:       time.Duration(f.retryWait * float64(time.Second)),
			FFmpegPath:      fsutil.DetectFFmpeg(),
			IsAuthenticated: jar.IsAuthenticated(),
		}
		res, err := client.SyncTarget(ctx, t, opts, sink)
		if err != nil {
			if ctx.Err() != nil {
				return 130
			}
			fmt.Fprintf(os.Stderr, "archive error for %s: %v\n", raw, err)
			exitCode = 1
			continue
		}
		if f.jsonMode {
			_ = json.NewEncoder(os.Stdout).Encode(res)
		} else if !f.quiet {
			fmt.Printf("Saved @%s -> %s (downloaded=%d skipped=%d failed=%d complete=%t)\n",
				res.Username, res.ArchiveDir, res.Downloaded, res.Skipped, res.Failed, res.Complete)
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
