package instagram

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Taki7980/reelvault/internal/cookies"
)

func TestExtractAuthTokensAndPostAuthGraphQL(t *testing.T) {
	jar, err := cookies.ParseNetscape(strings.NewReader(
		".instagram.com\tTRUE\t/\tTRUE\t2147483647\tsessionid\tabc123\n"+
			".instagram.com\tTRUE\t/\tTRUE\t2147483647\tcsrftoken\tcsrf999\n"+
			".instagram.com\tTRUE\t/\tTRUE\t2147483647\tds_user_id\t4242\n",
	), "test")
	if err != nil {
		t.Fatal(err)
	}

	var gotDocID, gotLSD, gotDTSG, gotFriendly string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/graphql/query" {
			_ = r.ParseForm()
			gotDocID = r.FormValue("doc_id")
			gotLSD = r.FormValue("lsd")
			gotDTSG = r.FormValue("fb_dtsg")
			gotFriendly = r.FormValue("fb_api_req_friendly_name")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"ok": true}})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := NewClient(ClientOptions{BaseURL: srv.URL, Cookies: jar, MaxRetries: 0})
	sampleHTML := `{"DTSGInitialData",[],{"token":"DTSG_TOK"}} {"LSD",[],{"token":"LSD_TOK"}} "profile_id":"987654" "queryID":"12345678901234567","name":"PolarisProfilePostsTabContentQuery_connection"`
	// Match exact reFBDTSG / reLSDToken syntax
	sampleHTML = `["DTSGInitialData",[],{"token":"DTSG_TOK"}],["LSD",[],{"token":"LSD_TOK"}],"profile_id":"987654","queryID":"12345678901234567","name":"PolarisProfilePostsTabContentQuery_connection"`
	pid := c.extractAuthTokens(sampleHTML)
	if pid != 987654 {
		t.Fatalf("expected profile_id 987654, got %d", pid)
	}
	c.authDocIDs[authQueryPosts] = "12345678901234567"

	doc, err := c.PostAuthGraphQL(context.Background(), authQueryPosts, srv.URL+"/test/", map[string]any{"username": "test"})
	if err != nil {
		t.Fatalf("PostAuthGraphQL failed: %v", err)
	}
	if doc["data"] == nil || gotDocID != "12345678901234567" || gotDTSG != "DTSG_TOK" || gotLSD != "LSD_TOK" || gotFriendly != authQueryPosts {
		t.Fatalf("unexpected form fields: docID=%q dtsg=%q lsd=%q friendly=%q", gotDocID, gotDTSG, gotLSD, gotFriendly)
	}
}

func TestLoopGuardBreaksCyclicCursors(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		cur := "B"
		if r.URL.Query().Get("max_id") == "B" {
			cur = "A"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"more_available": true,
			"next_max_id":    cur,
			"items": []map[string]any{
				{"pk": "1", "code": "SC1", "media_type": 1, "image_versions2": map[string]any{"candidates": []map[string]any{{"url": "https://cdn.example/1.jpg", "width": 1080, "height": 1080}}}},
			},
		})
	}))
	defer srv.Close()

	c := NewClient(ClientOptions{BaseURL: srv.URL, MaxRetries: 0})
	items, err := c.collectPagedSection(context.Background(), "posts", nil, "", SyncOptions{}, nil, nil,
		func(cur string) (map[string]any, error) {
			return c.FetchUserFeedPage(context.Background(), 123, cur)
		}, nil)
	if err == nil {
		t.Fatal("cyclic pagination should report incomplete results")
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 unique item, got %d", len(items))
	}
	if calls > 5 {
		t.Fatalf("loop guard failed: expected <= 5 calls, got %d", calls)
	}
}
