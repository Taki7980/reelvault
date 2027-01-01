package target

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestParseTarget(t *testing.T) {
	tests := []struct {
		name      string
		raw       string
		wantKind  Kind
		wantUser  string
		wantID    int64
		wantSC    string
		wantMedia MediaKind
		wantErr   bool
	}{
		{name: "plain handle", raw: "Alice_01", wantKind: KindProfile, wantUser: "alice_01"},
		{name: "at handle", raw: "@Bob.Smith", wantKind: KindProfile, wantUser: "bob.smith"},
		{name: "numeric user id", raw: "123456789", wantKind: KindUserID, wantID: 123456789},
		{name: "bare instagram url", raw: "instagram.com/Charlie", wantKind: KindProfile, wantUser: "charlie"},
		{name: "www instagram url", raw: "www.instagram.com/Dana/", wantKind: KindProfile, wantUser: "dana"},
		{name: "m instagram url", raw: "m.instagram.com/Eve", wantKind: KindProfile, wantUser: "eve"},
		{name: "https profile url", raw: "https://www.instagram.com/Frank/", wantKind: KindProfile, wantUser: "frank"},
		{name: "http profile url", raw: "http://instagram.com/Grace", wantKind: KindProfile, wantUser: "grace"},
		{name: "post url", raw: "https://www.instagram.com/p/C8AbC_123-x/", wantKind: KindMedia, wantSC: "C8AbC_123-x", wantMedia: MediaPost},
		{name: "reel url", raw: "https://instagram.com/reel/D12345/", wantKind: KindMedia, wantSC: "D12345", wantMedia: MediaReel},
		{name: "reels url", raw: "https://instagram.com/reels/D12345/", wantKind: KindMedia, wantSC: "D12345", wantMedia: MediaReel},
		{name: "tv url", raw: "https://instagram.com/tv/D12345/", wantKind: KindMedia, wantSC: "D12345", wantMedia: MediaTV},
		{name: "user post url", raw: "https://instagram.com/Alice/p/C8AbC_123-x/", wantKind: KindMedia, wantUser: "alice", wantSC: "C8AbC_123-x", wantMedia: MediaPost},
		{name: "stories url", raw: "https://instagram.com/stories/Alice/999/", wantKind: KindProfile, wantUser: "alice"},
		{name: "user reels tab", raw: "https://instagram.com/Alice/reels/", wantKind: KindProfile, wantUser: "alice"},
		{name: "user tagged tab", raw: "https://instagram.com/Alice/tagged/", wantKind: KindProfile, wantUser: "alice"},
		{name: "user saved tab", raw: "https://instagram.com/Alice/saved/", wantKind: KindProfile, wantUser: "alice"},
		{name: "user reposts tab", raw: "https://instagram.com/Alice/reposts/", wantKind: KindProfile, wantUser: "alice"},
		{name: "share link", raw: "https://www.instagram.com/share/reel/BAabc123/?x=1", wantKind: KindShare},
		{name: "share link without id", raw: "https://www.instagram.com/share/", wantErr: true},
		{name: "highlight link", raw: "https://www.instagram.com/stories/highlights/17890/", wantKind: KindHighlight},
		{name: "highlight link without id", raw: "https://www.instagram.com/stories/highlights/", wantErr: true},
		{name: "empty", raw: "   ", wantErr: true},
		{name: "numeric zero", raw: "0", wantErr: true},
		{name: "reserved accounts", raw: "accounts", wantErr: true},
		{name: "reserved direct", raw: "https://instagram.com/direct/inbox/", wantErr: true},
		{name: "reserved explore", raw: "explore", wantErr: true},
		{name: "non ig host", raw: "https://example.com/alice", wantErr: true},
		{name: "double dot handle", raw: "alice..bob", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseTarget(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseTarget(%q) expected error, got %+v", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseTarget(%q) unexpected error: %v", tc.raw, err)
			}
			if got.Kind != tc.wantKind || got.Username != tc.wantUser || got.UserID != tc.wantID || got.Shortcode != tc.wantSC || got.MediaKind != tc.wantMedia {
				t.Fatalf("ParseTarget(%q) = %+v, want kind=%s user=%s id=%d sc=%s media=%s",
					tc.raw, got, tc.wantKind, tc.wantUser, tc.wantID, tc.wantSC, tc.wantMedia)
			}
		})
	}
}

func TestShortcodeRoundTrip(t *testing.T) {
	id, err := ShortcodeToMediaID("B")
	if err == nil {
		t.Fatalf("expected error for short shortcode, got id=%d", id)
	}

	const sampleID int64 = 123456789012345
	sc := MediaIDToShortcode(sampleID)
	if sc == "" {
		t.Fatalf("MediaIDToShortcode(%d) returned empty string", sampleID)
	}
	gotID, err := ShortcodeToMediaID(sc)
	if err != nil {
		t.Fatalf("ShortcodeToMediaID(%q) unexpected error: %v", sc, err)
	}
	if gotID != sampleID {
		t.Fatalf("round trip mismatch: got %d, want %d", gotID, sampleID)
	}
}

func TestShortcodeToMediaIDIgnoresPrivatePostSuffix(t *testing.T) {
	want, err := ShortcodeToMediaID("C8AbC_123-x")
	if err != nil {
		t.Fatal(err)
	}
	got, err := ShortcodeToMediaID("C8AbC_123-x" + "0123456789abcdefghijABCDEFGH")
	if err != nil || got != want {
		t.Fatalf("private post shortcode gave %d, %v; want %d", got, err, want)
	}
}

func TestParseSectionsAndResolve(t *testing.T) {
	got, err := ParseSections("posts, reels, posts, PROFILE")
	if err != nil {
		t.Fatalf("ParseSections unexpected error: %v", err)
	}
	want := []string{"posts", "reels", "profile"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseSections = %v, want %v", got, want)
	}

	all, err := ParseSections("all")
	if err != nil {
		t.Fatalf("ParseSections(all) unexpected error: %v", err)
	}
	if !reflect.DeepEqual(all, AllSections) {
		t.Fatalf("ParseSections(all) = %v, want %v", all, AllSections)
	}

	if old, err := ParseSections("igtv"); err != nil || !reflect.DeepEqual(old, []string{"igtv"}) {
		t.Fatalf("ParseSections(igtv) = %v, %v; old scripts must keep working", old, err)
	}

	if _, err := ParseSections("posts,invalid_section"); err == nil {
		t.Fatalf("expected error for invalid section")
	}

	pub := ResolveSections(nil, []string{"reels"}, false)
	if !reflect.DeepEqual(pub, []string{"profile", "posts"}) {
		t.Fatalf("public resolve = %v, want [profile posts]", pub)
	}

	authOwn := ResolveSections(nil, nil, true)
	wantOwn := []string{"profile", "posts", "reels", "reposts", "stories", "highlights"}
	if !reflect.DeepEqual(authOwn, wantOwn) {
		t.Fatalf("auth own resolve = %v, want %v", authOwn, wantOwn)
	}
}

func TestLoadTargetsFromFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "targets.txt")
	content := "# comment line\n\n  @alice  \n# another comment\nbob\n"
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("write temp file: %v", err)
	}

	got, err := LoadTargetsFromFile(p)
	if err != nil {
		t.Fatalf("LoadTargetsFromFile error: %v", err)
	}
	want := []string{"@alice", "bob"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LoadTargetsFromFile = %v, want %v", got, want)
	}
}
