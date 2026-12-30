package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when a server or egg does not exist.
var ErrNotFound = errors.New("not found")

// ErrUserExists is returned when attempting to create a second admin user.
var ErrUserExists = errors.New("admin account already exists")

// Server describes a managed game server stored in SQLite.
type Server struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Egg       string            `json:"egg"`
	Image     string            `json:"image"`
	Dir       string            `json:"dir"`
	MemoryMB  int               `json:"memory_mb"`
	Ports     []int             `json:"ports"`
	Vars      map[string]string `json:"vars"`
	Startup   string            `json:"startup"`
	StopCmd   string            `json:"stop_cmd"`
	AutoStart bool              `json:"auto_start,omitempty"`
	State     string            `json:"state"` // not_installed | installing | installed | install_failed
	CreatedAt time.Time         `json:"created_at"`
}

// RawEgg holds an egg's ID and raw JSON payload stored in SQLite.
type RawEgg struct {
	ID  string
	Raw []byte
}

// Store persists servers, eggs, and install logs in a single SQLite database file.
type Store struct {
	db *sql.DB
}

// New opens (or creates) the SQLite database at dbPath and initializes tables.
func New(dbPath string) (*Store, error) {
	dbPath = filepath.Clean(dbPath)
	if dir := filepath.Dir(dbPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)

	pragmas := []string{
		`PRAGMA journal_mode=DELETE;`,
		`PRAGMA busy_timeout=5000;`,
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("sqlite pragma %q: %w", p, err)
		}
	}

	schema := `
CREATE TABLE IF NOT EXISTS servers (
	id TEXT PRIMARY KEY,
	data TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS eggs (
	id TEXT PRIMARY KEY,
	raw TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS install_logs (
	server_id TEXT PRIMARY KEY,
	content TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS users (
	username TEXT PRIMARY KEY,
	password_hash TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS sessions (
	token_hash TEXT PRIMARY KEY,
	username TEXT NOT NULL,
	expires_at INTEGER NOT NULL
);`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init schema: %w", err)
	}
	return &Store{db: db}, nil
}

// Close closes the underlying SQLite database.
func (s *Store) Close() error {
	return s.db.Close()
}

// --- Servers ---

// List returns all saved servers sorted by ID.
func (s *Store) List() ([]Server, error) {
	rows, err := s.db.Query(`SELECT data FROM servers ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	servers := make([]Server, 0)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var srv Server
		if err := json.Unmarshal([]byte(raw), &srv); err != nil {
			return nil, fmt.Errorf("parse server manifest: %w", err)
		}
		servers = append(servers, srv)
	}
	return servers, rows.Err()
}

// Get loads a single server by ID.
func (s *Store) Get(id string) (Server, error) {
	var raw string
	err := s.db.QueryRow(`SELECT data FROM servers WHERE id = ?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return Server{}, ErrNotFound
	}
	if err != nil {
		return Server{}, err
	}
	var srv Server
	if err := json.Unmarshal([]byte(raw), &srv); err != nil {
		return Server{}, fmt.Errorf("parse server %q: %w", id, err)
	}
	return srv, nil
}

// Save inserts or updates a server manifest.
func (s *Store) Save(srv Server) error {
	data, err := json.Marshal(srv)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT INTO servers (id, data) VALUES (?, ?) ON CONFLICT(id) DO UPDATE SET data = excluded.data`,
		srv.ID, string(data),
	)
	return err
}

// Delete removes a server and its install log from the database.
func (s *Store) Delete(id string) error {
	res, err := s.db.Exec(`DELETE FROM servers WHERE id = ?`, id)
	if err != nil {
		return err
	}
	_, _ = s.db.Exec(`DELETE FROM install_logs WHERE server_id = ?`, id)
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Eggs ---

// ListEggs returns all stored eggs sorted by ID.
func (s *Store) ListEggs() ([]RawEgg, error) {
	rows, err := s.db.Query(`SELECT id, raw FROM eggs ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]RawEgg, 0)
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		out = append(out, RawEgg{ID: id, Raw: []byte(raw)})
	}
	return out, rows.Err()
}

