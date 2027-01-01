package gallery

import (
	"context"
	"encoding/json"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Taki7980/reelvault/internal/layout"
)

// Item represents one photo or video rendered in the offline HTML gallery viewer.
type Item struct {
	RelPath    string `json:"path"`
	ThumbPath  string `json:"thumb,omitempty"`
	Section    string `json:"section"`
	Name       string `json:"name"`
	IsVideo    bool   `json:"is_video"`
	IsCarousel bool   `json:"is_carousel,omitempty"`
	Slide      int    `json:"slide,omitempty"`
	GroupKey   string `json:"group_key,omitempty"`
	Mark       string `json:"mark,omitempty"`
	Size       int64  `json:"size"`
	TakenAt    string `json:"taken_at,omitempty"`
	Caption    string `json:"caption,omitempty"`
	Shortcode  string `json:"shortcode,omitempty"`
}

// Data holds the full gallery payload embedded into gallery.html.
type Data struct {
	Title       string   `json:"title"`
	GeneratedAt string   `json:"generated_at"`
	Sections    []string `json:"sections"`
	Items       []Item   `json:"items"`
	TotalBytes  int64    `json:"total_bytes"`
}

// ScanArchive scans archiveDir in a single WalkDir pass (collecting metadata JSON,
// video thumbnails, and media items) and returns gallery Data.
func ScanArchive(archiveDir string) (Data, error) {
	data := Data{
		Title:       filepath.Base(archiveDir),
		GeneratedAt: time.Now().UTC().Format("2006-01-02 15:04 UTC"),
	}
	type metaInfo struct{ caption, shortcode, taken string }
	type secKey struct{ sec, key string }
	metaBySecKey := make(map[secKey]metaInfo)
	metaBySecID := make(map[secKey]metaInfo)
	metaByKey := make(map[string]metaInfo)
	metaByID := make(map[string]metaInfo)
	thumbsBySec := make(map[secKey]string)
	thumbs := make(map[string]string)
	keyCount := make(map[secKey]int)
	secSet := make(map[string]bool)

	type rawMedia struct {
		slashRel string
		lowerRel string
		parts    []string
		name     string
		sec      string
		size     int64
		isVid    bool
		parsed   layout.ItemName
		hasParse bool
		groupKey string
		slideNum int
	}
	var media []rawMedia

	setMeta := func(m map[secKey]metaInfo, k secKey, info metaInfo) {
		if prev, ok := m[k]; ok && prev.caption != "" && info.caption == "" {
			return
		}
		m[k] = info
	}
	setMetaGlobal := func(m map[string]metaInfo, k string, info metaInfo) {
		if prev, ok := m[k]; ok && prev.caption != "" && info.caption == "" {
			return
		}
		m[k] = info
	}

	// Single WalkDir pass: gather metadata JSON, thumbnails, and media items together.
	err := filepath.WalkDir(archiveDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		name := d.Name()
		if layout.IsTempFile(name) {
			return nil
		}
		rel, rErr := filepath.Rel(archiveDir, path)
		if rErr != nil {
			return nil
		}
		slashRel := filepath.ToSlash(rel)
		lowerRel := strings.ToLower(slashRel)
		lowerName := strings.ToLower(name)
		parts := strings.Split(slashRel, "/")
		parsed, hasParse := layout.ParseItemName(name)

		inThumbDir := strings.Contains(lowerRel, "/thumbnails/") || strings.HasPrefix(lowerRel, ".meta/thumbnails/")
		if (inThumbDir || (len(parts) == 1 && hasParse && parsed.Thumb)) && layout.IsImageFile(name) {
			sec := sectionFromParts(parts, ".meta/thumbnails/", lowerRel)
			stem := strings.TrimSuffix(name, filepath.Ext(name))
			stemNoP := strings.TrimSuffix(stem, "p")
			if hasParse {
				tKey := parsed.Key()
				if parsed.Slide != "" {
					tKey += "_" + parsed.Slide
				}
				thumbsBySec[secKey{sec, tKey}] = slashRel
				if _, exists := thumbs[tKey]; !exists {
					thumbs[tKey] = slashRel
				}
				if parsed.Slide == "" {
					thumbsBySec[secKey{sec, parsed.ID}] = slashRel
					if _, exists := thumbs[parsed.ID]; !exists {
						thumbs[parsed.ID] = slashRel
					}
				}
			}
			thumbsBySec[secKey{sec, stemNoP}] = slashRel
			if _, exists := thumbs[stemNoP]; !exists {
				thumbs[stemNoP] = slashRel
			}
			if !hasParse {
				if idx := strings.LastIndex(stemNoP, "_"); idx >= 0 && idx+1 < len(stemNoP) {
					tail := stemNoP[idx+1:]
					thumbsBySec[secKey{sec, tail}] = slashRel
					if _, exists := thumbs[tail]; !exists {
						thumbs[tail] = slashRel
					}
				}
			}
			return nil
		}

		if strings.HasSuffix(lowerName, ".json") {
			if lowerName == "catalog.json" {
				return nil
			}
			if strings.HasPrefix(lowerRel, ".meta/") && !strings.HasPrefix(lowerRel, ".meta/metadata/") {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return nil
			}
			var doc map[string]any
			if json.Unmarshal(raw, &doc) != nil {
				return nil
			}
			capText := extractCaption(doc)
			sc := stringField(doc, "code", "shortcode")
			taken := ""
			if ts := int64Field(doc, "taken_at", "taken_at_timestamp"); ts > 0 {
				if ts > 1_000_000_000_000 {
					ts /= 1_000_000
				}
				taken = time.Unix(ts, 0).UTC().Format("2006-01-02 15:04")
			}
			sec := sectionFromParts(parts, ".meta/metadata/", lowerRel)
			stem := strings.TrimSuffix(name, filepath.Ext(name))
			info := metaInfo{capText, sc, taken}
			setMeta(metaBySecKey, secKey{sec, stem}, info)
			setMetaGlobal(metaByKey, stem, info)
			if hasParse {
				key := parsed.Key()
				setMeta(metaBySecKey, secKey{sec, key}, info)
				setMetaGlobal(metaByKey, key, info)
				setMeta(metaBySecID, secKey{sec, parsed.ID}, info)
				setMetaGlobal(metaByID, parsed.ID, info)
			} else if idx := strings.LastIndex(stem, "_"); idx >= 0 && idx+1 < len(stem) {
				tail := stem[idx+1:]
				setMeta(metaBySecID, secKey{sec, tail}, info)
				setMetaGlobal(metaByID, tail, info)
			}
			return nil
		}

		if !layout.IsMediaFile(name) {
			return nil
		}
		if strings.Contains(lowerRel, "/metadata/") || strings.HasPrefix(lowerRel, ".meta/") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() == 0 {
			return nil
		}
		sec := "root"
		if len(parts) > 1 {
			sec = normalizeSectionLabel(parts[0])
		}
		secSet[sec] = true

		groupKey := ""
		slideNum := 0
		if hasParse {
			groupKey = parsed.Key()
			if parsed.Slide != "" {
				slideNum, _ = strconv.Atoi(parsed.Slide)
			}
		} else if len(parts) >= 3 && (strings.Contains(lowerRel, "/carousels/") || (!strings.EqualFold(parts[1], "photos") && !strings.EqualFold(parts[1], "videos") && !strings.EqualFold(sec, "highlights"))) {
			folder := parts[len(parts)-2]
			if fParsed, fOK := layout.ParseItemName(folder); fOK {
				groupKey = fParsed.Key()
			} else {
				groupKey = folder
			}
			stem := strings.TrimSuffix(name, filepath.Ext(name))
			if n, nErr := strconv.Atoi(stem); nErr == nil && n > 0 {
				slideNum = n
			}
		}
		if groupKey != "" {
			keyCount[secKey{sec, groupKey}]++
		}

		media = append(media, rawMedia{
			slashRel: slashRel,
			lowerRel: lowerRel,
			parts:    parts,
			name:     name,
			sec:      sec,
			size:     info.Size(),
			isVid:    layout.IsVideoFile(name),
			parsed:   parsed,
			hasParse: hasParse,
			groupKey: groupKey,
			slideNum: slideNum,
		})
		return nil
	})
	if err != nil {
		return data, err
	}

	lookupMeta := func(rm rawMedia, stem string, isOldCarousel bool) metaInfo {
		pick := func(m metaInfo, ok bool) (metaInfo, bool) {
			if !ok {
				return metaInfo{}, false
			}
			return m, m.caption != "" || m.shortcode != "" || m.taken != ""
		}
		candidates := make([]secKey, 0, 4)
		idCandidates := make([]string, 0, 2)
		candidates = append(candidates, secKey{rm.sec, stem})
		if rm.hasParse {
			candidates = append(candidates, secKey{rm.sec, rm.parsed.Key()})
			idCandidates = append(idCandidates, rm.parsed.ID)
		}
		if isOldCarousel && len(rm.parts) >= 3 {
			folder := rm.parts[len(rm.parts)-2]
			candidates = append(candidates, secKey{rm.sec, folder})
			if fParsed, fOK := layout.ParseItemName(folder); fOK {
				candidates = append(candidates, secKey{rm.sec, fParsed.Key()})
				idCandidates = append(idCandidates, fParsed.ID)
			} else if idx := strings.LastIndex(folder, "_"); idx >= 0 && idx+1 < len(folder) {
				idCandidates = append(idCandidates, folder[idx+1:])
			}
		} else if !rm.hasParse {
			if idx := strings.LastIndex(stem, "_"); idx >= 0 && idx+1 < len(stem) {
				idCandidates = append(idCandidates, stem[idx+1:])
			}
		}
		// Prefer metadata from the same section first.
		for _, c := range candidates {
			if m, ok := pick(metaBySecKey[c], true); ok {
				return m
			}
		}
		for _, id := range idCandidates {
			if m, ok := pick(metaBySecID[secKey{rm.sec, id}], true); ok {
				return m
			}
		}
		// Fall back across sections if no same-section metadata was saved.
		for _, c := range candidates {
			if m, ok := pick(metaByKey[c.key], true); ok {
				return m
			}
		}
		for _, id := range idCandidates {
			if m, ok := pick(metaByID[id], true); ok {
				return m
			}
		}
		return metaInfo{}
	}

	lookupThumb := func(rm rawMedia, stem string, isOldCarousel bool) string {
		if rm.hasParse {
			if rm.parsed.Slide != "" {
				slideKey := rm.parsed.Key() + "_" + rm.parsed.Slide
				if t, ok := thumbsBySec[secKey{rm.sec, slideKey}]; ok {
					return t
				}
				if t, ok := thumbs[slideKey]; ok {
					return t
				}
			} else {
				for _, k := range []string{stem, rm.parsed.Key(), rm.parsed.ID} {
					if t, ok := thumbsBySec[secKey{rm.sec, k}]; ok {
						return t
					}
				}
				for _, k := range []string{stem, rm.parsed.Key(), rm.parsed.ID} {
					if t, ok := thumbs[k]; ok {
						return t
					}
				}
			}
			return ""
		}
		if isOldCarousel && len(rm.parts) >= 3 {
			folder := rm.parts[len(rm.parts)-2]
			k := folder + "_" + stem
			if t, ok := thumbsBySec[secKey{rm.sec, k}]; ok {
				return t
			}
			if t, ok := thumbs[k]; ok {
				return t
			}
		}
		if t, ok := thumbsBySec[secKey{rm.sec, stem}]; ok {
			return t
		}
		if t, ok := thumbs[stem]; ok {
			return t
		}
		if idx := strings.LastIndex(stem, "_"); idx >= 0 && idx+1 < len(stem) {
			tail := stem[idx+1:]
			if t, ok := thumbsBySec[secKey{rm.sec, tail}]; ok {
				return t
			}
			if t, ok := thumbs[tail]; ok {
				return t
			}
		}
		return ""
	}

	data.Items = make([]Item, 0, len(media))
	for _, rm := range media {
		stem := strings.TrimSuffix(rm.name, filepath.Ext(rm.name))
		isOldCarousel := strings.Contains(rm.lowerRel, "/carousels/") || (len(rm.parts) == 3 && !strings.EqualFold(rm.parts[1], "photos") && !strings.EqualFold(rm.parts[1], "videos") && !strings.EqualFold(rm.sec, "highlights"))
		isCarousel := isOldCarousel || (rm.hasParse && (rm.parsed.Slide != "" || keyCount[secKey{rm.sec, rm.parsed.Key()}] > 1))

		meta := lookupMeta(rm, stem, isOldCarousel)
		taken := meta.taken
		if taken == "" {
			if rm.hasParse {
				taken = inferDateFromName(rm.parsed.Date)
			} else if isOldCarousel && len(rm.parts) >= 3 {
				taken = inferDateFromName(rm.parts[len(rm.parts)-2])
			} else {
				taken = inferDateFromName(rm.slashRel)
			}
		}

		thumbRel := ""
		if rm.isVid {
			thumbRel = lookupThumb(rm, stem, isOldCarousel)
		}

		mark := ""
		if rm.hasParse && rm.parsed.Mark != "" {
			mark = formatMark(rm.parsed.Mark)
		} else if rm.sec == "highlights" && len(rm.parts) == 3 && !strings.EqualFold(rm.parts[1], "photos") && !strings.EqualFold(rm.parts[1], "videos") {
			mark = highlightTitleFromFolder(rm.parts[1])
		}

		data.Items = append(data.Items, Item{
			RelPath:    rm.slashRel,
			ThumbPath:  thumbRel,
			Section:    rm.sec,
			Name:       rm.name,
			IsVideo:    rm.isVid,
			IsCarousel: isCarousel,
			Slide:      rm.slideNum,
			GroupKey:   rm.groupKey,
			Mark:       mark,
			Size:       rm.size,
			TakenAt:    taken,
			Caption:    meta.caption,
			Shortcode:  meta.shortcode,
		})
		data.TotalBytes += rm.size
	}

	sort.SliceStable(data.Items, func(i, j int) bool {
		a, b := data.Items[i], data.Items[j]
		if a.TakenAt != b.TakenAt {
			return a.TakenAt > b.TakenAt
		}
		if a.Section == b.Section && a.GroupKey != "" && a.GroupKey == b.GroupKey && a.Slide != b.Slide {
			return a.Slide < b.Slide
		}
		return a.RelPath > b.RelPath
	})

	for s := range secSet {
		data.Sections = append(data.Sections, s)
	}
	sort.Strings(data.Sections)
	return data, nil
}

