package instagram

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Taki7980/reelvault/internal/cookies"
	"github.com/Taki7980/reelvault/internal/store"
	"github.com/Taki7980/reelvault/internal/target"
)

// hiddenReelsSite is a small Instagram where the logged-in Reels tab leaves out some reels that the
// logged-out one lists.
type hiddenReelsSite struct {
	*httptest.Server
	private     bool
	guestStatus int // not 0: the logged-out Reels tab answers with this status
	// Media IDs, newest first.
	loggedIn, guest []int64
	guestHits       atomic.Int32
	detailHits      atomic.Int32
	videoHits       atomic.Int32
	// before, when set, may answer a request itself by returning true.
	before func(w http.ResponseWriter, r *http.Request) bool
}

// newestID is large enough to contain an upload time, as real media IDs do. Each step back is about
// a day older.
const newestID, idDay = int64(4065080119310757440), int64(86_400_000) << 23

func newHiddenReelsSite(t *testing.T) *hiddenReelsSite {
	t.Helper()
	cache := t.TempDir()
	t.Setenv("LocalAppData", cache)
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("HOME", cache)
	s := &hiddenReelsSite{
		loggedIn: []int64{newestID - idDay, newestID - 3*idDay},
		guest:    []int64{newestID, newestID - idDay, newestID - 2*idDay, newestID - 3*idDay, newestID - 4*idDay},
	}
	media := func(id int64) map[string]any {
		return map[string]any{
			"pk": fmt.Sprint(id), "code": fmt.Sprintf("R%d", id), "media_type": 2, "taken_at": postedAt(MediaItem{MediaID: fmt.Sprint(id)}).Unix(),
			"user":           map[string]any{"pk": "42", "username": "creator"},
			"video_versions": []any{map[string]any{"url": fmt.Sprintf("%s/media/%d.mp4", s.URL, id), "width": 1080, "height": 1920}},
		}
	}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if s.before != nil && s.before(w, r) {
			return
		}
		switch {
		case path == "/api/v1/users/web_profile_info/":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"user": map[string]any{
				"id": "42", "username": "creator", "is_private": s.private, "followed_by_viewer": true,
				"edge_owner_to_timeline_media": map[string]any{"count": len(s.loggedIn)},
			}}})
		case path == "/api/v1/clips/user/":
			var items []any
			for _, id := range s.loggedIn {
				items = append(items, map[string]any{"media": media(id)})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "paging_info": map[string]any{"more_available": false}})
		case path == "/creator/reels/":
			if strings.Contains(r.Header.Get("Cookie"), "sessionid") {
				http.NotFound(w, r)
				return
			}
			s.guestHits.Add(1)
			if s.guestStatus != 0 {
				http.Error(w, "broken", s.guestStatus)
				return
			}
			var edges []any
			for _, id := range s.guest { // like the real list: no date and no video address
				edges = append(edges, map[string]any{"node": map[string]any{"pk": fmt.Sprint(id), "code": fmt.Sprintf("R%d", id), "media_type": 2}})
			}
			doc, _ := json.Marshal(map[string]any{"result": map[string]any{"data": map[string]any{"xig_user_by_username": map[string]any{
				"polaris_clips_connection": map[string]any{"edges": edges, "page_info": map[string]any{"has_next_page": false}},
			}}}})
			fmt.Fprintf(w, `<html><script type="application/json">%s</script></html>`, doc)
		case strings.HasPrefix(path, "/api/v1/media/"):
			s.detailHits.Add(1)
			var id int64
			if _, err := fmt.Sscanf(path, "/api/v1/media/%d/info/", &id); err != nil {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{media(id)}})
		case strings.HasPrefix(path, "/media/"):
			s.videoHits.Add(1)
			fmt.Fprint(w, "video "+path)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func testLogin(t *testing.T) *cookies.Jar {
	t.Helper()
	jar, err := cookies.ParseNetscape(strings.NewReader(".instagram.com\tTRUE\t/\tTRUE\t2147483647\tsessionid\ts\n.instagram.com\tTRUE\t/\tTRUE\t2147483647\tcsrftoken\tc\n"), "test")
	if err != nil {
		t.Fatal(err)
	}
	return jar
}

