package gallery

import (
	"context"
	"encoding/json"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Taki7980/reelvault/internal/layout"
)

// Item represents one photo or video rendered in the offline HTML gallery viewer.
type Item struct {
	RelPath   string `json:"path"`
	ThumbPath string `json:"thumb,omitempty"`
	Section   string `json:"section"`
	Name      string `json:"name"`
	IsVideo   bool   `json:"is_video"`
	Size      int64  `json:"size"`
	TakenAt   string `json:"taken_at,omitempty"`
	Caption   string `json:"caption,omitempty"`
	Shortcode string `json:"shortcode,omitempty"`
}

// Data holds the full gallery payload embedded into gallery.html.
type Data struct {
	Title       string   `json:"title"`
	GeneratedAt string   `json:"generated_at"`
	Sections    []string `json:"sections"`
	Items       []Item   `json:"items"`
	TotalBytes  int64    `json:"total_bytes"`
}

// ScanArchive scans archiveDir (including metadata JSON captions/shortcodes) and returns gallery Data.
func ScanArchive(archiveDir string) (Data, error) {
	data := Data{
		Title:       filepath.Base(archiveDir),
		GeneratedAt: time.Now().UTC().Format("2006-01-02 15:04 UTC"),
	}
	captions := make(map[string]struct{ caption, shortcode, taken string })
	secSet := make(map[string]bool)

	// First pass: collect sidecar JSON metadata keyed by post/media ID or filename stem.
	_ = filepath.WalkDir(archiveDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(strings.ToLower(d.Name()), ".json") {
			return nil
		}
		raw, rErr := os.ReadFile(path)
		if rErr != nil {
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
		stem := strings.TrimSuffix(d.Name(), filepath.Ext(d.Name()))
		captions[stem] = struct{ caption, shortcode, taken string }{capText, sc, taken}
		if idx := strings.LastIndex(stem, "_"); idx >= 0 && idx+1 < len(stem) {
			captions[stem[idx+1:]] = struct{ caption, shortcode, taken string }{capText, sc, taken}
		}
		return nil
	})

	// Second pass: collect media items (skip thumbnails/temp/metadata/profile pics in main grid? keep profile pic separately).
	err := filepath.WalkDir(archiveDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		name := d.Name()
		if layout.IsTempFile(name) || !layout.IsMediaFile(name) {
			return nil
		}
		rel, err := filepath.Rel(archiveDir, path)
		if err != nil {
			return nil
		}
		slashRel := filepath.ToSlash(rel)
		lowerRel := strings.ToLower(slashRel)
		if strings.Contains(lowerRel, "/metadata/") || strings.Contains(lowerRel, "/thumbnails/") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() == 0 {
			return nil
		}
		parts := strings.Split(slashRel, "/")
		sec := "root"
		if len(parts) > 1 {
			sec = normalizeSectionLabel(parts[0])
		}
		secSet[sec] = true

		stem := strings.TrimSuffix(name, filepath.Ext(name))
		meta := captions[stem]
		if meta.caption == "" && meta.shortcode == "" {
			// Match carousel folder <date>_<postID>/01.jpg or <date>_<mediaID>.ext
			if len(parts) >= 3 && strings.Contains(lowerRel, "/carousels/") {
				folder := parts[len(parts)-2]
				if idx := strings.LastIndex(folder, "_"); idx >= 0 && idx+1 < len(folder) {
					meta = captions[folder[idx+1:]]
				}
			} else {
				if idx := strings.LastIndex(stem, "_"); idx >= 0 && idx+1 < len(stem) {
					meta = captions[stem[idx+1:]]
				}
			}
		}
		taken := meta.taken
		if taken == "" {
			taken = inferDateFromName(slashRel)
		}

		data.Items = append(data.Items, Item{
			RelPath:   slashRel,
			Section:   sec,
			Name:      name,
			IsVideo:   layout.IsVideoFile(name),
			Size:      info.Size(),
			TakenAt:   taken,
			Caption:   meta.caption,
			Shortcode: meta.shortcode,
		})
		data.TotalBytes += info.Size()
		return nil
	})
	if err != nil {
		return data, err
	}

	sort.SliceStable(data.Items, func(i, j int) bool {
		if data.Items[i].TakenAt != data.Items[j].TakenAt {
			return data.Items[i].TakenAt > data.Items[j].TakenAt
		}
		return data.Items[i].RelPath > data.Items[j].RelPath
	})

	for s := range secSet {
		data.Sections = append(data.Sections, s)
	}
	sort.Strings(data.Sections)
	return data, nil
}

