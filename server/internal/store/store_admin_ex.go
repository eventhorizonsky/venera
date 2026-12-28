package store

import (
	"strings"
	"time"
)

// ListLibraryEx 是管理端漫画库查询：支持来源、关键字、排序与分页。
func (s *Store) ListLibraryEx(source, q, sort string, limit, offset int) ([]LibraryItem, int, error) {
	if limit <= 0 || limit > 500 {
		limit = 48
	}
	var conds []string
	var args []any
	if source != "" {
		conds = append(conds, "cc.source = ?")
		args = append(args, source)
	}
	if q = strings.TrimSpace(q); q != "" {
		like := "%" + escapeLike(q) + "%"
		conds = append(conds, `(cc.comic_id LIKE ? ESCAPE '\' OR COALESCE(c.title,'') LIKE ? ESCAPE '\' OR cc.source LIKE ? ESCAPE '\')`)
		args = append(args, like, like, like)
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}
	from := ` FROM cached_chapters cc LEFT JOIN comics c ON c.source = cc.source AND c.comic_id = cc.comic_id` + where
	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM (SELECT 1`+from+` GROUP BY cc.source, cc.comic_id)`, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	order := "MAX(cc.created_at) DESC"
	switch sort {
	case "title":
		order = "COALESCE(c.title, MAX(cc.chapter_title), cc.comic_id) COLLATE NOCASE ASC"
	case "size":
		order = "SUM(cc.bytes) DESC"
	case "pages":
		order = "SUM(cc.page_count) DESC"
	case "chapters":
		order = "COUNT(DISTINCT cc.chapter_id) DESC"
	case "oldest":
		order = "MAX(cc.created_at) ASC"
	}
	query := `SELECT cc.source, cc.comic_id, COALESCE(c.title,''), COUNT(DISTINCT cc.chapter_id),
		COALESCE(SUM(cc.page_count),0), COALESCE(SUM(cc.bytes),0), COALESCE(MAX(cc.created_at),0),
		COALESCE(MAX(cc.chapter_title),''), COALESCE(MAX(cc.dir),'')` + from +
		` GROUP BY cc.source, cc.comic_id ORDER BY ` + order + ` LIMIT ? OFFSET ?`
	rows, err := s.db.Query(query, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []LibraryItem{}
	for rows.Next() {
		var it LibraryItem
		var created int64
		var chapterTitle, dir string
		if err := rows.Scan(&it.Source, &it.ComicID, &it.Title, &it.Chapters, &it.Pages,
			&it.Bytes, &created, &chapterTitle, &dir); err != nil {
			return nil, 0, err
		}
		it.UpdatedAt = time.UnixMilli(created).Format(time.RFC3339)
		if it.Title == "" {
			it.Title = chapterTitle
		}
		if it.Title == "" {
			it.Title = it.ComicID
		}
		it.Cover = comicDirOf(dir)
		out = append(out, it)
	}
	return out, total, rows.Err()
}

// SourceJobStats 汇总某源的任务与缓存规模（管理端数据源页）。
type SourceJobStats struct {
	Source         string `json:"source"`
	JobsTotal      int    `json:"jobsTotal"`
	JobsRunning    int    `json:"jobsRunning"`
	JobsPending    int    `json:"jobsPending"`
	JobsFailed     int    `json:"jobsFailed"`
	JobsDone       int    `json:"jobsDone"`
	ComicsCached   int    `json:"comicsCached"`
	ChaptersCached int    `json:"chaptersCached"`
	BytesCached    int64  `json:"bytesCached"`
	CookieCount    int    `json:"cookieCount"`
	HasData        bool   `json:"hasData"`
	LastActivity   string `json:"lastActivity,omitempty"`
}

// SourceStatsEx 返回所有出现过的源的统计（脚本、任务、缓存、登录态）。
func (s *Store) SourceStatsEx() (map[string]*SourceJobStats, error) {
	out := map[string]*SourceJobStats{}
	get := func(src string) *SourceJobStats {
		if st, ok := out[src]; ok {
			return st
		}
		st := &SourceJobStats{Source: src}
		out[src] = st
		return st
	}
	// 任务
	rows, err := s.db.Query(`SELECT source, COUNT(*),
		SUM(CASE WHEN status='running' THEN 1 ELSE 0 END),
		SUM(CASE WHEN status='pending' THEN 1 ELSE 0 END),
		SUM(CASE WHEN status='failed' THEN 1 ELSE 0 END),
		SUM(CASE WHEN status='done' THEN 1 ELSE 0 END),
		COALESCE(MAX(updated_at),0)
		FROM jobs GROUP BY source`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var src string
		var total, running, pending, failed, done int
		var last int64
		if err := rows.Scan(&src, &total, &running, &pending, &failed, &done, &last); err != nil {
			rows.Close()
			return nil, err
		}
		st := get(src)
		st.JobsTotal, st.JobsRunning, st.JobsPending, st.JobsFailed, st.JobsDone = total, running, pending, failed, done
		if last > 0 {
			st.LastActivity = time.UnixMilli(last).Format(time.RFC3339)
		}
	}
	rows.Close()
	// 缓存
	rows, err = s.db.Query(`SELECT source, COUNT(DISTINCT comic_id), COUNT(*), COALESCE(SUM(bytes),0),
		COALESCE(MAX(created_at),0) FROM cached_chapters GROUP BY source`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var src string
		var comics, chapters int
		var bytes, last int64
		if err := rows.Scan(&src, &comics, &chapters, &bytes, &last); err != nil {
			rows.Close()
			return nil, err
		}
		st := get(src)
		st.ComicsCached, st.ChaptersCached, st.BytesCached = comics, chapters, bytes
		if last > 0 {
			t := time.UnixMilli(last).Format(time.RFC3339)
			if st.LastActivity == "" || t > st.LastActivity {
				st.LastActivity = t
			}
		}
	}
	rows.Close()
	// Cookie 数量
	rows, err = s.db.Query(`SELECT source_key, COUNT(*) FROM source_cookies GROUP BY source_key`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var src string
		var n int
		if err := rows.Scan(&src, &n); err == nil {
			get(src).CookieCount = n
		}
	}
	rows.Close()
	// 源数据是否存在
	rows, err = s.db.Query(`SELECT source_key FROM source_data`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var src string
		if err := rows.Scan(&src); err == nil {
			get(src).HasData = true
		}
	}
	rows.Close()
	return out, nil
}

// ClientInfo 是同步设备及其操作数。
type ClientInfo struct {
	ClientID   string `json:"clientId"`
	DeviceName string `json:"deviceName"`
	LastSeenAt string `json:"lastSeenAt"`
	LastOpID   int64  `json:"lastOpId"`
	OpsCount   int    `json:"opsCount"`
}

func (s *Store) ListClientsEx() ([]ClientInfo, error) {
	rows, err := s.db.Query(`SELECT c.client_id, COALESCE(c.device_name,''), COALESCE(c.last_seen_at,0),
		COALESCE(c.last_op_id,0), (SELECT COUNT(*) FROM ops o WHERE o.client_id = c.client_id)
		FROM clients c ORDER BY c.last_seen_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ClientInfo{}
	for rows.Next() {
		var c ClientInfo
		var seen int64
		if err := rows.Scan(&c.ClientID, &c.DeviceName, &seen, &c.LastOpID, &c.OpsCount); err != nil {
			return nil, err
		}
		if seen > 0 {
			c.LastSeenAt = time.UnixMilli(seen).Format(time.RFC3339)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) DeleteClient(clientID string) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM ops WHERE client_id = ?`, clientID); err != nil {
		return false, err
	}
	res, err := tx.Exec(`DELETE FROM clients WHERE client_id = ?`, clientID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, tx.Commit()
}
