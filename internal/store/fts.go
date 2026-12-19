package store

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const ftsSchemaSQL = `
CREATE VIRTUAL TABLE IF NOT EXISTS media_fts USING fts5(
	entry UNINDEXED,
	username,
	section,
	shortcode,
	location,
	taken_at,
	caption,
	transcript,
	rel_path UNINDEXED
);
`

// SearchDoc represents one item indexed into SQLite FTS5.
type SearchDoc struct {
	Entry      string `json:"entry"`
	Username   string `json:"username"`
	Section    string `json:"section"`
	Shortcode  string `json:"shortcode"`
	Location   string `json:"location"`
	TakenAt    string `json:"taken_at"`
	Caption    string `json:"caption"`
	Transcript string `json:"transcript"`
	RelPath    string `json:"rel_path"`
}

// SearchResult is a ranked FTS5 match returned by Store.Search.
type SearchResult struct {
	Entry     string `json:"entry"`
	Username  string `json:"username"`
	Section   string `json:"section"`
	Shortcode string `json:"shortcode"`
	Location  string `json:"location"`
	TakenAt   string `json:"taken_at"`
	Snippet   string `json:"snippet"`
	RelPath   string `json:"rel_path"`
}

// EnsureFTS initializes the SQLite FTS5 virtual table (built into modernc.org/sqlite).
func (s *Store) EnsureFTS(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, ftsSchemaSQL)
	if err != nil {
		return fmt.Errorf("store: init fts5: %w", err)
	}
	return nil
}

// IndexDocs upserts one or more SearchDocs into media_fts inside a single transaction.
func (s *Store) IndexDocs(ctx context.Context, docs []SearchDoc) error {
	if len(docs) == 0 {
		return nil
	}
	if err := s.EnsureFTS(ctx); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	delStmt, err := tx.PrepareContext(ctx, `DELETE FROM media_fts WHERE entry = ?`)
	if err != nil {
		return err
	}
	defer delStmt.Close()

	insStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO media_fts (entry, username, section, shortcode, location, taken_at, caption, transcript, rel_path)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return err
	}
	defer insStmt.Close()

	for _, d := range docs {
		if _, err := delStmt.ExecContext(ctx, d.Entry); err != nil {
			return err
		}
		if _, err := insStmt.ExecContext(ctx,
			d.Entry, d.Username, d.Section, d.Shortcode, d.Location, d.TakenAt, d.Caption, d.Transcript, d.RelPath,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Search executes a full-text FTS5 query across captions, usernames, locations, hashtags, dates, and transcripts.
func (s *Store) Search(ctx context.Context, query string, limit int) ([]SearchResult, error) {
	if err := s.EnsureFTS(ctx); err != nil {
		return nil, err
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT entry, username, section, shortcode, location, taken_at,
		       COALESCE(NULLIF(caption, ''), transcript, ''), rel_path
		FROM media_fts
		WHERE media_fts MATCH ?
		ORDER BY bm25(media_fts)
		LIMIT ?
	`, q, limit)
	if err != nil {
		// Retry safely as a quoted literal phrase if user typed FTS syntax characters.
		quoted := `"` + strings.ReplaceAll(q, `"`, `""`) + `"`
		rows, err = s.db.QueryContext(ctx, `
			SELECT entry, username, section, shortcode, location, taken_at,
			       COALESCE(NULLIF(caption, ''), transcript, ''), rel_path
			FROM media_fts
			WHERE media_fts MATCH ?
			ORDER BY bm25(media_fts)
			LIMIT ?
		`, quoted, limit)
		if err != nil {
			return nil, fmt.Errorf("store: fts search: %w", err)
		}
	}
	defer rows.Close()

	var out []SearchResult
	for rows.Next() {
		var r SearchResult
		var body string
		if err := rows.Scan(&r.Entry, &r.Username, &r.Section, &r.Shortcode, &r.Location, &r.TakenAt, &body, &r.RelPath); err != nil {
			return nil, err
		}
		body = strings.Join(strings.Fields(body), " ")
		if len(body) > 140 {
			body = body[:137] + "..."
		}
		r.Snippet = body
		out = append(out, r)
	}
	return out, rows.Err()
}

// RebuildFTSFromArchive scans an archive folder's metadata JSON sidecars and optional .txt transcripts
// to populate/refresh the media_fts index.
func (s *Store) RebuildFTSFromArchive(ctx context.Context, archiveDir, username string) (int, error) {
	if username == "" {
		username = filepath.Base(archiveDir)
	}
	var docs []SearchDoc
	err := filepath.WalkDir(archiveDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || !strings.HasSuffix(strings.ToLower(d.Name()), ".json") {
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
		id := strings.TrimSuffix(d.Name(), filepath.Ext(d.Name()))
		capText := extractJSONCaption(doc)
		sc, _ := doc["code"].(string)
		if sc == "" {
			sc, _ = doc["shortcode"].(string)
		}
		loc := ""
		if lm, ok := doc["location"].(map[string]any); ok {
			loc, _ = lm["name"].(string)
		}
		taken := ""
		if ts, ok := doc["taken_at"].(float64); ok && ts > 0 {
			if ts > 1_000_000_000_000 {
				ts /= 1_000_000
			}
			taken = time.Unix(int64(ts), 0).UTC().Format("2006-01-02")
		}
		rel, _ := filepath.Rel(archiveDir, path)
		slashRel := filepath.ToSlash(rel)
		sec := "posts"
		if parts := strings.Split(slashRel, "/"); len(parts) > 0 {
			sec = parts[0]
		}
		transcript := ""
		txtSib := strings.TrimSuffix(path, ".json") + ".txt"
		if b, err := os.ReadFile(txtSib); err == nil {
			transcript = strings.TrimSpace(string(b))
		}
		if capText == "" && transcript == "" && sc == "" && loc == "" {
			return nil
		}
		docs = append(docs, SearchDoc{
			Entry:      "fts_" + slashRel + "_" + id,
			Username:   username,
			Section:    sec,
			Shortcode:  sc,
			Location:   loc,
			TakenAt:    taken,
			Caption:    capText,
			Transcript: transcript,
			RelPath:    slashRel,
		})
		return nil
	})
	if err != nil {
		return 0, err
	}
	if err := s.IndexDocs(ctx, docs); err != nil {
		return 0, err
	}
	return len(docs), nil
}

func extractJSONCaption(doc map[string]any) string {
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
