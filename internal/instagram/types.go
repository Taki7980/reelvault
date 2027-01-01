package instagram

import "time"

// ProfileInfo holds parsed metadata for an Instagram account.
type ProfileInfo struct {
	ID             int64          `json:"id"`
	Username       string         `json:"username"`
	FullName       string         `json:"full_name"`
	Biography      string         `json:"biography"`
	ExternalURL    string         `json:"external_url"`
	Category       string         `json:"category"`
	IsPrivate      bool           `json:"is_private"`
	IsVerified     bool           `json:"is_verified"`
	FollowedByUser bool           `json:"followed_by_viewer"`
	FollowerCount  int64          `json:"follower_count"`
	FollowingCount int64          `json:"following_count"`
	MediaCount     int64          `json:"media_count"`
	ClipsCount     int64          `json:"clips_count"`
	HasClips       bool           `json:"has_clips"`
	ProfilePicURL  string         `json:"profile_pic_url"`
	Raw            map[string]any `json:"raw,omitempty"`
}

// MediaVariant represents a downloadable photo or video candidate.
type MediaVariant struct {
	URL     string `json:"url"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	Bitrate int64  `json:"bitrate,omitempty"`
	Ext     string `json:"ext"`
	IsVideo bool   `json:"is_video"`
}

// Slide represents one asset inside a single-media post or multi-slide carousel.
type Slide struct {
	Index        int          `json:"index"` // 1-indexed
	MediaID      string       `json:"media_id"`
	IsVideo      bool         `json:"is_video"`
	Primary      MediaVariant `json:"primary"`
	Thumbnail    MediaVariant `json:"thumbnail,omitempty"`
	DashManifest string       `json:"dash_manifest,omitempty"`
}

// MediaItem represents a normalized post, reel, story, highlight item, tagged post, IGTV, saved, or repost.
type MediaItem struct {
	Section     string         `json:"section"`
	PostID      string         `json:"post_id"`
	MediaID     string         `json:"media_id"`
	Shortcode   string         `json:"shortcode"`
	OwnerUser   string         `json:"owner_username,omitempty"`
	OwnerID     int64          `json:"owner_id,omitempty"`
	Caption     string         `json:"caption,omitempty"`
	TakenAt     time.Time      `json:"taken_at"`
	IsVideo     bool           `json:"is_video"`
	IsPinned    bool           `json:"is_pinned,omitempty"`
	IsTrial     bool           `json:"is_trial,omitempty"`
	ProductType string         `json:"product_type,omitempty"`
	LikeCount   int64          `json:"like_count,omitempty"`
	CommentCnt  int64          `json:"comment_count,omitempty"`
	ViewCount   int64          `json:"view_count,omitempty"`
	PlayCount   int64          `json:"play_count,omitempty"`
	Location    string         `json:"location,omitempty"`
	Slides      []Slide        `json:"slides"`
	HighlightID string         `json:"highlight_id,omitempty"`
	NeedsDetail bool           `json:"needs_detail,omitempty"`
	Raw         map[string]any `json:"raw,omitempty"`
}

// HighlightTray represents a highlight album cover and identifier.
type HighlightTray struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	CoverURL string `json:"cover_url"`
	Index    int    `json:"index"`
	Count    int    `json:"media_count"`
}

// CountEstimate distinguishes exact, partial, and unknown inventory counts.
type CountEstimate struct {
	Known   bool   `json:"known"`
	Exact   bool   `json:"exact"`
	Count   int64  `json:"count"`
	Note    string `json:"note,omitempty"`
	Partial bool   `json:"partial,omitempty"`
}

// PreviewSummary summarizes a profile/media target before choosing destination.
type PreviewSummary struct {
	Profile       *ProfileInfo  `json:"profile,omitempty"`
	SingleMedia   *MediaItem    `json:"single_media,omitempty"`
	PostsCount    CountEstimate `json:"posts_count"`
	ReelsCount    CountEstimate `json:"reels_count"`
	VideosCount   CountEstimate `json:"videos_count"`
	CarouselCount int64         `json:"carousel_count"`
	Authenticated bool          `json:"authenticated"`
	Warnings      []string      `json:"warnings,omitempty"`
	ScannedAt     time.Time     `json:"scanned_at"`
}

// ProgressPhase describes the current operational stage.
type ProgressPhase string

const (
	PhaseIdle     ProgressPhase = "idle"
	PhaseLookup   ProgressPhase = "lookup"
	PhaseScanning ProgressPhase = "scanning"
	PhaseDownload ProgressPhase = "download"
	// PhaseWaiting means the run is paused until WaitUntil (rate limit or network pause) and
	// will carry on by itself.
	PhaseWaiting   ProgressPhase = "waiting"
	PhaseZip       ProgressPhase = "zip"
	PhaseOrganize  ProgressPhase = "organize"
	PhaseDone      ProgressPhase = "done"
	PhaseError     ProgressPhase = "error"
	PhaseCancelled ProgressPhase = "cancelled"
)

// ProgressEvent reports real-time contextual download progress to the TUI or plain-text sink.
type ProgressEvent struct {
	Phase          ProgressPhase `json:"phase"`
	Section        string        `json:"section"`
	SectionIndex   int           `json:"section_index"`
	SectionTotal   int           `json:"section_total"`
	DoneItems      int64         `json:"done_items"`
	TotalItems     int64         `json:"total_items"`
	Downloaded     int64         `json:"downloaded"`
	Skipped        int64         `json:"skipped"`
	Failed         int64         `json:"failed"`
	CurrentFile    string        `json:"current_file"`
	FileDoneBytes  int64         `json:"file_done_bytes"`
	FileTotalBytes int64         `json:"file_total_bytes"`
	TotalBytes     int64         `json:"total_bytes"`
	SpeedBPS       float64       `json:"speed_bps"`
	ETA            time.Duration `json:"eta"`
	Elapsed        time.Duration `json:"elapsed"`
	Message        string        `json:"message"`
	// WaitUntil is set during PhaseWaiting: when the next attempt starts.
	WaitUntil time.Time `json:"wait_until,omitzero"`
	// Pending counts items that failed at least once and are queued for another attempt.
	Pending int64 `json:"pending,omitempty"`
}

// RemainingPercent returns (donePercent, remainingPercent) clamped to [0, 100].
func (e ProgressEvent) RemainingPercent() (donePct float64, remPct float64) {
	if e.TotalItems > 0 {
		donePct = float64(e.DoneItems) * 100.0 / float64(e.TotalItems)
	} else if e.FileTotalBytes > 0 {
		donePct = float64(e.FileDoneBytes) * 100.0 / float64(e.FileTotalBytes)
	} else if e.SectionTotal > 0 {
		donePct = float64(e.SectionIndex) * 100.0 / float64(e.SectionTotal)
	}
	if donePct < 0 {
		donePct = 0
	}
	if donePct > 100 {
		donePct = 100
	}
	return donePct, 100.0 - donePct
}

// ProgressSink receives progress updates from the archive orchestrator.
type ProgressSink interface {
	OnProgress(ev ProgressEvent)
}

// SyncOptions configures an archive download run.
type SyncOptions struct {
	OutputDir        string
	Sections         []string
	Since            *time.Time
	Until            *time.Time
	MaxCount         int
	OnlyVideos       bool
	OnlyPhotos       bool
	AllowPrivate     bool
	FastUpdate       bool
	DedupeReels      bool
	NoResume         bool
	ZipOnly          bool
	NoThumbnails     bool
	NoMetadata       bool
	Flat             bool
	Layout           string
	WriteManifest    bool
	MaxWorkers       int
	DelaySeconds     float64
	MaxRetries       int
	RetryWait        time.Duration
	FFmpegPath       string
	YTDLPPath        string
	ExifToolPath     string
	WhisperPath      string
	CookiesFile      string
	ExtractAudio     bool
	EmbedMetadata    bool
	Transcribe       bool
	HardlinkDedupe   bool
	UseYTDLPFallback bool
	NoGallery        bool
	IsAuthenticated  bool
	IsOwnAccount     bool
}

// UnavailableItem is a post Instagram itself reports as deleted or no longer visible.
type UnavailableItem struct {
	Section string `json:"section"`
	ID      string `json:"id"`
	URL     string `json:"url,omitempty"`
	Reason  string `json:"reason"`
}

// SyncResult summarizes the completed (or stopped/partial) archive run.
type SyncResult struct {
	ArchiveDir        string            `json:"archive_dir"`
	ZipPath           string            `json:"zip_path,omitempty"`
	GalleryPath       string            `json:"gallery_path,omitempty"`
	CatalogPath       string            `json:"catalog_path,omitempty"`
	ManifestPath      string            `json:"manifest_path,omitempty"`
	DBPath            string            `json:"db_path,omitempty"`
	Username          string            `json:"username"`
	UserID            int64             `json:"userid"`
	Complete          bool              `json:"complete"`
	SectionsRequested []string          `json:"sections_requested"`
	SectionsCompleted []string          `json:"sections_completed"`
	SectionErrors     map[string]string `json:"section_errors,omitempty"`
	// SectionItems counts the media files now present per section (new plus already saved).
	SectionItems map[string]int64 `json:"section_items,omitempty"`
	// Notes are harmless facts worth showing, such as a count difference on Instagram's side.
	Notes []string `json:"notes,omitempty"`
	// Unavailable lists posts Instagram reports as deleted. They do not count as failures.
	Unavailable     []UnavailableItem `json:"unavailable,omitempty"`
	Downloaded      int64             `json:"downloaded"`
	Skipped         int64             `json:"skipped"`
	Failed          int64             `json:"failed"`
	BytesDownloaded int64             `json:"bytes_downloaded"`
	Elapsed         time.Duration     `json:"elapsed"`
	StoppedReason   string            `json:"stopped_reason,omitempty"`
	ErrorCategory   string            `json:"error_category,omitempty"`
}
