package pond

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	_ "modernc.org/sqlite"
)

// Member is a row in the members table.
type Member struct {
	MemberID      string
	PubKey        []byte
	DisplayName   string
	IsAdmin       bool
	AcceptsDirect bool
	JoinedAt      time.Time
	LastSeen      time.Time
}

// Invite is a row in the invites table. Code is the full invite code
// (nameplate + words) — the pond generates and remembers the words itself;
// the server only ever sees the bare nameplate.
type Invite struct {
	Nameplate string
	Code      string
	CreatedBy string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// Store wraps the pond's SQLite database (pond_settings, members, invites).
// One *Store per process; WAL mode + a busy timeout let the long-running
// `pond serve` process and short-lived commands like `pond invite` share the
// same file safely.
type Store struct {
	db *sql.DB
}

// OpenStore opens (creating if needed) the SQLite database at path and
// ensures its schema exists.
func OpenStore(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("pond.OpenStore: open: %w", err)
	}
	if _, err := db.Exec(`PRAGMA journal_mode=WAL;`); err != nil {
		db.Close() //nolint:errcheck
		return nil, fmt.Errorf("pond.OpenStore: wal: %w", err)
	}
	if _, err := db.Exec(`PRAGMA busy_timeout=5000;`); err != nil {
		db.Close() //nolint:errcheck
		return nil, fmt.Errorf("pond.OpenStore: busy_timeout: %w", err)
	}
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close() //nolint:errcheck
		return nil, err
	}
	return s, nil
}

// Close closes the underlying database connection.
func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS pond_settings (key TEXT PRIMARY KEY, value TEXT)`,
		`CREATE TABLE IF NOT EXISTS members (
			member_id TEXT PRIMARY KEY,
			pubkey BLOB,
			display_name TEXT,
			is_admin INTEGER,
			accepts_direct INTEGER,
			joined_at INTEGER,
			last_seen INTEGER
		)`,
		`CREATE TABLE IF NOT EXISTS invites (
			nameplate TEXT PRIMARY KEY,
			code TEXT,
			created_by TEXT,
			created_at INTEGER,
			expires_at INTEGER,
			used_by TEXT
		)`,
		`CREATE TABLE IF NOT EXISTS files (
			file_id TEXT PRIMARY KEY,
			space TEXT,
			name TEXT,
			size INTEGER,
			xxhash INTEGER,
			uploader_id TEXT,
			created_at INTEGER,
			expires_at INTEGER,
			state TEXT
		)`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("pond.migrate: %w", err)
		}
	}
	return nil
}

func boolStr(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// SaveSettings persists the pond's display name and settings.
func (s *Store) SaveSettings(name string, settings Settings) error {
	kv := map[string]string{
		"name":                 name,
		"shared_enabled":       boolStr(settings.SharedEnabled),
		"mailroom_enabled":     boolStr(settings.MailroomEnabled),
		"members_can_invite":   boolStr(settings.MembersCanInvite),
		"member_to_member":     boolStr(settings.MemberToMember),
		"storage_cap_bytes":    strconv.FormatInt(settings.StorageCapBytes, 10),
		"mailroom_expiry_days": strconv.Itoa(settings.MailroomExpiryDays),
	}
	for k, v := range kv {
		if _, err := s.db.Exec(
			`INSERT INTO pond_settings(key, value) VALUES(?, ?)
			 ON CONFLICT(key) DO UPDATE SET value=excluded.value`, k, v,
		); err != nil {
			return fmt.Errorf("pond.SaveSettings: %s: %w", k, err)
		}
	}
	return nil
}

// LoadSettings reads the pond's display name and settings back.
func (s *Store) LoadSettings() (name string, settings Settings, err error) {
	rows, err := s.db.Query(`SELECT key, value FROM pond_settings`)
	if err != nil {
		return "", Settings{}, fmt.Errorf("pond.LoadSettings: %w", err)
	}
	defer rows.Close()

	m := make(map[string]string)
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return "", Settings{}, fmt.Errorf("pond.LoadSettings: scan: %w", err)
		}
		m[k] = v
	}
	if err := rows.Err(); err != nil {
		return "", Settings{}, fmt.Errorf("pond.LoadSettings: %w", err)
	}

	name = m["name"]
	settings.SharedEnabled = m["shared_enabled"] == "1"
	settings.MailroomEnabled = m["mailroom_enabled"] == "1"
	settings.MembersCanInvite = m["members_can_invite"] == "1"
	settings.MemberToMember = m["member_to_member"] == "1"
	settings.StorageCapBytes, _ = strconv.ParseInt(m["storage_cap_bytes"], 10, 64)
	settings.MailroomExpiryDays, _ = strconv.Atoi(m["mailroom_expiry_days"])
	return name, settings, nil
}

// AddMember inserts a new member row.
func (s *Store) AddMember(m Member) error {
	_, err := s.db.Exec(
		`INSERT INTO members(member_id, pubkey, display_name, is_admin, accepts_direct, joined_at, last_seen)
		 VALUES(?,?,?,?,?,?,?)`,
		m.MemberID, []byte(m.PubKey), m.DisplayName, boolInt(m.IsAdmin), boolInt(m.AcceptsDirect),
		m.JoinedAt.Unix(), m.LastSeen.Unix(),
	)
	if err != nil {
		return fmt.Errorf("pond.AddMember: %w", err)
	}
	return nil
}

// GetMember returns the member with memberID, or (nil, nil) if not found.
func (s *Store) GetMember(memberID string) (*Member, error) {
	row := s.db.QueryRow(
		`SELECT member_id, pubkey, display_name, is_admin, accepts_direct, joined_at, last_seen
		 FROM members WHERE member_id=?`, memberID,
	)
	m, err := scanMember(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("pond.GetMember: %w", err)
	}
	return m, nil
}

// ListMembers returns every member of the pond.
func (s *Store) ListMembers() ([]Member, error) {
	rows, err := s.db.Query(
		`SELECT member_id, pubkey, display_name, is_admin, accepts_direct, joined_at, last_seen FROM members`,
	)
	if err != nil {
		return nil, fmt.Errorf("pond.ListMembers: %w", err)
	}
	defer rows.Close()

	var members []Member
	for rows.Next() {
		m, err := scanMember(rows)
		if err != nil {
			return nil, fmt.Errorf("pond.ListMembers: scan: %w", err)
		}
		members = append(members, *m)
	}
	return members, rows.Err()
}

// DisplayNameTaken reports whether name is already used by a member.
// Display names must be unique within a pond.
func (s *Store) DisplayNameTaken(name string) (bool, error) {
	var count int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM members WHERE display_name=?`, name).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("pond.DisplayNameTaken: %w", err)
	}
	return count > 0, nil
}

