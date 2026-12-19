package target

import (
	"bufio"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// Section name sets matching ReelVault conventions.
var (
	AllSections           = []string{"profile", "posts", "reels", "stories", "highlights", "reposts", "tagged", "igtv", "saved"}
	PublicDefaultSections = []string{"profile", "posts", "reels"}
	AuthDefaultSections   = []string{"profile", "posts", "reels", "stories", "highlights", "reposts"}
	AuthOnlySections      = []string{"stories", "highlights", "tagged", "igtv", "saved"}
)

var (
	handleRe    = regexp.MustCompile(`^[A-Za-z0-9_](?:[A-Za-z0-9_.]{0,28}[A-Za-z0-9_])?$`)
	shortcodeRe = regexp.MustCompile(`^[A-Za-z0-9_-]{5,64}$`)
	digitsRe    = regexp.MustCompile(`^\d+$`)

	reservedPaths = map[string]struct{}{
		"accounts": {},
		"direct":   {},
		"explore":  {},
	}

	igHosts = map[string]struct{}{
		"instagram.com":     {},
		"www.instagram.com": {},
		"m.instagram.com":   {},
	}

	allSectionsSet = toSet(AllSections)
	authOnlySet    = toSet(AuthOnlySections)
)

// IsAuthOnly reports whether section requires an authenticated Instagram session.
func IsAuthOnly(section string) bool {
	_, ok := authOnlySet[strings.ToLower(strings.TrimSpace(section))]
	return ok
}

const igBase64Alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"

// Kind classifies the parsed Instagram target.
type Kind string

const (
	KindProfile Kind = "profile"
	KindUserID  Kind = "userid"
	KindMedia   Kind = "media"
)

// MediaKind classifies a media target.
type MediaKind string

const (
	MediaPost MediaKind = "post"
	MediaReel MediaKind = "reel"
	MediaTV   MediaKind = "tv"
)

// Target represents a parsed Instagram profile, numeric user ID, or media item.
type Target struct {
	Kind      Kind
	Raw       string
	Username  string
	UserID    int64
	Shortcode string
	MediaKind MediaKind
}

// ParseTarget parses an Instagram handle, numeric user ID, or URL into a Target.
func ParseTarget(raw string) (Target, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return Target{}, fmt.Errorf("target is empty")
	}

	// Numeric user ID.
	if digitsRe.MatchString(trimmed) {
		id, err := strconv.ParseInt(trimmed, 10, 64)
		if err != nil || id <= 0 {
			return Target{}, fmt.Errorf("invalid numeric user ID %q", raw)
		}
		return Target{
			Kind:   KindUserID,
			Raw:    trimmed,
			UserID: id,
		}, nil
	}

	// URL (with or without scheme).
	if looksLikeURL(trimmed) {
		return parseURLTarget(trimmed)
	}

	// Handle (with optional leading '@').
	handle, err := ParseHandle(trimmed)
	if err != nil {
		return Target{}, err
	}
	if _, reserved := reservedPaths[handle]; reserved {
		return Target{}, fmt.Errorf("reserved Instagram path %q is not a valid target", handle)
	}

	return Target{
		Kind:     KindProfile,
		Raw:      trimmed,
		Username: handle,
	}, nil
}

func looksLikeURL(s string) bool {
	lower := strings.ToLower(s)
	return strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "instagram.com") ||
		strings.HasPrefix(lower, "www.instagram.com") ||
		strings.HasPrefix(lower, "m.instagram.com")
}

func parseURLTarget(raw string) (Target, error) {
	toParse := raw
	lower := strings.ToLower(raw)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		toParse = "https://" + raw
	}

	u, err := url.Parse(toParse)
	if err != nil {
		return Target{}, fmt.Errorf("invalid URL %q: %w", raw, err)
	}

	host := strings.ToLower(u.Hostname())
	if _, ok := igHosts[host]; !ok {
		return Target{}, fmt.Errorf("unsupported host %q: must be an Instagram URL", host)
	}

	parts := splitPathSegments(u.Path)
	if len(parts) == 0 {
		return Target{}, fmt.Errorf("Instagram URL %q is missing a target path", raw)
	}

	first := strings.ToLower(parts[0])
	if _, reserved := reservedPaths[first]; reserved {
		return Target{}, fmt.Errorf("unsupported Instagram path %q", first)
	}

	// /{p|reel|reels|tv}/{shortcode}
	if mk, ok := parseMediaKind(first); ok {
		if len(parts) < 2 {
			return Target{}, fmt.Errorf("missing shortcode in media URL %q", raw)
		}
		sc, err := ParseShortcode(parts[1])
		if err != nil {
			return Target{}, err
		}
		return Target{
			Kind:      KindMedia,
			Raw:       raw,
			Shortcode: sc,
			MediaKind: mk,
		}, nil
	}

	// /stories/{user}/...
	if first == "stories" {
		if len(parts) < 2 {
			return Target{}, fmt.Errorf("missing username in stories URL %q", raw)
		}
		handle, err := ParseHandle(parts[1])
		if err != nil {
			return Target{}, err
		}
		return Target{
			Kind:     KindProfile,
			Raw:      raw,
			Username: handle,
		}, nil
	}

	// Validate first segment as username.
	handle, err := ParseHandle(parts[0])
	if err != nil {
		return Target{}, err
	}

	if len(parts) == 1 {
		return Target{
			Kind:     KindProfile,
			Raw:      raw,
			Username: handle,
		}, nil
	}

	second := strings.ToLower(parts[1])
	// /{user}/{reels|tagged|channel|feed|saved}
	if len(parts) == 2 {
		switch second {
		case "reels", "tagged", "channel", "feed", "saved":
			return Target{
				Kind:     KindProfile,
				Raw:      raw,
				Username: handle,
			}, nil
		}
	}

	// /{user}/{p|reel|reels|tv}/{shortcode}
	if mk, ok := parseMediaKind(second); ok {
		if len(parts) < 3 {
			return Target{}, fmt.Errorf("missing shortcode in media URL %q", raw)
		}
		sc, err := ParseShortcode(parts[2])
		if err != nil {
			return Target{}, err
		}
		return Target{
			Kind:      KindMedia,
			Raw:       raw,
			Username:  handle,
			Shortcode: sc,
			MediaKind: mk,
		}, nil
	}

	return Target{}, fmt.Errorf("unsupported Instagram URL path %q", u.Path)
}