func (s *hiddenReelsSite) sync(t *testing.T, opts SyncOptions) SyncResult {
	t.Helper()
	tgt, err := target.ParseTarget("@creator")
	if err != nil {
		t.Fatal(err)
	}
	opts.Sections, opts.AllowPrivate, opts.Layout = []string{"reels"}, true, "clean"
	res, err := NewClient(ClientOptions{BaseURL: s.URL, Cookies: testLogin(t), MaxRetries: 1, RetryWait: time.Millisecond}).SyncTarget(t.Context(), tgt, opts, nil)
	if err != nil {
		t.Fatalf("SyncTarget: %v", err)
	}
	return res
}

// savedReels returns the media IDs in reels/, newest first, split by their trial mark.
func savedReels(t *testing.T, archive string) (normal, trial []int64) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(archive, "reels"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if filepath.Ext(e.Name()) != ".mp4" {
			continue
		}
		for id := newestID; id > newestID-10*idDay; id -= idDay {
			if strings.Contains(e.Name(), fmt.Sprint(id)) {
				if strings.Contains(e.Name(), "_trial") {
					trial = append(trial, id)
				} else {
					normal = append(normal, id)
				}
			}
		}
	}
	newestFirst := func(ids []int64) { slices.Sort(ids); slices.Reverse(ids) }
	newestFirst(normal)
	newestFirst(trial)
	return normal, trial
}

func TestReelsHiddenFromLoggedInVisitorsAreSavedAsTrial(t *testing.T) {
	s := newHiddenReelsSite(t)
	res := s.sync(t, SyncOptions{OutputDir: t.TempDir()})
	if !res.Complete {
		t.Fatalf("incomplete: %v %v", res.SectionErrors, res.StoppedReason)
	}
	normal, trial := savedReels(t, res.ArchiveDir)
	if !slices.Equal(normal, s.loggedIn) {
		t.Errorf("normal reels = %v, want %v", normal, s.loggedIn)
	}
	if want := []int64{newestID, newestID - 2*idDay, newestID - 4*idDay}; !slices.Equal(trial, want) {
		t.Errorf("trial reels = %v, want %v", trial, want)
	}
	if !strings.Contains(strings.Join(res.Notes, "\n"), "Found 3 reels") {
		t.Errorf("the user is not told about the hidden reels: %v", res.Notes)
	}
}

func TestMaxCountKeepsNewestAcrossBothReelLists(t *testing.T) {
	s := newHiddenReelsSite(t)
	s.loggedIn = s.loggedIn[:1] // the list stops as soon as it has enough
	res := s.sync(t, SyncOptions{OutputDir: t.TempDir(), MaxCount: 1})
	if normal, trial := savedReels(t, res.ArchiveDir); len(normal) != 0 || !slices.Equal(trial, []int64{newestID}) {
		t.Fatalf("normal=%v trial=%v, want only the newest reel", normal, trial)
	}
	// A reel older than the point the logged-in list reached is not proven to be hidden.
	s.guest = s.guest[1:]
	res = s.sync(t, SyncOptions{OutputDir: t.TempDir(), MaxCount: 1})
	if normal, trial := savedReels(t, res.ArchiveDir); !slices.Equal(normal, s.loggedIn) || len(trial) != 0 {
		t.Fatalf("normal=%v trial=%v, want only %v", normal, trial, s.loggedIn)
	}
}

func TestBrokenTrialSearchKeepsNormalReels(t *testing.T) {
	s := newHiddenReelsSite(t)
	s.guestStatus = http.StatusInternalServerError
	res := s.sync(t, SyncOptions{OutputDir: t.TempDir()})
	if res.Complete || !strings.Contains(res.SectionErrors["reels"], "trial reels") {
		t.Errorf("complete=%t errors=%v, want an unfinished trial search", res.Complete, res.SectionErrors)
	}
	if normal, _ := savedReels(t, res.ArchiveDir); !slices.Equal(normal, s.loggedIn) {
		t.Errorf("normal reels = %v, want %v", normal, s.loggedIn)
	}
}

func TestLimitedLoggedOutVisitsAreReported(t *testing.T) {
	s := newHiddenReelsSite(t)
	s.before = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/creator/reels/" || strings.Contains(r.Header.Get("Cookie"), "sessionid") {
			return false
		}
		http.Redirect(w, r, "/accounts/login/?next=%2Fcreator%2Freels%2F&is_from_rle", http.StatusFound)
		return true
	}
	res := s.sync(t, SyncOptions{OutputDir: t.TempDir()})
	if res.Complete || !strings.Contains(res.SectionErrors["reels"], "limiting logged-out visits") {
		t.Errorf("complete=%t errors=%v notes=%v, want the limit reported as unfinished", res.Complete, res.SectionErrors, res.Notes)
	}
	if normal, _ := savedReels(t, res.ArchiveDir); !slices.Equal(normal, s.loggedIn) {
		t.Errorf("normal reels = %v, want %v", normal, s.loggedIn)
	}
}