// scanner abstracts *sql.Row and *sql.Rows, which share a Scan method but no
// common interface in the standard library.
type scanner interface {
	Scan(dest ...any) error
}

func scanMember(row scanner) (*Member, error) {
	var m Member
	var isAdmin, acceptsDirect int
	var joinedAt, lastSeen int64
	if err := row.Scan(&m.MemberID, &m.PubKey, &m.DisplayName, &isAdmin, &acceptsDirect, &joinedAt, &lastSeen); err != nil {
		return nil, err
	}
	m.IsAdmin = isAdmin != 0
	m.AcceptsDirect = acceptsDirect != 0
	m.JoinedAt = time.Unix(joinedAt, 0)
	m.LastSeen = time.Unix(lastSeen, 0)
	return &m, nil
}

// CreateInvite stores a newly-generated invite. code is the full invite
// code (nameplate + words) — the pond is responsible for remembering the
// words; the signaling server only ever allocated the bare nameplate.
func (s *Store) CreateInvite(nameplate, code, createdBy string, ttl time.Duration) error {
	now := time.Now()
	_, err := s.db.Exec(
		`INSERT INTO invites(nameplate, code, created_by, created_at, expires_at, used_by) VALUES(?,?,?,?,?,NULL)`,
		nameplate, code, createdBy, now.Unix(), now.Add(ttl).Unix(),
	)
	if err != nil {
		return fmt.Errorf("pond.CreateInvite: %w", err)
	}
	return nil
}

// PeekInvite returns the invite for nameplate without consuming it, so the
// caller can use its Code as the SPAKE2 password before the join request
// (which is what actually marks it used) arrives. Fails if the nameplate is
// unknown, expired, or already used.
func (s *Store) PeekInvite(nameplate string) (*Invite, error) {
	var inv Invite
	var createdAt, expiresAt int64
	var usedBy sql.NullString
	err := s.db.QueryRow(
		`SELECT nameplate, code, created_by, created_at, expires_at, used_by FROM invites WHERE nameplate=?`,
		nameplate,
	).Scan(&inv.Nameplate, &inv.Code, &inv.CreatedBy, &createdAt, &expiresAt, &usedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("pond.PeekInvite: no such invite")
	}
	if err != nil {
		return nil, fmt.Errorf("pond.PeekInvite: %w", err)
	}
	if usedBy.Valid && usedBy.String != "" {
		return nil, fmt.Errorf("pond.PeekInvite: invite already used")
	}
	inv.CreatedAt = time.Unix(createdAt, 0)
	inv.ExpiresAt = time.Unix(expiresAt, 0)
	if time.Now().After(inv.ExpiresAt) {
		return nil, fmt.Errorf("pond.PeekInvite: invite expired")
	}
	return &inv, nil
}