func parseMediaKind(segment string) (MediaKind, bool) {
	switch segment {
	case "p":
		return MediaPost, true
	case "reel", "reels":
		return MediaReel, true
	case "tv":
		return MediaTV, true
	default:
		return "", false
	}
}

func splitPathSegments(p string) []string {
	raw := strings.Split(strings.Trim(p, "/"), "/")
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// ParseHandle validates and normalizes (lowercases) an Instagram username.
func ParseHandle(raw string) (string, error) {
	h := strings.TrimSpace(raw)
	h = strings.TrimPrefix(h, "@")
	if h == "" {
		return "", fmt.Errorf("handle is empty")
	}
	if strings.Contains(h, "..") {
		return "", fmt.Errorf("invalid handle %q: consecutive dots are not allowed", raw)
	}
	if !handleRe.MatchString(h) {
		return "", fmt.Errorf("invalid handle %q", raw)
	}
	return strings.ToLower(h), nil
}

// ParseShortcode validates an Instagram media shortcode.
func ParseShortcode(raw string) (string, error) {
	sc := strings.TrimSpace(raw)
	if !shortcodeRe.MatchString(sc) {
		return "", fmt.Errorf("invalid shortcode %q", raw)
	}
	return sc, nil
}

// ShortcodeToMediaID converts an Instagram Base64 shortcode to its numeric media ID.
func ShortcodeToMediaID(shortcode string) (int64, error) {
	sc, err := ParseShortcode(shortcode)
	if err != nil {
		return 0, err
	}
	var id int64
	for i := 0; i < len(sc); i++ {
		idx := strings.IndexByte(igBase64Alphabet, sc[i])
		if idx < 0 {
			return 0, fmt.Errorf("invalid character %q in shortcode %q", sc[i], shortcode)
		}
		id = id*64 + int64(idx)
	}
	return id, nil
}

// MediaIDToShortcode converts a numeric Instagram media ID to its Base64 shortcode.
func MediaIDToShortcode(id int64) string {
	if id <= 0 {
		return ""
	}
	var buf []byte
	for id > 0 {
		rem := id % 64
		buf = append(buf, igBase64Alphabet[rem])
		id /= 64
	}
	// Reverse buffer in place.
	for i, j := 0, len(buf)-1; i < j; i, j = i+1, j-1 {
		buf[i], buf[j] = buf[j], buf[i]
	}
	return string(buf)
}

// ParseSections parses a comma-separated section list, supporting "all", validating
// section names, and deduplicating while preserving order.
func ParseSections(spec string) ([]string, error) {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return nil, nil
	}

	parts := strings.Split(trimmed, ",")
	seen := make(map[string]struct{}, len(AllSections))
	out := make([]string, 0, len(parts))

	add := func(s string) {
		if _, exists := seen[s]; !exists {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}

	for _, p := range parts {
		name := strings.ToLower(strings.TrimSpace(p))
		if name == "" {
			continue
		}
		if name == "all" {
			for _, s := range AllSections {
				add(s)
			}
			continue
		}
		if _, ok := allSectionsSet[name]; !ok {
			return nil, fmt.Errorf("unknown section %q", name)
		}
		add(name)
	}
	return out, nil
}

// ResolveSections determines the final ordered list of sections to fetch based on
// explicit includes/excludes, authentication state, and whether the target is the
// authenticated user's own account.
func ResolveSections(include, exclude []string, authenticated, isOwnAccount bool) []string {
	var base []string
	if len(include) > 0 {
		base = append(base, include...)
	} else if authenticated {
		base = append(base, AuthDefaultSections...)
		if isOwnAccount {
			base = append(base, "saved")
		}
	} else {
		base = append(base, PublicDefaultSections...)
	}

	excludeSet := make(map[string]struct{}, len(exclude))
	for _, s := range exclude {
		excludeSet[strings.ToLower(strings.TrimSpace(s))] = struct{}{}
	}

	seen := make(map[string]struct{}, len(base))
	out := make([]string, 0, len(base))
	for _, s := range base {
		name := strings.ToLower(strings.TrimSpace(s))
		if name == "" {
			continue
		}
		if _, excluded := excludeSet[name]; excluded {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	return out
}

// LoadTargetsFromFile reads non-empty, non-comment target lines from a text file.
func LoadTargetsFromFile(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open targets file %q: %w", path, err)
	}
	defer f.Close()

	var targets []string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		targets = append(targets, line)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read targets file %q: %w", path, err)
	}
	return targets, nil
}

func toSet(items []string) map[string]struct{} {
	s := make(map[string]struct{}, len(items))
	for _, item := range items {
		s[item] = struct{}{}
	}
	return s
}