// GenerateStatic writes a self-contained offline gallery.html inside archiveDir.
func GenerateStatic(archiveDir string) (string, error) {
	return GenerateStaticWithTitle(archiveDir, "")
}

// GenerateStaticWithTitle writes gallery.html inside archiveDir with an optional display title override.
func GenerateStaticWithTitle(archiveDir, title string) (string, error) {
	data, err := ScanArchive(archiveDir)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(title) != "" {
		data.Title = strings.TrimSpace(title)
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return "", err
	}
	dest := filepath.Join(archiveDir, "gallery.html")
	tmp, err := os.CreateTemp(archiveDir, ".gallery-*.tmp")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	tmpl, err := template.New("gallery").Parse(galleryHTML)
	if err != nil {
		_ = tmp.Close()
		return "", err
	}
	safeJSON := strings.ReplaceAll(string(payload), "</", `<\/`)
	err = tmpl.Execute(tmp, struct {
		Title string
		JSON  template.JS
	}{
		Title: data.Title,
		JSON:  template.JS(safeJSON),
	})
	if cerr := tmp.Close(); err == nil && cerr != nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	if err := os.Rename(tmpName, dest); err != nil {
		return "", err
	}
	cleanup = false
	return dest, nil
}

// Serve serves archiveDir on a loopback-only HTTP server with live gallery.html and static media files.
func Serve(ctx context.Context, archiveDir, addr string) error {
	if addr == "" {
		addr = "127.0.0.1:8765"
	}
	if _, err := GenerateStatic(archiveDir); err != nil {
		return err
	}
	mux := http.NewServeMux()
	fileServer := http.FileServer(http.Dir(archiveDir))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.ServeFile(w, r, filepath.Join(archiveDir, "gallery.html"))
			return
		}
		fileServer.ServeHTTP(w, r)
	})
	mux.HandleFunc("/api/items", func(w http.ResponseWriter, r *http.Request) {
		data, err := ScanArchive(archiveDir)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(data)
	})
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()
	err := srv.ListenAndServe()
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