// GenerateStatic writes a self-contained offline gallery.html inside archiveDir.
func GenerateStatic(archiveDir string) (string, error) {
	data, err := ScanArchive(archiveDir)
	if err != nil {
		return "", err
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
  input[type=search]{background:var(--surface);border:1px solid var(--border);color:var(--text);border-radius:10px;padding:8px 12px;font-size:13px;min-width:220px;outline:none}
  input[type=search]:focus{border-color:var(--accent)}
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
        <button class="btn" id="closeBtn">Esc</button>
      </div>
    </div>
  </div>
</div>
<script>
const DATA = {{.JSON}};
let activeSec = 'all';
let activeType = 'all';
let query = '';
let filtered = [];
let idx = -1;
const fmtBytes = b => b < 1024 ? b+' B' : b < 1048576 ? (b/1024).toFixed(1)+' KB' : b < 1073741824 ? (b/1048576).toFixed(1)+' MB' : (b/1073741824).toFixed(2)+' GB';
document.getElementById('title').textContent = '@' + DATA.title;
document.getElementById('meta').textContent = DATA.items.length + ' items · ' + fmtBytes(DATA.total_bytes) + ' · Offline Gallery · ' + DATA.generated_at;
const tabs = document.getElementById('tabs');
['all', ...DATA.sections].forEach(s => {
  const b = document.createElement('button');
  b.className = 'tab' + (s === 'all' ? ' active' : '');
  const cnt = s === 'all' ? DATA.items.length : DATA.items.filter(x => x.section === s).length;
  b.textContent = s + ' (' + cnt + ')';
  b.onclick = () => { activeSec = s; tabs.querySelectorAll('.tab').forEach(t => t.classList.remove('active')); b.classList.add('active'); render(); };
  tabs.appendChild(b);
});
document.querySelectorAll('#typeFilter .tab').forEach(b => {
  b.onclick = () => { activeType = b.dataset.type; document.querySelectorAll('#typeFilter .tab').forEach(t => t.classList.remove('active')); b.classList.add('active'); render(); };
});
document.getElementById('q').addEventListener('input', e => { query = e.target.value.trim().toLowerCase(); render(); });
function encodePath(p){ return p.split('/').map(encodeURIComponent).join('/'); }
function render(){
  filtered = DATA.items.filter(x => (activeSec === 'all' || x.section === activeSec) && (activeType === 'all' || (activeType === 'videos' ? x.is_video : !x.is_video)) && (!query || (x.caption||'').toLowerCase().includes(query) || x.name.toLowerCase().includes(query) || (x.taken_at||'').includes(query) || (x.shortcode||'').toLowerCase().includes(query)));
  const grid = document.getElementById('grid');
  grid.innerHTML = '';
  document.getElementById('empty').hidden = filtered.length > 0;
  filtered.forEach((it, i) => {
    const c = document.createElement('div');
    c.className = 'card';
    c.onclick = () => openLB(i);
    if (it.is_video) {
      const v = document.createElement('video'); v.src = encodePath(it.path); v.muted = true; v.preload = 'metadata'; c.appendChild(v);
      const b = document.createElement('span'); b.className = 'badge'; b.textContent = 'VIDEO'; c.appendChild(b);
    } else {
      const img = document.createElement('img'); img.src = encodePath(it.path); img.loading = 'lazy'; img.alt = it.name; c.appendChild(img);
    }
    const tag = document.createElement('span'); tag.className = 'sec-tag'; tag.textContent = it.section; c.appendChild(tag);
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
  const s1 = document.createElement('strong'); s1.textContent = it.section.toUpperCase() + '  (' + (i+1) + ' / ' + filtered.length + ')';
  const s2 = document.createElement('span'); s2.textContent = (it.taken_at || 'Unknown date') + ' · ' + fmtBytes(it.size);
  const s3 = document.createElement('span'); s3.textContent = it.name + (it.shortcode ? ' · ' + it.shortcode : '');
  meta.append(s1, s2, s3);
  const dl = document.getElementById('dlBtn'); dl.href = src; dl.download = it.name;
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
