package instagram

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// toServer sends every request to the test server, also those for Instagram's script host.
type toServer struct{ host string }

func (t toServer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = "http", t.host
	return http.DefaultTransport.RoundTrip(r)
}

func TestOutdatedQueryIDIsReplacedFromTheCurrentSite(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("LocalAppData", cache)
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("HOME", cache)
	const outdated, current = "1111111111111", "2222222222222"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/creator/reels/":
			fmt.Fprint(w, `["LSD",[],{"token":"lsd"}] <script src="https://static.cdninstagram.com/rsrc.php/v4/app.js"></script>`)
		case strings.HasPrefix(r.URL.Path, "/rsrc.php/"):
			fmt.Fprintf(w, `__d("%s_instagramRelayOperation",[],(function(){e.exports="%s"}));`, authQueryReels, current)
		case r.URL.Path == "/api/graphql" && r.FormValue("doc_id") == current:
			fmt.Fprint(w, `{"data":{"ok":true}}`)
		case r.URL.Path == "/api/graphql":
			fmt.Fprint(w, `{"errors":[{"message":"The GraphQL document with this ID was not found."}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	c := NewClient(ClientOptions{BaseURL: srv.URL, Cookies: testLogin(t), HTTPClient: &http.Client{Transport: toServer{u.Host}}})
	c.authDocIDs = map[string]string{authQueryReels: outdated}
	c.authLSD = "lsd"

	doc, err := c.FetchAuthPolarisReelsPage(t.Context(), 42, "creator", "")
	if err != nil || asMap(doc["data"])["ok"] != true {
		t.Fatalf("doc=%v err=%v, want the answer for the current ID", doc, err)
	}
}

func TestUnreadableHighlightAlbumIsReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/graphql" || strings.Contains(r.FormValue("variables"), "highlight:2") {
			http.Error(w, "broken", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"reels_media": []any{map[string]any{
			"id": "highlight:1",
			"items": []any{map[string]any{"pk": "11", "media_type": 1,
				"image_versions2": map[string]any{"candidates": []any{map[string]any{"url": "https://cdn.example/11.jpg", "width": 1080, "height": 1920}}}}},
		}}})
	}))
	defer srv.Close()
	c := NewClient(ClientOptions{BaseURL: srv.URL, Cookies: testLogin(t)})
	c.authDocIDs = map[string]string{authQueryHighlight: "3333333333333"}
	c.authLSD = "lsd"

	items, err := c.collectHighlights(t.Context(), []HighlightTray{
		{ID: "highlight:1", Title: "Trips", Count: 1}, {ID: "highlight:2", Title: "Food", Count: 3},
	}, "creator")
	if len(items) != 1 || items[0].MediaID != "11" {
		t.Errorf("items = %+v, want the readable album to be kept", items)
	}
	if err == nil || !strings.Contains(err.Error(), "Food") || strings.Contains(err.Error(), "Trips") {
		t.Errorf("err = %v, want it to name only the unreadable album", err)
	}
}