func sectionFromParts(parts []string, metaPrefix, lowerRel string) string {
	if strings.HasPrefix(lowerRel, metaPrefix) && len(parts) >= 4 {
		return normalizeSectionLabel(parts[2])
	}
	if len(parts) > 1 {
		return normalizeSectionLabel(parts[0])
	}
	return "root"
}

func formatMark(raw string) string {
	if strings.EqualFold(raw, "trial") {
		return "trial"
	}
	if strings.HasPrefix(raw, "from-") && len(raw) > 5 {
		return "from " + raw[5:]
	}
	return strings.ReplaceAll(raw, "_", " ")
}

func highlightTitleFromFolder(folder string) string {
	if idx := strings.IndexByte(folder, '_'); idx >= 0 && idx+1 < len(folder) {
		prefix := folder[:idx]
		allDigits := len(prefix) > 0
		for _, r := range prefix {
			if r < '0' || r > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			return strings.ReplaceAll(folder[idx+1:], "_", " ")
		}
	}
	return ""
}

func normalizeSectionLabel(dir string) string {
	lower := strings.ToLower(dir)
	if idx := strings.IndexByte(lower, '_'); idx >= 0 && idx+1 < len(lower) {
		prefix := lower[:idx]
		allDigits := true
		for _, r := range prefix {
			if r < '0' || r > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			return lower[idx+1:]
		}
	}
	return lower
}