func TestPrivateProfileIsNotAskedAsLoggedOut(t *testing.T) {
	s := newHiddenReelsSite(t)
	s.private = true
	res := s.sync(t, SyncOptions{OutputDir: t.TempDir()})
	if !res.Complete || s.guestHits.Load() != 0 {
		t.Fatalf("complete=%t guest requests=%d errors=%v", res.Complete, s.guestHits.Load(), res.SectionErrors)
	}
}

func TestFastUpdateFindsHiddenReelsOfAnOlderArchive(t *testing.T) {
	s := newHiddenReelsSite(t)
	out := t.TempDir()
	hidden := s.guest
	s.guest = s.loggedIn // the older release saw only these
	res := s.sync(t, SyncOptions{OutputDir: out})
	st, err := store.Open(res.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetCursor(t.Context(), hiddenReelsCursor, ""); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	s.guest = hidden
	res = s.sync(t, SyncOptions{OutputDir: out, FastUpdate: true})
	if _, trial := savedReels(t, res.ArchiveDir); len(trial) != 3 {
		t.Fatalf("trial reels = %v, want all 3", trial)
	}
	res = s.sync(t, SyncOptions{OutputDir: out, FastUpdate: true})
	if !res.Complete || res.Downloaded != 0 {
		t.Fatalf("second fast update: complete=%t downloaded=%d", res.Complete, res.Downloaded)
	}
}

func TestSecondRunReusesSavedReels(t *testing.T) {
	s := newHiddenReelsSite(t)
	out := t.TempDir()
	s.sync(t, SyncOptions{OutputDir: out})
	s.detailHits.Store(0)
	s.videoHits.Store(0)
	res := s.sync(t, SyncOptions{OutputDir: out})
	if !res.Complete || res.Downloaded != 0 || s.detailHits.Load() != 0 || s.videoHits.Load() != 0 {
		t.Fatalf("complete=%t downloaded=%d detail requests=%d video requests=%d, want nothing fetched again",
			res.Complete, res.Downloaded, s.detailHits.Load(), s.videoHits.Load())
	}
}

func TestReelsListSurvivesBadAnswers(t *testing.T) {
	for name, tc := range map[string]struct {
		times  int32
		answer func(w http.ResponseWriter)
	}{
		"unrecognized page": {2, func(w http.ResponseWriter) { fmt.Fprint(w, `{"status":"ok"}`) }},
		"rate limit":        {4, func(w http.ResponseWriter) { http.Error(w, `{"message":"wait"}`, http.StatusTooManyRequests) }},
	} {
		t.Run(name, func(t *testing.T) {
			s := newHiddenReelsSite(t)
			s.guest = s.loggedIn
			var bad atomic.Int32
			s.before = func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != "/api/v1/clips/user/" || bad.Add(1) > tc.times {
					return false
				}
				tc.answer(w)
				return true
			}
			res := s.sync(t, SyncOptions{OutputDir: t.TempDir()})
			if normal, _ := savedReels(t, res.ArchiveDir); !res.Complete || !slices.Equal(normal, s.loggedIn) {
				t.Fatalf("complete=%t reels=%v errors=%v", res.Complete, normal, res.SectionErrors)
			}
		})
	}
}

func TestFastUpdateFinishesAnInterruptedArchive(t *testing.T) {
	s := newHiddenReelsSite(t)
	out := t.TempDir()
	missing := fmt.Sprint(s.guest[4])
	s.before = func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.Contains(r.URL.Path, missing) {
			return false
		}
		http.Error(w, "broken", http.StatusInternalServerError)
		return true
	}
	if res := s.sync(t, SyncOptions{OutputDir: out}); res.Complete {
		t.Fatal("a run with a missing reel must not count as complete")
	}
	s.before = nil
	res := s.sync(t, SyncOptions{OutputDir: out, FastUpdate: true})
	if _, trial := savedReels(t, res.ArchiveDir); !res.Complete || !slices.Contains(trial, s.guest[4]) {
		t.Fatalf("complete=%t trial reels=%v, want %s included", res.Complete, trial, missing)
	}
}
