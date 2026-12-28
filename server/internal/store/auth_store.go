package store

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// ---------- 账号 ----------

// User 是管理面板的登录账号。PasswordHash 永不序列化到 API。
type User struct {
	ID           int64      `json:"id"`
	Username     string     `json:"username"`
	PasswordHash string     `json:"-"`
	Role         string     `json:"role"` // admin | viewer
	Disabled     bool       `json:"disabled"`
	CreatedAt    time.Time  `json:"createdAt"`
	UpdatedAt    time.Time  `json:"updatedAt"`
	LastLoginAt  *time.Time `json:"lastLoginAt,omitempty"`
}

func (s *Store) CountUsers() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

func (s *Store) CreateUser(username, passwordHash, role string) (*User, error) {
	username = strings.TrimSpace(username)
	if role == "" {
		role = "admin"
	}
	now := time.Now()
	res, err := s.db.Exec(
		`INSERT INTO users(username, password_hash, role, disabled, created_at, updated_at)
		 VALUES (?, ?, ?, 0, ?, ?)`,
		username, passwordHash, role, now.UnixMilli(), now.UnixMilli())
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.GetUserByID(id)
}

func (s *Store) scanUser(sc interface{ Scan(...any) error }) (*User, error) {
	var u User
	var created, updated, last sql.NullInt64
	var disabled int
	if err := sc.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Role, &disabled,
		&created, &updated, &last); err != nil {
		return nil, err
	}
	u.Disabled = disabled != 0
	u.CreatedAt = time.UnixMilli(created.Int64)
	u.UpdatedAt = time.UnixMilli(updated.Int64)
	if last.Valid && last.Int64 > 0 {
		t := time.UnixMilli(last.Int64)
		u.LastLoginAt = &t
	}
	return &u, nil
}

const userColumns = `id, username, password_hash, role, disabled, created_at, updated_at, last_login_at`