// MarkInviteUsed atomically consumes the invite for nameplate on behalf of
// usedBy. Returns an error if it was already used (including by a
// concurrent join that won the race).
func (s *Store) MarkInviteUsed(nameplate, usedBy string) error {
	res, err := s.db.Exec(`UPDATE invites SET used_by=? WHERE nameplate=? AND used_by IS NULL`, usedBy, nameplate)
	if err != nil {
		return fmt.Errorf("pond.MarkInviteUsed: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("pond.MarkInviteUsed: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("pond.MarkInviteUsed: invite not found or already used")
	}
	return nil
}

// File is a row in the files table. Space is "shared" for M3; the
// "inbox:<memberID>" spaces from the mail room are added in M4. State is
// "stored" for M3 — "delivered" (mail room items, deleted after pickup)
// also arrives in M4.
type File struct {
	FileID     string
	Space      string
	Name       string
	Size       int64
	XXHash     uint64
	UploaderID string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	State      string
}

// AddFile inserts a new file row.
func (s *Store) AddFile(f File) error {
	_, err := s.db.Exec(
		`INSERT INTO files(file_id, space, name, size, xxhash, uploader_id, created_at, expires_at, state)
		 VALUES(?,?,?,?,?,?,?,?,?)`,
		f.FileID, f.Space, f.Name, f.Size, int64(f.XXHash), f.UploaderID,
		f.CreatedAt.Unix(), f.ExpiresAt.Unix(), f.State,
	)
	if err != nil {
		return fmt.Errorf("pond.AddFile: %w", err)
	}
	return nil
}

// GetFile returns the file with fileID, or (nil, nil) if not found.
func (s *Store) GetFile(fileID string) (*File, error) {
	row := s.db.QueryRow(
		`SELECT file_id, space, name, size, xxhash, uploader_id, created_at, expires_at, state
		 FROM files WHERE file_id=?`, fileID,
	)
	f, err := scanFile(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("pond.GetFile: %w", err)
	}
	return f, nil
}

// ListFiles returns every file in space, oldest first.
func (s *Store) ListFiles(space string) ([]File, error) {
	rows, err := s.db.Query(
		`SELECT file_id, space, name, size, xxhash, uploader_id, created_at, expires_at, state
		 FROM files WHERE space=? ORDER BY created_at`, space,
	)
	if err != nil {
		return nil, fmt.Errorf("pond.ListFiles: %w", err)
	}
	defer rows.Close()

	var files []File
	for rows.Next() {
		f, err := scanFile(rows)
		if err != nil {
			return nil, fmt.Errorf("pond.ListFiles: scan: %w", err)
		}
		files = append(files, *f)
	}
	return files, rows.Err()
}

// DeleteFile removes the file row for fileID. The caller is responsible for
// removing the underlying blob.
func (s *Store) DeleteFile(fileID string) error {
	if _, err := s.db.Exec(`DELETE FROM files WHERE file_id=?`, fileID); err != nil {
		return fmt.Errorf("pond.DeleteFile: %w", err)
	}
	return nil
}

// TotalStorageUsed returns the sum of all stored files' sizes, across every
// space — the whole pond shares one storage cap.
func (s *Store) TotalStorageUsed() (int64, error) {
	var total int64
	if err := s.db.QueryRow(`SELECT COALESCE(SUM(size), 0) FROM files`).Scan(&total); err != nil {
		return 0, fmt.Errorf("pond.TotalStorageUsed: %w", err)
	}
	return total, nil
}

// CountFiles returns how many files exist in space — used to report a
// member's inbox count on hello.
func (s *Store) CountFiles(space string) (int, error) {
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files WHERE space=?`, space).Scan(&count); err != nil {
		return 0, fmt.Errorf("pond.CountFiles: %w", err)
	}
	return count, nil
}

// ExpiredInboxFiles returns every mail-room file (space LIKE 'inbox:%')
// created before cutoff, for the sweeper to delete.
func (s *Store) ExpiredInboxFiles(cutoff time.Time) ([]File, error) {
	rows, err := s.db.Query(
		`SELECT file_id, space, name, size, xxhash, uploader_id, created_at, expires_at, state
		 FROM files WHERE space LIKE 'inbox:%' AND created_at < ?`, cutoff.Unix(),
	)
	if err != nil {
		return nil, fmt.Errorf("pond.ExpiredInboxFiles: %w", err)
	}
	defer rows.Close()

	var files []File
	for rows.Next() {
		f, err := scanFile(rows)
		if err != nil {
			return nil, fmt.Errorf("pond.ExpiredInboxFiles: scan: %w", err)
		}
		files = append(files, *f)
	}
	return files, rows.Err()
}

func scanFile(row scanner) (*File, error) {
	var f File
	var createdAt, expiresAt int64
	var xxhash int64
	if err := row.Scan(&f.FileID, &f.Space, &f.Name, &f.Size, &xxhash, &f.UploaderID, &createdAt, &expiresAt, &f.State); err != nil {
		return nil, err
	}
	f.XXHash = uint64(xxhash)
	f.CreatedAt = time.Unix(createdAt, 0)
	f.ExpiresAt = time.Unix(expiresAt, 0)
	return &f, nil
}
