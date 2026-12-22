package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS archive (
	entry TEXT PRIMARY KEY
);
CREATE TABLE IF NOT EXISTS media_items (
	entry TEXT PRIMARY KEY,
	section TEXT NOT NULL,
	post_id TEXT NOT NULL,
	media_id TEXT NOT NULL,
	shortcode TEXT DEFAULT '',
	rel_path TEXT DEFAULT '',
	sha256 TEXT DEFAULT '',
	size_bytes INTEGER NOT NULL DEFAULT 0,
	media_type TEXT DEFAULT '',
	taken_at INTEGER NOT NULL DEFAULT 0,
	archived_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_media_items_section ON media_items(section);
CREATE INDEX IF NOT EXISTS idx_media_items_post_id ON media_items(post_id);
CREATE TABLE IF NOT EXISTS sync_cursors (
	section TEXT PRIMARY KEY,
	cursor TEXT NOT NULL,
	updated_at INTEGER NOT NULL
);
`

// MediaRecord represents a single archived media item.
type MediaRecord struct {
	Entry      string
	Section    string
	PostID     string
	MediaID    string
	Shortcode  string
	RelPath    string
	SHA256     string
	MediaType  string
	SizeBytes  int64
	TakenAt    int64
	ArchivedAt int64
}

// Store wraps a SQLite archive database.
type Store struct {
	db   *sql.DB
	path string
}

// Open opens (or creates) the SQLite store at dbPath with WAL mode and single-writer safety.
func Open(dbPath string) (*Store, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, errors.New("store: empty db path")
	}
	if dbPath != ":memory:" {
		if dir := filepath.Dir(dbPath); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("store: mkdir %q: %w", dir, err)
			}
		}
	}

	dsn := buildDSN(dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)

	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: init schema: %w", err)
	}

	return &Store{db: db, path: dbPath}, nil
}

func buildDSN(dbPath string) string {
	pragmas := "_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-32000)"
	if dbPath == ":memory:" {
		return "file::memory:?cache=shared&" + pragmas
	}
	return fmt.Sprintf("file:%s?%s", filepath.ToSlash(dbPath), pragmas)
}

// Close closes the underlying SQLite connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// HasEntry reports whether entry exists in the archive table.
func (s *Store) HasEntry(ctx context.Context, entry string) (bool, error) {
	var exists int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM archive WHERE entry = ? LIMIT 1`, entry).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: has entry: %w", err)
	}
	return true, nil
}

// LoadEntrySet loads all archive entry keys into an in-memory set in a single sequential scan,
// avoiding N+1 SQLite round-trips during incremental fast-update runs.
func (s *Store) LoadEntrySet(ctx context.Context) (map[string]struct{}, error) {
	var n int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM archive`).Scan(&n)
	set := make(map[string]struct{}, n)
	rows, err := s.db.QueryContext(ctx, `SELECT entry FROM archive`)
	if err != nil {
		return nil, fmt.Errorf("store: load entry set: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var entry string
		if err := rows.Scan(&entry); err != nil {
			return nil, fmt.Errorf("store: scan entry set: %w", err)
		}
		set[entry] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate entry set: %w", err)
	}
	return set, nil
}

// MarkEntry inserts entry into the archive table if not already present.
func (s *Store) MarkEntry(ctx context.Context, entry string) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO archive (entry) VALUES (?)`, entry)
	if err != nil {
		return fmt.Errorf("store: mark entry: %w", err)
	}
	return nil
}

// RecordMedia inserts a single MediaRecord into both archive and media_items in one transaction.
func (s *Store) RecordMedia(ctx context.Context, rec MediaRecord) error {
	return s.RecordMediaBatch(ctx, []MediaRecord{rec})
}