func extractCaption(doc map[string]any) string {
	if c, ok := doc["caption"].(map[string]any); ok {
		if t, ok := c["text"].(string); ok {
			return t
		}
	}
	if em, ok := doc["edge_media_to_caption"].(map[string]any); ok {
		if edges, ok := em["edges"].([]any); ok && len(edges) > 0 {
			if e0, ok := edges[0].(map[string]any); ok {
				if n, ok := e0["node"].(map[string]any); ok {
					if t, ok := n["text"].(string); ok {
						return t
					}
				}
			}
		}
	}
	return ""
}

func stringField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func int64Field(m map[string]any, keys ...string) int64 {
	for _, k := range keys {
		switch v := m[k].(type) {
		case float64:
			if v > 0 {
				return int64(v)
			}
		case int64:
			if v > 0 {
				return v
			}
		}
	}
	return 0
}

func inferDateFromName(s string) string {
	base := filepath.Base(s)
	if len(base) >= 19 && base[4] == '-' && base[7] == '-' && base[10] == '_' {
		return base[:10] + " " + strings.ReplaceAll(base[11:16], "-", ":")
	}
	return ""
}

const galleryHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>ReelVault · {{.Title}}</title>
<style>
  :root{--bg:#0b0d12;--surface:#141821;--border:#232938;--text:#eef2f7;--muted:#8d99ae;--accent:#6ca0ff;--radius:14px}
  @media(prefers-color-scheme:light){:root{--bg:#f5f6f8;--surface:#ffffff;--border:#e2e6ed;--text:#111827;--muted:#6b7280;--accent:#2563eb}}
  *{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--text);font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;-webkit-font-smoothing:antialiased}
  header{position:sticky;top:0;z-index:20;backdrop-filter:blur(16px);background:color-mix(in srgb,var(--bg) 82%,transparent);border-bottom:1px solid var(--border);padding:16px 24px}
  .top{max-width:1360px;margin:0 auto;display:flex;flex-wrap:wrap;gap:14px;align-items:center;justify-content:space-between}
  .brand{display:flex;flex-direction:column;gap:2px}
  h1{margin:0;font-size:20px;font-weight:650;letter-spacing:-0.02em}
  .meta{color:var(--muted);font-size:12px}
  .controls{display:flex;flex-wrap:wrap;gap:10px;align-items:center}
  input[type=search],select{background:var(--surface);border:1px solid var(--border);color:var(--text);border-radius:10px;padding:8px 12px;font-size:13px;outline:none}
  input[type=search]{min-width:220px}
  input[type=search]:focus,select:focus{border-color:var(--accent)}
  .tabs{max-width:1360px;margin:12px auto 0;display:flex;flex-wrap:wrap;gap:6px}
  .tab{border:1px solid var(--border);background:var(--surface);color:var(--muted);border-radius:999px;padding:5px 13px;font-size:12px;cursor:pointer;text-transform:capitalize;transition:.15s}
  .tab.active,.tab:hover{color:var(--text);border-color:var(--accent)}
  .tab.active{background:color-mix(in srgb,var(--accent) 16%,var(--surface))}
  main{max-width:1360px;margin:20px auto;padding:0 24px 60px}
  .grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(220px,1fr));gap:12px}
  .card{position:relative;aspect-ratio:1/1;border-radius:var(--radius);overflow:hidden;background:var(--surface);border:1px solid var(--border);cursor:pointer;transition:transform .16s ease,border-color .16s ease}
  .card:hover{transform:translateY(-2px);border-color:var(--accent)}
  .card img,.card video{width:100%;height:100%;object-fit:cover;display:block}
  .badge{position:absolute;top:10px;right:10px;background:rgba(0,0,0,.68);color:#fff;font-size:11px;font-weight:600;padding:3px 8px;border-radius:999px}
  .sec-tag{position:absolute;left:10px;bottom:10px;background:rgba(0,0,0,.62);color:#e5e7eb;font-size:10px;padding:2px 7px;border-radius:6px;text-transform:uppercase;letter-spacing:.04em}
  .empty{text-align:center;padding:80px 16px;color:var(--muted)}
  .lb{position:fixed;inset:0;z-index:50;background:rgba(0,0,0,.92);display:none;align-items:center;justify-content:center;padding:24px}
  .lb.open{display:flex}
  .lb-inner{max-width:1180px;width:100%;max-height:92vh;display:grid;grid-template-columns:minmax(0,1fr) 320px;gap:20px;background:var(--surface);border:1px solid var(--border);border-radius:18px;overflow:hidden}
  @media(max-width:860px){.lb-inner{grid-template-columns:1fr;max-height:95vh;overflow:auto}}
  .lb-media{background:#000;display:flex;align-items:center;justify-content:center;min-height:360px;max-height:90vh}
  .lb-media img,.lb-media video{max-width:100%;max-height:88vh;object-fit:contain}
  .lb-side{padding:20px;display:flex;flex-direction:column;gap:12px;overflow:auto;max-height:88vh}
  .lb-cap{font-size:13px;line-height:1.5;white-space:pre-wrap;word-break:break-word;color:var(--text)}
  .lb-meta{font-size:12px;color:var(--muted);display:flex;flex-direction:column;gap:4px}
  .lb-nav{margin-top:auto;display:flex;gap:8px}
  .btn{border:1px solid var(--border);background:var(--bg);color:var(--text);border-radius:10px;padding:8px 12px;font-size:12px;cursor:pointer}
  .btn:hover{border-color:var(--accent)}
</style>
</head>
<body>
<header>
  <div class="top">
    <div class="brand">
      <h1 id="title">ReelVault</h1>
      <div class="meta" id="meta"></div>
    </div>
    <div class="controls">
      <div id="typeFilter" style="display:flex;gap:4px">
        <button class="tab active" data-type="all">All</button>
        <button class="tab" data-type="photos">Photos</button>
        <button class="tab" data-type="videos">Videos</button>
      </div>
      <select id="sortBy" aria-label="Sort order">
        <option value="newest">Newest</option>
        <option value="oldest">Oldest</option>
        <option value="largest">Largest</option>
      </select>
      <input id="q" type="search" placeholder="Search captions, dates, filenames…" autocomplete="off">
    </div>
  </div>
  <div class="tabs" id="tabs"></div>
</header>
<main>
  <div class="grid" id="grid"></div>
  <div class="empty" id="empty" hidden>No matching media items.</div>
</main>
<div class="lb" id="lb" role="dialog" aria-modal="true">
  <div class="lb-inner">
    <div class="lb-media" id="lbMedia"></div>
    <div class="lb-side">
      <div class="lb-meta" id="lbMeta"></div>
      <div class="lb-cap" id="lbCap"></div>
      <div class="lb-nav">
        <button class="btn" id="prevBtn">← Prev</button>
        <button class="btn" id="nextBtn">Next →</button>
        <a class="btn" id="dlBtn" download style="text-decoration:none;display:inline-flex;align-items:center">Save</a>
        <a class="btn" id="igBtn" target="_blank" rel="noopener noreferrer" style="text-decoration:none;display:none;align-items:center">Instagram ↗</a>
        <button class="btn" id="closeBtn">Esc</button>
      </div>
    </div>
  </div>
</div>
<script>
const DATA = {{.JSON}};
let activeSec = 'all';
let activeType = 'all';
let sortBy = 'newest';
let query = '';
let filtered = [];
let idx = -1;
const fmtBytes = b => b < 1024 ? b+' B' : b < 1048576 ? (b/1024).toFixed(1)+' KB' : b < 1073741824 ? (b/1048576).toFixed(1)+' MB' : (b/1073741824).toFixed(2)+' GB';
const SEC_LABELS = {
  posts: 'Posts',
  reels: 'Reels',
  reposts: 'Reposts',
  stories: 'Stories',
  highlights: 'Highlights',
  tagged: 'Tagged',
  saved: 'Saved',
  igtv: 'IGTV',
  profile: 'Profile',
  root: 'Archive'
};
const secLabel = s => SEC_LABELS[s] || (s ? s.charAt(0).toUpperCase() + s.slice(1) : 'Archive');
document.getElementById('title').textContent = '@' + DATA.title;
document.getElementById('meta').textContent = DATA.items.length + ' items · ' + fmtBytes(DATA.total_bytes) + ' · Offline Gallery · ' + DATA.generated_at;
const tabs = document.getElementById('tabs');
['all', ...DATA.sections].forEach(s => {
  const b = document.createElement('button');
  b.className = 'tab' + (s === 'all' ? ' active' : '');
  const cnt = s === 'all' ? DATA.items.length : DATA.items.filter(x => x.section === s).length;
  b.textContent = (s === 'all' ? 'All' : secLabel(s)) + ' (' + cnt + ')';
  b.onclick = () => { activeSec = s; tabs.querySelectorAll('.tab').forEach(t => t.classList.remove('active')); b.classList.add('active'); render(); };
  tabs.appendChild(b);
});
document.querySelectorAll('#typeFilter .tab').forEach(b => {
  b.onclick = () => { activeType = b.dataset.type; document.querySelectorAll('#typeFilter .tab').forEach(t => t.classList.remove('active')); b.classList.add('active'); render(); };
});
document.getElementById('sortBy').addEventListener('change', e => { sortBy = e.target.value; render(); });
document.getElementById('q').addEventListener('input', e => { query = e.target.value.trim().toLowerCase(); render(); });
function encodePath(p){ return p.split('/').map(encodeURIComponent).join('/'); }
function render(){
  filtered = DATA.items.filter(x => (activeSec === 'all' || x.section === activeSec) && (activeType === 'all' || (activeType === 'videos' ? x.is_video : !x.is_video)) && (!query || (x.caption||'').toLowerCase().includes(query) || x.name.toLowerCase().includes(query) || (x.mark||'').toLowerCase().includes(query) || (x.taken_at||'').includes(query) || (x.shortcode||'').toLowerCase().includes(query)));
  if (sortBy === 'oldest') filtered.sort((a,b) => {
    const dt = (a.taken_at||'').localeCompare(b.taken_at||'');
    if (dt !== 0) return dt;
    if (a.section === b.section && a.group_key && a.group_key === b.group_key) return (a.slide||0) - (b.slide||0);
    return a.path.localeCompare(b.path);
  });
  else if (sortBy === 'largest') filtered.sort((a,b) => b.size - a.size);
  const grid = document.getElementById('grid');
  grid.innerHTML = '';
  document.getElementById('empty').hidden = filtered.length > 0;
  const shown = filtered.length === DATA.items.length ? DATA.items.length + ' items' : 'Showing ' + filtered.length + ' of ' + DATA.items.length + ' items';
  document.getElementById('meta').textContent = shown + ' · ' + fmtBytes(DATA.total_bytes) + ' · Offline Gallery · ' + DATA.generated_at;
  filtered.forEach((it, i) => {
    const c = document.createElement('div');
    c.className = 'card';
    c.onclick = () => openLB(i);
    if (it.is_video) {
      if (it.thumb) {
        const img = document.createElement('img'); img.src = encodePath(it.thumb); img.loading = 'lazy'; img.alt = it.name; c.appendChild(img);
      } else {
        const v = document.createElement('video'); v.src = encodePath(it.path); v.muted = true; v.preload = 'metadata'; c.appendChild(v);
      }
      const parts = ['VIDEO'];
      if (it.is_carousel) parts.push(it.slide ? 'SLIDE ' + it.slide : 'SLIDE');
      if (it.mark) parts.push(it.mark);
      const b = document.createElement('span'); b.className = 'badge'; b.textContent = parts.join(' · '); c.appendChild(b);
    } else {
      const img = document.createElement('img'); img.src = encodePath(it.path); img.loading = 'lazy'; img.alt = it.name; c.appendChild(img);
      if (it.is_carousel || it.mark) {
        const parts = [];
        if (it.is_carousel) parts.push(it.slide ? 'SLIDE ' + it.slide : 'CAROUSEL');
        if (it.mark) parts.push(it.mark);
        const b = document.createElement('span'); b.className = 'badge'; b.textContent = parts.join(' · '); c.appendChild(b);
      }
    }
    const tag = document.createElement('span'); tag.className = 'sec-tag'; tag.textContent = secLabel(it.section); c.appendChild(tag);
    grid.appendChild(c);
  });
}
function openLB(i){
  if (i < 0 || i >= filtered.length) return;
  idx = i; const it = filtered[i];
  const m = document.getElementById('lbMedia'); m.textContent = '';
  const src = encodePath(it.path);
  if (it.is_video) {
    const v = document.createElement('video'); v.src = src; v.controls = true; v.autoplay = true; m.appendChild(v);
  } else {
    const img = document.createElement('img'); img.src = src; img.alt = it.name; m.appendChild(img);
  }
  const meta = document.getElementById('lbMeta');
  meta.textContent = '';
  const s1 = document.createElement('strong'); s1.textContent = secLabel(it.section).toUpperCase() + '  (' + (i+1) + ' / ' + filtered.length + ')';
  const s2 = document.createElement('span'); s2.textContent = (it.taken_at || 'Unknown date') + ' · ' + fmtBytes(it.size);
  const s3 = document.createElement('span'); s3.textContent = it.name + (it.shortcode ? ' · ' + it.shortcode : '');
  meta.append(s1, s2, s3);
  if (it.mark) {
    const s4 = document.createElement('span'); s4.textContent = it.mark;
    meta.append(s4);
  }
  const dl = document.getElementById('dlBtn'); dl.href = src; dl.download = it.name;
  const ig = document.getElementById('igBtn');
  if (it.shortcode) {
    ig.href = 'https://www.instagram.com/' + (it.section === 'reels' ? 'reel/' : 'p/') + encodeURIComponent(it.shortcode) + '/';
    ig.style.display = 'inline-flex';
  } else {
    ig.style.display = 'none';
  }
  document.getElementById('lbCap').textContent = it.caption || 'No caption saved.';
  document.getElementById('lb').classList.add('open');
}
function closeLB(){ document.getElementById('lb').classList.remove('open'); document.getElementById('lbMedia').innerHTML=''; }
document.getElementById('prevBtn').onclick = () => openLB((idx - 1 + filtered.length) % filtered.length);
document.getElementById('nextBtn').onclick = () => openLB((idx + 1) % filtered.length);
document.getElementById('closeBtn').onclick = closeLB;
document.getElementById('lb').addEventListener('click', e => { if (e.target.id === 'lb') closeLB(); });
window.addEventListener('keydown', e => {
  if (!document.getElementById('lb').classList.contains('open')) return;
  if (e.key === 'Escape') closeLB();
  if (e.key === 'ArrowLeft') openLB((idx - 1 + filtered.length) % filtered.length);
  if (e.key === 'ArrowRight') openLB((idx + 1) % filtered.length);
});
render();
</script>
</body>
</html>`