// GetEgg returns the raw JSON for a single egg by ID.
func (s *Store) GetEgg(id string) ([]byte, error) {
	var raw string
	err := s.db.QueryRow(`SELECT raw FROM eggs WHERE id = ?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return []byte(raw), nil
}

// SaveEgg inserts or replaces an egg JSON by ID.
func (s *Store) SaveEgg(id string, raw []byte) error {
	_, err := s.db.Exec(
		`INSERT INTO eggs (id, raw) VALUES (?, ?) ON CONFLICT(id) DO UPDATE SET raw = excluded.raw`,
		id, string(raw),
	)
	return err
}

// DeleteEgg removes an egg by ID.
func (s *Store) DeleteEgg(id string) error {
	res, err := s.db.Exec(`DELETE FROM eggs WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Install Logs ---

// ResetInstallLog clears (or creates) a server's install log entry.
func (s *Store) ResetInstallLog(serverID string) error {
	_, err := s.db.Exec(
		`INSERT INTO install_logs (server_id, content) VALUES (?, '') ON CONFLICT(server_id) DO UPDATE SET content = ''`,
		serverID,
	)
	return err
}

// AppendInstallLog appends text to a server's install log.
func (s *Store) AppendInstallLog(serverID, text string) error {
	_, err := s.db.Exec(
		`INSERT INTO install_logs (server_id, content) VALUES (?, ?) ON CONFLICT(server_id) DO UPDATE SET content = content || excluded.content`,
		serverID, text,
	)
	return err
}

// GetInstallLog returns a server's stored install log (empty string if none).
func (s *Store) GetInstallLog(serverID string) (string, error) {
	var content string
	err := s.db.QueryRow(`SELECT content FROM install_logs WHERE server_id = ?`, serverID).Scan(&content)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return content, err
}

type installLogWriter struct {
	st       *Store
	serverID string
}

func (w *installLogWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := w.st.AppendInstallLog(w.serverID, string(p)); err != nil {
		return 0, err
	}
	return len(p), nil
}

// NewInstallLogWriter returns an io.Writer that streams install output directly into SQLite.
func (s *Store) NewInstallLogWriter(serverID string) io.Writer {
	return &installLogWriter{st: s, serverID: serverID}
}

// --- Auth (Users & Sessions) ---

// HasUser reports whether an admin user has been created.
func (s *Store) HasUser() (bool, error) {
	var count int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&count)
	return count > 0, err
}

// CreateFirstUser atomically inserts the initial admin user if no user exists yet.
func (s *Store) CreateFirstUser(username, passwordHash string) error {
	res, err := s.db.Exec(
		`INSERT INTO users (username, password_hash) SELECT ?, ? WHERE NOT EXISTS (SELECT 1 FROM users)`,
		username, passwordHash,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrUserExists
	}
	return nil
}

// GetUserHash returns the stored password hash for username, or ErrNotFound.
func (s *Store) GetUserHash(username string) (string, error) {
	var hash string
	err := s.db.QueryRow(`SELECT password_hash FROM users WHERE username = ?`, username).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return hash, err
}

// CreateSession stores a hashed session token with an expiration timestamp.
func (s *Store) CreateSession(tokenHash, username string, expiresAt time.Time) error {
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, time.Now().Unix())
	_, err := s.db.Exec(
		`INSERT INTO sessions (token_hash, username, expires_at) VALUES (?, ?, ?)`,
		tokenHash, username, expiresAt.Unix(),
	)
	return err
}

// ValidSession reports whether tokenHash matches a non-expired session.
func (s *Store) ValidSession(tokenHash string) (bool, error) {
	var expiresAt int64
	err := s.db.QueryRow(`SELECT expires_at FROM sessions WHERE token_hash = ?`, tokenHash).Scan(&expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if time.Now().Unix() >= expiresAt {
		_, _ = s.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
		return false, nil
	}
	return true, nil
}

// DeleteSession removes a session token.
func (s *Store) DeleteSession(tokenHash string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}

// ResetAuth clears all users and sessions so first-run setup can be repeated.
func (s *Store) ResetAuth() error {
	if _, err := s.db.Exec(`DELETE FROM sessions`); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM users`)
	return err
}