func (s *Store) GetUserByID(id int64) (*User, error) {
	u, err := s.scanUser(s.db.QueryRow(`SELECT `+userColumns+` FROM users WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return u, err
}

// GetUserByUsername 大小写不敏感查找（username 列声明为 COLLATE NOCASE）。
func (s *Store) GetUserByUsername(username string) (*User, error) {
	u, err := s.scanUser(s.db.QueryRow(
		`SELECT `+userColumns+` FROM users WHERE username = ? COLLATE NOCASE`,
		strings.TrimSpace(username)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return u, err
}

func (s *Store) ListUsers() ([]User, error) {
	rows, err := s.db.Query(`SELECT ` + userColumns + ` FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		u, err := s.scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

func (s *Store) SetUserPassword(id int64, hash string) error {
	_, err := s.db.Exec(`UPDATE users SET password_hash = ?, updated_at = ? WHERE id = ?`,
		hash, time.Now().UnixMilli(), id)
	return err
}

func (s *Store) SetUserDisabled(id int64, disabled bool) error {
	v := 0
	if disabled {
		v = 1
	}
	_, err := s.db.Exec(`UPDATE users SET disabled = ?, updated_at = ? WHERE id = ?`,
		v, time.Now().UnixMilli(), id)
	return err
}

func (s *Store) SetUserRole(id int64, role string) error {
	_, err := s.db.Exec(`UPDATE users SET role = ?, updated_at = ? WHERE id = ?`,
		role, time.Now().UnixMilli(), id)
	return err
}

func (s *Store) TouchUserLogin(id int64) error {
	_, err := s.db.Exec(`UPDATE users SET last_login_at = ?, updated_at = ? WHERE id = ?`,
		time.Now().UnixMilli(), time.Now().UnixMilli(), id)
	return err
}

// DeleteUser 删除账号并级联清理其会话。调用方需保证不删除最后一个管理员。
func (s *Store) DeleteUser(id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM users WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) CountEnabledAdmins() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM users WHERE role = 'admin' AND disabled = 0`).Scan(&n)
	return n, err
}

// ---------- 会话 ----------

// Session 是持久化的登录会话。TokenHash 是 Cookie 中令牌的 SHA-256，永不外泄。
type Session struct {
	ID         string    `json:"id"`
	UserID     int64     `json:"userId"`
	Username   string    `json:"username,omitempty"`
	Role       string    `json:"role,omitempty"`
	TokenHash  string    `json:"-"`
	CSRFToken  string    `json:"-"`
	TTLSeconds int64     `json:"-"`
	CreatedAt  time.Time `json:"createdAt"`
	LastSeenAt time.Time `json:"lastSeenAt"`
	ExpiresAt  time.Time `json:"expiresAt"`
	UserAgent  string    `json:"userAgent,omitempty"`
	IP         string    `json:"ip,omitempty"`
}

func (s *Store) CreateSession(sess *Session) error {
	_, err := s.db.Exec(
		`INSERT INTO sessions(id, user_id, token_hash, csrf_token, ttl_seconds, created_at, last_seen_at, expires_at, user_agent, ip)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sess.ID, sess.UserID, sess.TokenHash, sess.CSRFToken, sess.TTLSeconds,
		sess.CreatedAt.UnixMilli(), sess.LastSeenAt.UnixMilli(), sess.ExpiresAt.UnixMilli(),
		sess.UserAgent, sess.IP)
	return err
}

// GetSessionWithUser 按令牌哈希查找会话并附带用户信息。过期/禁用返回 nil。
func (s *Store) GetSessionWithUser(tokenHash string) (*Session, *User, error) {
	var sess Session
	var created, seen, expires, ttl int64
	var u User
	var disabled int
	var last sql.NullInt64
	var ucreated, uupdated int64
	err := s.db.QueryRow(
		`SELECT s.id, s.user_id, s.token_hash, s.csrf_token, s.ttl_seconds, s.created_at, s.last_seen_at, s.expires_at,
		        COALESCE(s.user_agent,''), COALESCE(s.ip,''),
		        u.username, u.password_hash, u.role, u.disabled, u.created_at, u.updated_at, u.last_login_at
		 FROM sessions s JOIN users u ON u.id = s.user_id
		 WHERE s.token_hash = ?`, tokenHash).
		Scan(&sess.ID, &sess.UserID, &sess.TokenHash, &sess.CSRFToken, &ttl, &created, &seen, &expires,
			&sess.UserAgent, &sess.IP,
			&u.Username, &u.PasswordHash, &u.Role, &disabled, &ucreated, &uupdated, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	sess.TTLSeconds = ttl
	sess.CreatedAt = time.UnixMilli(created)
	sess.LastSeenAt = time.UnixMilli(seen)
	sess.ExpiresAt = time.UnixMilli(expires)
	sess.Username = u.Username
	sess.Role = u.Role
	u.ID = sess.UserID
	u.Disabled = disabled != 0
	u.CreatedAt = time.UnixMilli(ucreated)
	u.UpdatedAt = time.UnixMilli(uupdated)
	if last.Valid && last.Int64 > 0 {
		t := time.UnixMilli(last.Int64)
		u.LastLoginAt = &t
	}
	if u.Disabled || time.Now().After(sess.ExpiresAt) {
		return nil, nil, nil
	}
	return &sess, &u, nil
}

// TouchSession 滑动续期并记录最近活跃时间。
func (s *Store) TouchSession(id string, seen, expires time.Time) error {
	_, err := s.db.Exec(`UPDATE sessions SET last_seen_at = ?, expires_at = ? WHERE id = ?`,
		seen.UnixMilli(), expires.UnixMilli(), id)
	return err
}

func (s *Store) DeleteSession(id string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE id = ?`, id)
	return err
}

func (s *Store) DeleteSessionByTokenHash(tokenHash string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}

// DeleteUserSessions 删除某用户的所有会话，可排除当前会话。
func (s *Store) DeleteUserSessions(userID int64, exceptID string) error {
	if exceptID != "" {
		_, err := s.db.Exec(`DELETE FROM sessions WHERE user_id = ? AND id <> ?`, userID, exceptID)
		return err
	}
	_, err := s.db.Exec(`DELETE FROM sessions WHERE user_id = ?`, userID)
	return err
}

func (s *Store) DeleteExpiredSessions(now time.Time) (int64, error) {
	res, err := s.db.Exec(`DELETE FROM sessions WHERE expires_at < ?`, now.UnixMilli())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ListSessions 返回所有未过期会话（不含令牌哈希与 CSRF）。
func (s *Store) ListSessions() ([]Session, error) {
	rows, err := s.db.Query(
		`SELECT s.id, s.user_id, s.ttl_seconds, s.created_at, s.last_seen_at, s.expires_at,
		        COALESCE(s.user_agent,''), COALESCE(s.ip,''), u.username, u.role
		 FROM sessions s JOIN users u ON u.id = s.user_id
		 WHERE s.expires_at > ? ORDER BY s.last_seen_at DESC`, time.Now().UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Session{}
	for rows.Next() {
		var sess Session
		var ttl, created, seen, expires int64
		if err := rows.Scan(&sess.ID, &sess.UserID, &ttl, &created, &seen, &expires,
			&sess.UserAgent, &sess.IP, &sess.Username, &sess.Role); err != nil {
			return nil, err
		}
		sess.TTLSeconds = ttl
		sess.CreatedAt = time.UnixMilli(created)
		sess.LastSeenAt = time.UnixMilli(seen)
		sess.ExpiresAt = time.UnixMilli(expires)
		out = append(out, sess)
	}
	return out, rows.Err()
}

// ---------- 审计日志 ----------

type AuditEntry struct {
	ID       int64     `json:"id"`
	At       time.Time `json:"at"`
	UserID   int64     `json:"userId,omitempty"`
	Username string    `json:"username,omitempty"`
	IP       string    `json:"ip,omitempty"`
	Action   string    `json:"action"`
	Target   string    `json:"target,omitempty"`
	Detail   string    `json:"detail,omitempty"`
	Status   string    `json:"status"` // ok | fail
}

func (s *Store) AppendAudit(e AuditEntry) {
	status := e.Status
	if status == "" {
		status = "ok"
	}
	_, _ = s.db.Exec(
		`INSERT INTO audit_log(at, user_id, username, ip, action, target, detail, status)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		time.Now().UnixMilli(), e.UserID, e.Username, e.IP, e.Action, e.Target, e.Detail, status)
	// 审计表保留最近 5000 条，防止无限增长
	_, _ = s.db.Exec(`DELETE FROM audit_log WHERE id <= (SELECT MAX(id) FROM audit_log) - 5000`)
}

func (s *Store) ListAudit(limit, offset int, action, username string) ([]AuditEntry, int, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	where := ""
	var args []any
	var conds []string
	if action != "" {
		conds = append(conds, "action = ?")
		args = append(args, action)
	}
	if username != "" {
		conds = append(conds, "username = ? COLLATE NOCASE")
		args = append(args, username)
	}
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}
	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM audit_log`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.Query(`SELECT id, at, user_id, COALESCE(username,''), COALESCE(ip,''), action,
		COALESCE(target,''), COALESCE(detail,''), status FROM audit_log`+where+` ORDER BY id DESC LIMIT ? OFFSET ?`,
		append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		var at int64
		if err := rows.Scan(&e.ID, &at, &e.UserID, &e.Username, &e.IP, &e.Action,
			&e.Target, &e.Detail, &e.Status); err != nil {
			return nil, 0, err
		}
		e.At = time.UnixMilli(at)
		out = append(out, e)
	}
	return out, total, rows.Err()
}