// RecordMediaBatch inserts multiple MediaRecords into both archive and media_items in a single transaction.
func (s *Store) RecordMediaBatch(ctx context.Context, recs []MediaRecord) error {
	if len(recs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin tx: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	archiveStmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO archive (entry) VALUES (?)`)
	if err != nil {
		return fmt.Errorf("store: prepare archive insert: %w", err)
	}
	defer archiveStmt.Close()

	mediaStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO media_items (
			entry, section, post_id, media_id, shortcode, rel_path, sha256,
			size_bytes, media_type, taken_at, archived_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(entry) DO UPDATE SET
			section = excluded.section,
			post_id = excluded.post_id,
			media_id = excluded.media_id,
			shortcode = excluded.shortcode,
			rel_path = excluded.rel_path,
			sha256 = excluded.sha256,
			size_bytes = excluded.size_bytes,
			media_type = excluded.media_type,
			taken_at = excluded.taken_at,
			archived_at = excluded.archived_at
	`)
	if err != nil {
		return fmt.Errorf("store: prepare media_items insert: %w", err)
	}
	defer mediaStmt.Close()

	now := time.Now().Unix()
	for _, r := range recs {
		archivedAt := r.ArchivedAt
		if archivedAt == 0 {
			archivedAt = now
		}
		if _, err := archiveStmt.ExecContext(ctx, r.Entry); err != nil {
			return fmt.Errorf("store: insert archive %q: %w", r.Entry, err)
		}
		if _, err := mediaStmt.ExecContext(ctx,
			r.Entry, r.Section, r.PostID, r.MediaID, r.Shortcode, r.RelPath, r.SHA256,
			r.SizeBytes, r.MediaType, r.TakenAt, archivedAt,
		); err != nil {
			return fmt.Errorf("store: insert media_items %q: %w", r.Entry, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit batch: %w", err)
	}
	return nil
}

// DeleteEntries removes the given entries from both archive and media_items.
func (s *Store) DeleteEntries(ctx context.Context, entries []string) error {
	if len(entries) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin delete tx: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	delArchive, err := tx.PrepareContext(ctx, `DELETE FROM archive WHERE entry = ?`)
	if err != nil {
		return fmt.Errorf("store: prepare delete archive: %w", err)
	}
	defer delArchive.Close()

	delMedia, err := tx.PrepareContext(ctx, `DELETE FROM media_items WHERE entry = ?`)
	if err != nil {
		return fmt.Errorf("store: prepare delete media_items: %w", err)
	}
	defer delMedia.Close()

	for _, e := range entries {
		if _, err := delArchive.ExecContext(ctx, e); err != nil {
			return fmt.Errorf("store: delete archive %q: %w", e, err)
		}
		if _, err := delMedia.ExecContext(ctx, e); err != nil {
			return fmt.Errorf("store: delete media_items %q: %w", e, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit delete: %w", err)
	}
	return nil
}

// ListEntriesByPrefix returns all archive entries starting with prefix.
func (s *Store) ListEntriesByPrefix(ctx context.Context, prefix string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT entry FROM archive WHERE entry LIKE ? ORDER BY entry ASC`, prefix+"%")
	if err != nil {
		return nil, fmt.Errorf("store: list entries by prefix: %w", err)
	}
	defer rows.Close()

	var out []string
	for rows.Next() {
		var entry string
		if err := rows.Scan(&entry); err != nil {
			return nil, fmt.Errorf("store: scan entry: %w", err)
		}
		out = append(out, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate entries: %w", err)
	}
	return out, nil
}

// ListMediaBySection returns all MediaRecords belonging to section.
func (s *Store) ListMediaBySection(ctx context.Context, section string) ([]MediaRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT entry, section, post_id, media_id, shortcode, rel_path, sha256,
		       size_bytes, media_type, taken_at, archived_at
		FROM media_items
		WHERE section = ?
		ORDER BY taken_at DESC, entry ASC
	`, section)
	if err != nil {
		return nil, fmt.Errorf("store: list media by section: %w", err)
	}
	defer rows.Close()

	var out []MediaRecord
	for rows.Next() {
		var r MediaRecord
		if err := rows.Scan(
			&r.Entry, &r.Section, &r.PostID, &r.MediaID, &r.Shortcode, &r.RelPath, &r.SHA256,
			&r.SizeBytes, &r.MediaType, &r.TakenAt, &r.ArchivedAt,
		); err != nil {
			return nil, fmt.Errorf("store: scan media item: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate media items: %w", err)
	}
	return out, nil
}

// CountMedia returns the total number of rows in media_items.
func (s *Store) CountMedia(ctx context.Context) (int64, error) {
	var count int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM media_items`).Scan(&count); err != nil {
		return 0, fmt.Errorf("store: count media: %w", err)
	}
	return count, nil
}

// GetCursor returns the saved pagination cursor for section, or empty string if none.
func (s *Store) GetCursor(ctx context.Context, section string) (string, error) {
	var cursor string
	err := s.db.QueryRowContext(ctx, `SELECT cursor FROM sync_cursors WHERE section = ?`, section).Scan(&cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("store: get cursor: %w", err)
	}
	return cursor, nil
}

// SetCursor upserts the pagination cursor for section.
func (s *Store) SetCursor(ctx context.Context, section, cursor string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO sync_cursors (section, cursor, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(section) DO UPDATE SET cursor = excluded.cursor, updated_at = excluded.updated_at
	`, section, cursor, time.Now().Unix())
	if err != nil {
		return fmt.Errorf("store: set cursor: %w", err)
	}
	return nil
}

// ClearCursors deletes all saved pagination cursors.
func (s *Store) ClearCursors(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sync_cursors`); err != nil {
		return fmt.Errorf("store: clear cursors: %w", err)
	}
	return nil
}

// ArchiveKey formats the canonical archive entry key.
func ArchiveKey(section, postID, mediaID string, dedupeReels bool) string {
	if dedupeReels {
		return fmt.Sprintf("instagram%s_%s", postID, mediaID)
	}
	return fmt.Sprintf("instagram%s_%s_%s", section, postID, mediaID)
}

// ReconcileSection removes stale archive and media_items entries belonging to section
// that are not present in validEntries.
func (s *Store) ReconcileSection(ctx context.Context, section string, validEntries map[string]bool) (int, error) {
	items, err := s.ListMediaBySection(ctx, section)
	if err != nil {
		return 0, err
	}
	var stale []string
	for _, it := range items {
		if !validEntries[it.Entry] {
			stale = append(stale, it.Entry)
		}
	}
	if len(stale) == 0 {
		return 0, nil
	}
	if err := s.DeleteEntries(ctx, stale); err != nil {
		return 0, err
	}
	return len(stale), nil
}

// ResumeState persists section pagination cursors in a JSON file.
type ResumeState struct {
	Cursors map[string]string `json:"cursors"`
}

// LoadState reads ResumeState from path. Missing files return an empty ResumeState without error.
func LoadState(path string) (ResumeState, error) {
	st := ResumeState{Cursors: make(map[string]string)}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, fmt.Errorf("store: read state %q: %w", path, err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return st, nil
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return ResumeState{Cursors: make(map[string]string)}, fmt.Errorf("store: parse state %q: %w", path, err)
	}
	if st.Cursors == nil {
		st.Cursors = make(map[string]string)
	}
	return st, nil
}

// SaveState atomically writes ResumeState to path via a temp file + rename.
func SaveState(path string, st ResumeState) error {
	if st.Cursors == nil {
		st.Cursors = make(map[string]string)
	}
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("store: mkdir state dir: %w", err)
		}
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("store: marshal state: %w", err)
	}
	tmpFile, err := os.CreateTemp(dir, ".state-*.tmp")
	if err != nil {
		return fmt.Errorf("store: create temp state file: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("store: write temp state: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("store: close temp state: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("store: rename state file: %w", err)
	}
	cleanup = false
	return nil
}

// ClearState removes the state file if it exists.
func ClearState(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("store: clear state %q: %w", path, err)
	}
	return nil
}

// IndexDir keeps per-destination search and update data outside exported media.
func IndexDir(root string) (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "reelvault", "indexes", fmt.Sprintf("%x", sha256.Sum256([]byte(abs)))), nil
}

// IndexPaths includes older archives and imports with sibling databases.
func IndexPaths(root string) ([]string, error) {
	cache, err := IndexDir(root)
	if err != nil {
		return nil, err
	}
	var paths []string
	seen := map[string]bool{}
	for _, dir := range []string{cache, root} {
		entries, err := os.ReadDir(dir)
		if dir == cache && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || seen[name] || !strings.HasSuffix(name, ".reelvault.sqlite3") {
				continue
			}
			if dir == cache {
				if fi, err := os.Stat(filepath.Join(root, strings.TrimSuffix(name, ".reelvault.sqlite3"))); err != nil || !fi.IsDir() {
					continue
				}
			}
			paths = append(paths, filepath.Join(dir, name))
			seen[name] = true
		}
	}
	return paths, nil
}
