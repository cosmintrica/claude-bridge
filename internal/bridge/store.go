// claude-bridge storage: one SQLite file shared by every session's bridge
// process and by the hooks. WAL mode plus a busy timeout keep many writers safe.
// Several versions of the bridge may run at once (a session keeps the version
// it started with), so schema changes are only ever additive. The Node version
// and this one read and write the same file.
package bridge

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

const (
	LiveMS          int64 = 2 * 60_000 // a session is active if it checked in within 2 minutes
	WakeGapMS       int64 = 30_000     // at most one wake-up every 30 s per session
	MaxWakesPerHour       = 30         // a circuit breaker for sessions that keep answering each other
	MaxMessage            = 20_000     // characters
	MaxNote               = 200_000    // characters
	KeepDays        int64 = 30         // old messages, closed sessions and finished handoffs go after this
	StaleClaimDays  int64 = 2          // claims of a session not seen for this long go
	ReopenMS        int64 = 60_000     // a session back this soon after closing (its tools restarted) keeps its claims
	SchemaVersion         = 3
)

// BridgeError is a mistake the session can fix; its text is shown as it is.
type BridgeError struct{ Msg string }

func (e *BridgeError) Error() string { return e.Msg }

func errs(msg string) error { return &BridgeError{Msg: msg} }

func errf(format string, args ...any) error { return &BridgeError{Msg: fmt.Sprintf(format, args...)} }

// IsBridgeError tells a session's own mistake from a failure of the bridge.
func IsBridgeError(err error) bool {
	var b *BridgeError
	return errors.As(err, &b)
}

func BridgeHome(env Env) string {
	if h := env["CLAUDE_BRIDGE_HOME"]; h != "" {
		return h
	}
	return filepath.Join(homeDir(), ".claude-bridge")
}

func DBPath(env Env) string { return filepath.Join(BridgeHome(env), "bridge.db") }

var reNotAlnum = regexp.MustCompile(`[^0-9a-zA-Z]`)

// ShortID is the [id] a session is shown with: the start of its key.
func ShortID(key string) string {
	s := reNotAlnum.ReplaceAllString(strings.TrimPrefix(key, "local_"), "")
	if len(s) > 6 {
		s = s[:6]
	}
	return strings.ToLower(s)
}

// Label is "name [id]".
func Label(s *Session) string {
	name := s.Name
	if name == "" {
		name = "(unnamed)"
	}
	return name + " [" + s.Short + "]"
}

// Stamp is "HH:MM" for today, else "MM-DD HH:MM" (always with withDate).
func Stamp(ms int64, withDate bool, now int64) string {
	d := time.UnixMilli(ms).Local()
	n := time.UnixMilli(now).Local()
	hm := fmt.Sprintf("%02d:%02d", d.Hour(), d.Minute())
	if !withDate && d.Year() == n.Year() && d.YearDay() == n.YearDay() {
		return hm
	}
	return fmt.Sprintf("%02d-%02d %s", int(d.Month()), d.Day(), hm)
}

const schemaV1 = `
CREATE TABLE IF NOT EXISTS sessions (
  key TEXT PRIMARY KEY,
  short TEXT NOT NULL,
  session_id TEXT,
  name TEXT,
  account TEXT,
  entrypoint TEXT,
  cwd TEXT,
  project TEXT,
  pid INTEGER,
  first_seen INTEGER NOT NULL,
  last_seen INTEGER NOT NULL,
  closed_at INTEGER,
  status TEXT,
  status_at INTEGER,
  last_wake_at INTEGER,
  waiter_pid INTEGER
);
CREATE INDEX IF NOT EXISTS sessions_by_session_id ON sessions(session_id);
CREATE TABLE IF NOT EXISTS messages (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  created_at INTEGER NOT NULL,
  from_key TEXT NOT NULL,
  from_label TEXT NOT NULL,
  to_key TEXT,
  to_label TEXT,
  body TEXT NOT NULL,
  reply_to INTEGER,
  wake INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS messages_by_to ON messages(to_key, id);
CREATE TABLE IF NOT EXISTS receipts (
  message_id INTEGER NOT NULL,
  session_key TEXT NOT NULL,
  read_at INTEGER,
  woke_at INTEGER,
  PRIMARY KEY (message_id, session_key)
);
CREATE INDEX IF NOT EXISTS receipts_by_session ON receipts(session_key, read_at);
CREATE TABLE IF NOT EXISTS notes (
  name TEXT PRIMARY KEY COLLATE NOCASE,
  body TEXT NOT NULL,
  version INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  updated_by TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS claims (
  resource TEXT PRIMARY KEY,
  label TEXT NOT NULL,
  kind TEXT NOT NULL,
  owner_key TEXT NOT NULL,
  note TEXT,
  created_at INTEGER NOT NULL,
  expires_at INTEGER
);
`

// v2: how a session reaches the bridge (mcp, terminal or hook), its transcript,
// handoffs between sessions, and a small key/value table for housekeeping.
var v2Columns = [][2]string{{"via", "TEXT"}, {"transcript_path", "TEXT"}}

const schemaV2 = `
CREATE TABLE IF NOT EXISTS handoffs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  created_at INTEGER NOT NULL,
  from_key TEXT NOT NULL,
  from_label TEXT NOT NULL,
  from_account TEXT,
  for_account TEXT,
  title TEXT NOT NULL,
  body TEXT NOT NULL,
  cwd TEXT,
  project TEXT,
  branch TEXT,
  head TEXT,
  transcript_path TEXT,
  resources TEXT NOT NULL DEFAULT '[]',
  status TEXT NOT NULL DEFAULT 'open',
  taken_by TEXT,
  taken_label TEXT,
  taken_at INTEGER
);
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT);
`

// ---- rows ----

type Session struct {
	Key            string `db:"key"`
	Short          string `db:"short"`
	SessionID      string `db:"session_id"`
	Name           string `db:"name"`
	Account        string `db:"account"`
	Entrypoint     string `db:"entrypoint"`
	Cwd            string `db:"cwd"`
	Project        string `db:"project"`
	Pid            int64  `db:"pid"`
	FirstSeen      int64  `db:"first_seen"`
	LastSeen       int64  `db:"last_seen"`
	ClosedAt       int64  `db:"closed_at"` // 0: open
	Status         string `db:"status"`
	StatusAt       int64  `db:"status_at"`
	LastWakeAt     int64  `db:"last_wake_at"`
	WaiterPid      int64  `db:"waiter_pid"`
	Via            string `db:"via"`
	TranscriptPath string `db:"transcript_path"`
	ToldAt         int64  `db:"told_at"`
}

// SessionInput is what a bridge process or hook knows about its session.
type SessionInput struct {
	Key, Short, SessionID, Name, Account, Entrypoint, Cwd, Project string
	Pid                                                            int64
	Via, TranscriptPath                                            string
}

type Message struct {
	ID        int64  `db:"id"`
	CreatedAt int64  `db:"created_at"`
	FromKey   string `db:"from_key"`
	FromLabel string `db:"from_label"`
	ToKey     string `db:"to_key"`
	ToLabel   string `db:"to_label"`
	Body      string `db:"body"`
	ReplyTo   int64  `db:"reply_to"`
	Wake      int64  `db:"wake"`
}

type Note struct {
	Name      string `db:"name"`
	Body      string `db:"body"`
	Version   int64  `db:"version"`
	UpdatedAt int64  `db:"updated_at"`
	UpdatedBy string `db:"updated_by"`
}

type NoteInfo struct {
	Name      string `db:"name"`
	Version   int64  `db:"version"`
	UpdatedAt int64  `db:"updated_at"`
	UpdatedBy string `db:"updated_by"`
	Size      int64  `db:"size"`
}

type NoteWrite struct {
	Name, Text, Mode string // Mode: replace (default), append or delete
	IfVersion        *int64
	By               string
}

type NoteResult struct {
	Name    string
	Version int64
	Size    int
	Deleted bool
}

// Resource is a file, folder or task as a claim key, its label and its kind.
type Resource struct {
	Resource string `db:"resource" json:"resource"`
	Label    string `db:"label" json:"label"`
	Kind     string `db:"kind" json:"kind"`
	Alias    string `db:"-" json:"-"` // the key older versions gave the path as written
}

type Claim struct {
	Resource     string `db:"resource"`
	Label        string `db:"label"`
	Kind         string `db:"kind"`
	OwnerKey     string `db:"owner_key"`
	Note         string `db:"note"`
	CreatedAt    int64  `db:"created_at"`
	ExpiresAt    int64  `db:"expires_at"`
	OwnerName    string `db:"owner_name"`
	OwnerShort   string `db:"owner_short"`
	OwnerAccount string `db:"owner_account"`
}

type ClaimConflict struct {
	Item  Resource
	Claim Claim
}

type ClaimResult struct {
	OK        bool
	Items     []Resource
	Conflicts []ClaimConflict
}

type Handoff struct {
	ID             int64  `db:"id"`
	CreatedAt      int64  `db:"created_at"`
	FromKey        string `db:"from_key"`
	FromLabel      string `db:"from_label"`
	FromAccount    string `db:"from_account"`
	ForAccount     string `db:"for_account"`
	Title          string `db:"title"`
	Body           string `db:"body"`
	Cwd            string `db:"cwd"`
	Project        string `db:"project"`
	Branch         string `db:"branch"`
	Head           string `db:"head"`
	TranscriptPath string `db:"transcript_path"`
	Resources      string `db:"resources"`
	Status         string `db:"status"`
	TakenBy        string `db:"taken_by"`
	TakenLabel     string `db:"taken_label"`
	TakenAt        int64  `db:"taken_at"`
}

type HandoffInput struct {
	From                                                     *Session
	Title, Body, ForAccount, Cwd, Project, Branch, Head, TranscriptPath string
}

type TakeResult struct {
	Handoff   Handoff
	Moved     []Resource
	Claimed   []Resource
	Conflicts []ClaimConflict
}

// ---- opening ----

type Store struct {
	db    *sql.DB
	conn  *sql.Conn
	ctx   context.Context
	stmts map[string]*sql.Stmt
}

var reLockedBusy = regexp.MustCompile(`(?i)locked|busy`)

func OpenStore(file string) (*Store, error) {
	if file != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return nil, err
		}
	}
	// Several sessions can start at the same moment; the first open of a new
	// file may find it locked for a few milliseconds.
	for attempt := 1; ; attempt++ {
		s, err := openOnce(file)
		if err == nil {
			return s, nil
		}
		if attempt >= 5 || !reLockedBusy.MatchString(err.Error()) {
			return nil, err
		}
		time.Sleep(time.Duration(50*attempt) * time.Millisecond)
	}
}

func openOnce(file string) (*Store, error) {
	db, err := sql.Open("sqlite", file)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db: db, conn: conn, ctx: ctx, stmts: map[string]*sql.Stmt{}}
	steps := []string{"PRAGMA busy_timeout = 10000"}
	if file != ":memory:" {
		steps = append(steps, "PRAGMA journal_mode = WAL")
	}
	steps = append(steps, "PRAGMA synchronous = NORMAL", schemaV1)
	for _, q := range steps {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			s.Close()
			return nil, err
		}
	}
	if err := s.migrate(); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	for _, st := range s.stmts {
		st.Close()
	}
	s.stmts = map[string]*sql.Stmt{}
	s.conn.Close()
	return s.db.Close()
}

func (s *Store) userVersion() (int, error) {
	var v int
	err := s.conn.QueryRowContext(s.ctx, "PRAGMA user_version").Scan(&v)
	return v, err
}

// UserVersion is the schema version written in the file.
func (s *Store) UserVersion() (int, error) { return s.userVersion() }

func (s *Store) sessionColumns() (map[string]bool, error) {
	rows, err := s.conn.QueryContext(s.ctx, "SELECT name FROM pragma_table_info('sessions')")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	have := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		have[n] = true
	}
	return have, rows.Err()
}

func (s *Store) migrate() error {
	v, err := s.userVersion()
	if err != nil || v >= SchemaVersion {
		return err
	}
	return s.tx(func() error {
		exec := func(q string) error {
			_, err := s.conn.ExecContext(s.ctx, q)
			return err
		}
		if v, err := s.userVersion(); err != nil {
			return err
		} else if v < 2 {
			have, err := s.sessionColumns()
			if err != nil {
				return err
			}
			for _, c := range v2Columns {
				if !have[c[0]] {
					if err := exec("ALTER TABLE sessions ADD COLUMN " + c[0] + " " + c[1]); err != nil {
						return err
					}
				}
			}
			if err := exec(schemaV2); err != nil {
				return err
			}
			if err := exec("PRAGMA user_version = 2"); err != nil {
				return err
			}
		}
		// v3: when a session without bridge tools was told how to use the bridge.
		if v, err := s.userVersion(); err != nil {
			return err
		} else if v < 3 {
			have, err := s.sessionColumns()
			if err != nil {
				return err
			}
			if !have["told_at"] {
				if err := exec("ALTER TABLE sessions ADD COLUMN told_at INTEGER"); err != nil {
					return err
				}
			}
			if err := exec("PRAGMA user_version = 3"); err != nil {
				return err
			}
		}
		return nil
	})
}

// ---- plumbing ----

func (s *Store) st(q string) (*sql.Stmt, error) {
	if st, ok := s.stmts[q]; ok {
		return st, nil
	}
	st, err := s.conn.PrepareContext(s.ctx, q)
	if err != nil {
		return nil, err
	}
	s.stmts[q] = st
	return st, nil
}

func (s *Store) exec(q string, args ...any) (sql.Result, error) {
	st, err := s.st(q)
	if err != nil {
		return nil, err
	}
	return st.ExecContext(s.ctx, args...)
}

func (s *Store) query(q string, args ...any) (*sql.Rows, error) {
	st, err := s.st(q)
	if err != nil {
		return nil, err
	}
	return st.QueryContext(s.ctx, args...)
}

func (s *Store) queryInt(q string, args ...any) (int64, error) {
	st, err := s.st(q)
	if err != nil {
		return 0, err
	}
	var n sql.NullInt64
	err = st.QueryRowContext(s.ctx, args...).Scan(&n)
	return n.Int64, err
}

func (s *Store) tx(fn func() error) error {
	if _, err := s.conn.ExecContext(s.ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	// The server answers a tool that panicked and goes on: an open transaction
	// would keep every session's writes waiting.
	defer func() {
		if p := recover(); p != nil {
			s.conn.ExecContext(s.ctx, "ROLLBACK")
			panic(p)
		}
	}()
	if err := fn(); err != nil {
		s.conn.ExecContext(s.ctx, "ROLLBACK")
		return err
	}
	if _, err := s.conn.ExecContext(s.ctx, "COMMIT"); err != nil {
		s.conn.ExecContext(s.ctx, "ROLLBACK")
		return err
	}
	return nil
}

// QueryStrings runs a query that returns one text column; for tests and checks.
func (s *Store) QueryStrings(q string, args ...any) ([]string, error) {
	rows, err := s.query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v sql.NullString
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v.String)
	}
	return out, rows.Err()
}

func (s *Store) Meta(key string) (string, error) {
	vals, err := s.QueryStrings("SELECT value FROM meta WHERE key = ?", key)
	if err != nil || len(vals) == 0 {
		return "", err
	}
	return vals[0], nil
}

func (s *Store) SetMeta(key, value string) error {
	_, err := s.exec("INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", key, value)
	return err
}

// SwapMeta sets key to value only while it still holds old ("" when unset),
// and tells whether it did.
func (s *Store) SwapMeta(key, old, value string) (bool, error) {
	swapped := false
	err := s.tx(func() error {
		cur, err := s.Meta(key)
		if err != nil || cur != old {
			return err
		}
		swapped = true
		return s.SetMeta(key, value)
	})
	return swapped && err == nil, err
}

// ---- sessions ----

const upsertSessionSQL = `INSERT INTO sessions (key, short, session_id, name, account, entrypoint, cwd, project, pid, first_seen, last_seen, via, transcript_path)
      VALUES (:key, :short, :session_id, :name, :account, :entrypoint, :cwd, :project, :pid, :now, :now, :via, :transcript_path)
      ON CONFLICT(key) DO UPDATE SET
        short = excluded.short,
        session_id = COALESCE(excluded.session_id, session_id),
        name = COALESCE(excluded.name, name),
        account = CASE WHEN excluded.account IS NULL OR excluded.account = 'unknown' THEN COALESCE(account, excluded.account) ELSE excluded.account END,
        entrypoint = COALESCE(excluded.entrypoint, entrypoint),
        cwd = COALESCE(excluded.cwd, cwd),
        project = COALESCE(excluded.project, project),
        pid = COALESCE(excluded.pid, pid),
        transcript_path = COALESCE(excluded.transcript_path, transcript_path),
        via = CASE
          WHEN excluded.via IS NULL THEN via
          WHEN via IS NULL OR excluded.via = 'mcp' OR via = 'hook' THEN excluded.via
          ELSE via END,
        last_seen = excluded.last_seen,
        closed_at = NULL`

// UpsertSession records a session. via: how it reaches the bridge. "mcp" (its
// own tools) beats "terminal" (the tool command), which beats "hook".
func (s *Store) UpsertSession(in SessionInput, now int64) (*Session, error) {
	short := in.Short
	if short == "" {
		short = ShortID(in.Key)
	}
	if err := s.dropClaimsOfClosed(in.Key, now); err != nil {
		return nil, err
	}
	_, err := s.exec(upsertSessionSQL,
		sql.Named("key", in.Key),
		sql.Named("short", short),
		sql.Named("session_id", nullStr(in.SessionID)),
		sql.Named("name", nullStr(in.Name)),
		sql.Named("account", nullStr(in.Account)),
		sql.Named("entrypoint", nullStr(in.Entrypoint)),
		sql.Named("cwd", nullStr(in.Cwd)),
		sql.Named("project", nullStr(in.Project)),
		sql.Named("pid", nullInt(in.Pid)),
		sql.Named("via", nullStr(in.Via)),
		sql.Named("transcript_path", nullStr(in.TranscriptPath)),
		sql.Named("now", now),
	)
	if err != nil {
		return nil, err
	}
	return s.Session(in.Key)
}

func (s *Store) MarkTold(key string, now int64) error {
	_, err := s.exec("UPDATE sessions SET told_at = ? WHERE key = ?", now, key)
	return err
}

func (s *Store) Touch(key string, now int64) error {
	if err := s.dropClaimsOfClosed(key, now); err != nil {
		return err
	}
	_, err := s.exec("UPDATE sessions SET last_seen = ?, closed_at = NULL WHERE key = ?", now, key)
	return err
}

// CloseSession is a clean exit: the session leaves the active list and its
// claims stop counting. Back within ReopenMS (its tools restarted, the window
// is the same), it has them again; later, they are gone.
func (s *Store) CloseSession(key string, now int64) error {
	_, err := s.exec("UPDATE sessions SET closed_at = ? WHERE key = ?", now, key)
	return err
}

// MoveSession: the session that was oldKey goes on as newKey. Its claims, its
// direct messages (read or not), its open handoffs and its status line come
// along, and the old row closes.
func (s *Store) MoveSession(oldKey, newKey string, now int64) error {
	if oldKey == newKey {
		return nil
	}
	return s.tx(func() error {
		for _, q := range []string{
			"UPDATE claims SET owner_key = ? WHERE owner_key = ?",
			"UPDATE messages SET to_key = ? WHERE to_key = ?",
			"UPDATE OR IGNORE receipts SET session_key = ? WHERE session_key = ?",
			"UPDATE handoffs SET from_key = ? WHERE from_key = ? AND status = 'open'",
			`UPDATE sessions SET (status, status_at) = (SELECT status, status_at FROM sessions WHERE key = ?2)
			  WHERE key = ?1 AND status IS NULL`,
			// Messages to everyone since it first joined stay unread for it.
			`UPDATE sessions SET first_seen = MIN(first_seen, COALESCE((SELECT first_seen FROM sessions WHERE key = ?2), first_seen)),
			  told_at = COALESCE(told_at, (SELECT told_at FROM sessions WHERE key = ?2)) WHERE key = ?1`,
		} {
			if _, err := s.exec(q, newKey, oldKey); err != nil {
				return err
			}
		}
		if _, err := s.exec("DELETE FROM receipts WHERE session_key = ?", oldKey); err != nil {
			return err
		}
		_, err := s.exec("UPDATE sessions SET closed_at = ? WHERE key = ?", now, oldKey)
		return err
	})
}

// dropClaimsOfClosed: a session coming back after a real close starts without
// the claims it had.
func (s *Store) dropClaimsOfClosed(key string, now int64) error {
	_, err := s.exec("DELETE FROM claims WHERE owner_key IN (SELECT key FROM sessions WHERE key = ? AND closed_at < ?)", key, now-ReopenMS)
	return err
}

func (s *Store) Session(key string) (*Session, error) {
	return queryOne[Session](s, "SELECT * FROM sessions WHERE key = ?", key)
}

func (s *Store) SessionBySessionID(sessionID string) (*Session, error) {
	return queryOne[Session](s, "SELECT * FROM sessions WHERE session_id = ? ORDER BY last_seen DESC LIMIT 1", sessionID)
}

func IsLive(row *Session, now int64) bool {
	return row != nil && row.ClosedAt == 0 && now-row.LastSeen < liveWindow(row)
}

// liveOwnerSQL: the claim's owner (sessions s) is active; :live and :codex_live are the oldest check-ins that count.
const liveOwnerSQL = `s.closed_at IS NULL AND s.last_seen >= CASE WHEN s.entrypoint = 'codex' THEN :codex_live ELSE :live END`

func (s *Store) ListSessions(since int64) ([]Session, error) {
	return queryAll[Session](s, "SELECT * FROM sessions WHERE last_seen >= ? ORDER BY last_seen DESC", since)
}

func (s *Store) LiveSessions(now int64) ([]Session, error) {
	rows, err := s.ListSessions(now - CodexLiveMS)
	if err != nil {
		return nil, err
	}
	var out []Session
	for i := range rows {
		if IsLive(&rows[i], now) {
			out = append(out, rows[i])
		}
	}
	return out, nil
}

func (s *Store) SetStatus(key, text string, now int64) (string, error) {
	t := jsSlice(collapseWS(jsTrim(text)), 300)
	var v, at any
	if t != "" {
		v, at = t, now
	}
	_, err := s.exec("UPDATE sessions SET status = ?, status_at = ? WHERE key = ?", v, at, key)
	return t, err
}

var reBracketID = regexp.MustCompile(`(?i)\[([0-9a-z]{3,})\]\s*$`)

// Resolve finds a session by [id], full id, name, or the start of one of them.
func (s *Store) Resolve(target string, now int64) (*Session, error) {
	q := jsTrim(target)
	if q == "" {
		return nil, errs("Say who the message is for: a session name, its [id] from `who`, or \"all\".")
	}
	all, err := queryAll[Session](s, "SELECT * FROM sessions ORDER BY last_seen DESC")
	if err != nil {
		return nil, err
	}
	// "Name [id]" as `who` writes it means the [id], unless a session's whole
	// name ends in brackets ("Fix [ui]").
	if m := reBracketID.FindStringSubmatch(q); m != nil {
		named := false
		for i := range all {
			named = named || (all[i].Name != "" && strings.ToLower(all[i].Name) == strings.ToLower(q))
		}
		if !named {
			q = m[1]
		}
	}
	lower := strings.ToLower(q)
	pick := func(match func(r *Session) bool) (*Session, []Session) {
		var rows []Session
		for i := range all {
			if match(&all[i]) {
				rows = append(rows, all[i])
			}
		}
		if len(rows) == 0 {
			return nil, nil
		}
		if len(rows) == 1 {
			return &rows[0], nil
		}
		var live []Session
		for i := range rows {
			if IsLive(&rows[i], now) {
				live = append(live, rows[i])
			}
		}
		if len(live) == 1 {
			return &live[0], nil
		}
		if len(live) > 0 {
			return nil, live
		}
		return nil, rows
	}
	hit, ambiguous := pick(func(r *Session) bool {
		return r.Key == q || (r.SessionID != "" && r.SessionID == q) || r.Short == lower || (r.Name != "" && strings.ToLower(r.Name) == lower)
	})
	if hit == nil && ambiguous == nil {
		hit, ambiguous = pick(func(r *Session) bool {
			return strings.HasPrefix(r.Short, lower) || strings.HasPrefix(strings.ToLower(r.Key), lower) || (r.Name != "" && strings.HasPrefix(strings.ToLower(r.Name), lower))
		})
	}
	if hit == nil && ambiguous == nil {
		return nil, errs("No session matches \"" + target + "\". Use `who` to see names and [ids].")
	}
	if ambiguous != nil {
		shorts := map[string]int{}
		for i := range ambiguous {
			shorts[ambiguous[i].Short]++
		}
		var names []string
		use := "Use the [id]."
		for i := range ambiguous {
			if i == 6 {
				break
			}
			name := Label(&ambiguous[i])
			if shorts[ambiguous[i].Short] > 1 { // the same [id]: only the whole key tells them apart
				name += " (key " + ambiguous[i].Key + ")"
				use = "Use the [id], or the key where two share an [id]."
			}
			names = append(names, name)
		}
		return nil, errs("\"" + target + "\" matches several sessions: " + strings.Join(names, "; ") + ". " + use)
	}
	return hit, nil
}

// ---- messages ----

// Send stores a message from a session to one session, or to every session when to is nil.
func (s *Store) Send(from, to *Session, body string, wake bool, replyTo int64, now int64) (int64, error) {
	text := jsTrim(body)
	if text == "" {
		return 0, errs("The message is empty.")
	}
	if n := jsLen(text); n > MaxMessage {
		return 0, errf("The message has %d characters; the limit is %d. Put long text in a note and send its name.", n, MaxMessage)
	}
	if to != nil && to.Key == from.Key {
		return 0, errs("That session is you.")
	}
	var id int64
	err := s.tx(func() error {
		fromLabel := Label(from)
		if from.Account != "" {
			fromLabel += " (" + from.Account + ")"
		}
		var toKey, toLabel any
		wakeFlag := 0
		if to != nil {
			toKey, toLabel = to.Key, Label(to)
			if wake {
				wakeFlag = 1
			}
		}
		res, err := s.exec(`INSERT INTO messages (created_at, from_key, from_label, to_key, to_label, body, reply_to, wake)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, now, from.Key, fromLabel, toKey, toLabel, text, nullInt(replyTo), wakeFlag)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if to != nil {
			_, err = s.exec("INSERT INTO receipts (message_id, session_key) VALUES (?, ?)", id, to.Key)
		}
		return err
	})
	return id, err
}

// Unread is the direct messages not read yet, plus messages to everyone sent
// since the session first joined.
func (s *Store) Unread(key string) ([]Message, error) {
	me, err := s.Session(key)
	if err != nil || me == nil {
		return nil, err
	}
	return queryAll[Message](s, `SELECT m.* FROM messages m
      WHERE (m.to_key = :key OR (m.to_key IS NULL AND m.from_key <> :key AND m.created_at >= :since))
        AND NOT EXISTS (SELECT 1 FROM receipts r WHERE r.message_id = m.id AND r.session_key = :key AND r.read_at IS NOT NULL)
      ORDER BY m.id`, sql.Named("key", key), sql.Named("since", me.FirstSeen))
}

func (s *Store) UnreadCount(key string) (int, error) {
	list, err := s.Unread(key)
	return len(list), err
}

func (s *Store) MarkRead(key string, ids []int64, now int64) error {
	if len(ids) == 0 {
		return nil
	}
	return s.tx(func() error {
		for _, id := range ids {
			if _, err := s.exec(`INSERT INTO receipts (message_id, session_key, read_at) VALUES (?, ?, ?)
        ON CONFLICT(message_id, session_key) DO UPDATE SET read_at = COALESCE(read_at, excluded.read_at)`, id, key, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// LatestMessages is the newest messages of all, oldest first, for the terminal.
func (s *Store) LatestMessages(limit int) ([]Message, error) {
	rows, err := queryAll[Message](s, "SELECT * FROM messages ORDER BY id DESC LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	return rows, nil
}

// CountRows runs a query that returns one number.
func (s *Store) CountRows(q string, args ...any) (int64, error) { return s.queryInt(q, args...) }

// Recent is the latest messages to or from this session, and to everyone, read or not.
func (s *Store) Recent(key string, limit int) ([]Message, error) {
	me, err := s.Session(key)
	if err != nil || me == nil {
		return nil, err
	}
	rows, err := queryAll[Message](s, `SELECT m.* FROM messages m
      WHERE m.to_key = :key OR m.from_key = :key OR (m.to_key IS NULL AND m.created_at >= :since)
      ORDER BY m.id DESC LIMIT :limit`, sql.Named("key", key), sql.Named("since", me.FirstSeen), sql.Named("limit", limit))
	if err != nil {
		return nil, err
	}
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	return rows, nil
}

const findWakeSQL = `SELECT m.* FROM messages m
      JOIN receipts r ON r.message_id = m.id AND r.session_key = :key
      WHERE m.to_key = :key AND m.wake = 1 AND r.read_at IS NULL AND r.woke_at IS NULL
      ORDER BY m.id`

// TakeWake is for the wake-up hook: direct messages that asked to wake the
// session and have not woken it yet. Each message wakes it once; wake-ups keep
// a gap and stop for the hour after MaxWakesPerHour (the messages still arrive).
func (s *Store) TakeWake(key string, now int64) ([]Message, error) {
	look, err := queryAll[Message](s, findWakeSQL, sql.Named("key", key))
	if err != nil || len(look) == 0 {
		return nil, err // a cheap look first, without the write lock
	}
	// Too soon after the last wake-up, or the hour's wake-ups used: the
	// waiting hooks look again in a moment, without taking the write lock.
	if me, err := s.Session(key); err != nil || me == nil || (me.LastWakeAt != 0 && now-me.LastWakeAt < WakeGapMS) {
		return nil, err
	}
	if n, err := s.WakesSince(key, now-3600_000); err != nil || n >= MaxWakesPerHour {
		return nil, err
	}
	var rows []Message
	err = s.tx(func() error {
		me, err := s.Session(key)
		if err != nil {
			return err
		}
		if me == nil || (me.LastWakeAt != 0 && now-me.LastWakeAt < WakeGapMS) {
			return nil
		}
		lastHour, err := s.WakesSince(key, now-3600_000)
		if err != nil {
			return err
		}
		if lastHour >= MaxWakesPerHour {
			return nil
		}
		if rows, err = queryAll[Message](s, findWakeSQL, sql.Named("key", key)); err != nil {
			return err
		}
		for _, m := range rows {
			if _, err := s.exec("UPDATE receipts SET woke_at = ? WHERE message_id = ? AND session_key = ?", now, m.ID, key); err != nil {
				return err
			}
		}
		if len(rows) > 0 {
			_, err = s.exec("UPDATE sessions SET last_wake_at = ? WHERE key = ?", now, key)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// Unwake puts messages back to wait for a wake-up: the turn that was to read them never started.
func (s *Store) Unwake(key string, ids []int64) error {
	return s.tx(func() error {
		for _, id := range ids {
			if _, err := s.exec("UPDATE receipts SET woke_at = NULL WHERE message_id = ? AND session_key = ? AND read_at IS NULL", id, key); err != nil {
				return err
			}
		}
		return nil
	})
}

// WakesSince is how many times messages woke the session since then.
func (s *Store) WakesSince(key string, since int64) (int64, error) {
	return s.queryInt("SELECT COUNT(DISTINCT woke_at) AS n FROM receipts WHERE session_key = ? AND woke_at >= ?", key, since)
}

// HasWake: direct messages wait to wake the session.
func (s *Store) HasWake(key string) bool {
	look, err := queryAll[Message](s, findWakeSQL, sql.Named("key", key))
	return err == nil && len(look) > 0
}

func (s *Store) SetWaiter(key string, pid int64) error {
	_, err := s.exec("UPDATE sessions SET waiter_pid = ? WHERE key = ?", nullInt(pid), key)
	return err
}

func (s *Store) WaiterOf(key string) (int64, error) {
	return s.queryInt("SELECT waiter_pid FROM sessions WHERE key = ?", key)
}

// ---- notes ----

func (s *Store) ListNotes() ([]NoteInfo, error) {
	return queryAll[NoteInfo](s, "SELECT name, version, updated_at, updated_by, length(body) AS size FROM notes ORDER BY updated_at DESC")
}

func (s *Store) ReadNote(name string) (*Note, error) {
	n, err := cleanNoteName(name)
	if err != nil {
		return nil, err
	}
	return queryOne[Note](s, "SELECT * FROM notes WHERE name = ?", n)
}

func (s *Store) WriteNote(w NoteWrite, now int64) (NoteResult, error) {
	n, err := cleanNoteName(w.Name)
	if err != nil {
		return NoteResult{}, err
	}
	mode := w.Mode
	if mode == "" {
		mode = "replace"
	}
	var out NoteResult
	err = s.tx(func() error {
		cur, err := queryOne[Note](s, "SELECT * FROM notes WHERE name = ?", n)
		if err != nil {
			return err
		}
		var have int64
		if cur != nil {
			have = cur.Version
		}
		if w.IfVersion != nil && *w.IfVersion != have {
			return errf("Note \"%s\" is at version %d, not %d: another session changed it. Read it again, then write.", n, have, *w.IfVersion)
		}
		if mode == "delete" {
			if cur == nil {
				return errf("There is no note \"%s\".", n)
			}
			if _, err := s.exec("DELETE FROM notes WHERE name = ?", n); err != nil {
				return err
			}
			// A note written again under this name goes on from this version,
			// so a version once read never means two different texts.
			if _, err := s.exec(`INSERT INTO meta (key, value) VALUES ('note_deleted:' || lower(?), ?)
			  ON CONFLICT(key) DO UPDATE SET value = excluded.value`, n, strconv.FormatInt(have, 10)); err != nil {
				return err
			}
			out = NoteResult{Name: cur.Name, Version: have, Deleted: true}
			return nil
		}
		if jsTrim(w.Text) == "" {
			return errs("The text is empty.")
		}
		var body string
		switch mode {
		case "append":
			prefix := ""
			if cur != nil {
				prefix = jsTrimEnd(cur.Body) + "\n"
			}
			body = prefix + "[" + Stamp(now, true, now) + " " + w.By + "] " + jsTrim(w.Text)
		case "replace":
			body = w.Text
		default:
			return errf("Unknown mode \"%s\": use replace, append or delete.", mode)
		}
		if l := jsLen(body); l > MaxNote {
			return errf("The note would have %d characters; the limit is %d.", l, MaxNote)
		}
		version := have + 1
		name := n
		if cur != nil {
			name = cur.Name
		} else {
			gone, err := s.QueryStrings("SELECT value FROM meta WHERE key = 'note_deleted:' || lower(?)", n)
			if err != nil {
				return err
			}
			if len(gone) > 0 {
				last, _ := strconv.ParseInt(gone[0], 10, 64)
				version = max(have, last) + 1
				if _, err := s.exec("DELETE FROM meta WHERE key = 'note_deleted:' || lower(?)", n); err != nil {
					return err
				}
			}
		}
		if _, err := s.exec(`INSERT INTO notes (name, body, version, updated_at, updated_by) VALUES (?, ?, ?, ?, ?)
        ON CONFLICT(name) DO UPDATE SET body = excluded.body, version = excluded.version,
          updated_at = excluded.updated_at, updated_by = excluded.updated_by`, name, body, version, now, w.By); err != nil {
			return err
		}
		out = NoteResult{Name: name, Version: version, Size: jsLen(body)}
		return nil
	})
	return out, err
}

func cleanNoteName(name string) (string, error) {
	n := collapseWS(jsTrim(name))
	if n == "" || utf8.RuneCountInString(n) > 80 {
		return "", errs("A note needs a name of 1 to 80 characters.")
	}
	return n, nil
}

// ---- claims ----

// Conflicts is the claims of active sessions that overlap a resource. A folder
// claim ("path:.../dir/") covers everything under it.
func (s *Store) Conflicts(ownerKey, resource string, now int64) ([]Claim, error) {
	return queryAll[Claim](s, `SELECT c.*, s.name AS owner_name, s.short AS owner_short, s.account AS owner_account
      FROM claims c JOIN sessions s ON s.key = c.owner_key
      WHERE c.owner_key <> :owner AND `+liveOwnerSQL+`
        AND (c.expires_at IS NULL OR c.expires_at > :now)
        AND (c.resource = :r
          OR (substr(c.resource, -1) = '/' AND substr(:r, 1, length(c.resource)) = c.resource)
          OR (substr(:r, -1) = '/' AND substr(c.resource, 1, length(:r)) = :r))`,
		sql.Named("owner", ownerKey), sql.Named("r", resource), sql.Named("live", now-LiveMS), sql.Named("codex_live", now-CodexLiveMS), sql.Named("now", now))
}

func (s *Store) ClaimsOf(key string, now int64) ([]Claim, error) {
	return queryAll[Claim](s, "SELECT * FROM claims WHERE owner_key = ? AND (expires_at IS NULL OR expires_at > ?) ORDER BY created_at", key, now)
}

// Claim is all or nothing: if an active session holds any of the items, nothing changes.
func (s *Store) Claim(owner *Session, items []Resource, note string, minutes int64, now int64) (ClaimResult, error) {
	if len(items) == 0 {
		return ClaimResult{}, errs("Name at least one file, folder or task.")
	}
	var out ClaimResult
	err := s.tx(func() error {
		var err error
		out, err = s.claimInTx(owner, items, note, minutes, now)
		return err
	})
	return out, err
}

func (s *Store) claimInTx(owner *Session, items []Resource, note string, minutes int64, now int64) (ClaimResult, error) {
	if _, err := s.exec("DELETE FROM claims WHERE expires_at IS NOT NULL AND expires_at <= ?", now); err != nil {
		return ClaimResult{}, err
	}
	var conflicts []ClaimConflict
	for _, item := range items {
		found, err := s.Conflicts(owner.Key, item.Resource, now)
		if err == nil && len(found) == 0 && item.Alias != "" {
			found, err = s.Conflicts(owner.Key, item.Alias, now) // claimed by an older version
		}
		if err != nil {
			return ClaimResult{}, err
		}
		for _, c := range found {
			conflicts = append(conflicts, ClaimConflict{Item: item, Claim: c})
		}
	}
	if len(conflicts) > 0 {
		return ClaimResult{OK: false, Conflicts: conflicts}, nil
	}
	var expires any
	if minutes > 0 {
		expires = now + minutes*60_000
	}
	// A claim left by a session that stopped checking in is taken over.
	for _, item := range items {
		if _, err := s.exec(`INSERT INTO claims (resource, label, kind, owner_key, note, created_at, expires_at)
      VALUES (?, ?, ?, ?, ?, ?, ?)
      ON CONFLICT(resource) DO UPDATE SET label = excluded.label, kind = excluded.kind,
        note = COALESCE(excluded.note, CASE WHEN owner_key = excluded.owner_key THEN note END),
        created_at = CASE WHEN owner_key = excluded.owner_key THEN created_at ELSE excluded.created_at END,
        owner_key = excluded.owner_key, expires_at = excluded.expires_at`,
			item.Resource, item.Label, item.Kind, owner.Key, nullStr(note), now, expires); err != nil {
			return ClaimResult{}, err
		}
	}
	return ClaimResult{OK: true, Items: items}, nil
}

// Release returns the claims that were removed. force: also other sessions' claims.
func (s *Store) Release(owner *Session, resources []string, all, force bool) ([]Claim, error) {
	var removed []Claim
	err := s.tx(func() error {
		if all {
			list, err := queryAll[Claim](s, "SELECT * FROM claims WHERE owner_key = ?", owner.Key)
			if err != nil {
				return err
			}
			removed = list
		} else {
			for _, r := range resources {
				list, err := queryAll[Claim](s, "SELECT * FROM claims WHERE resource = ?", r)
				if err != nil {
					return err
				}
				for _, c := range list {
					if force || c.OwnerKey == owner.Key {
						removed = append(removed, c)
					}
				}
			}
		}
		for _, c := range removed {
			if _, err := s.exec("DELETE FROM claims WHERE resource = ?", c.Resource); err != nil {
				return err
			}
		}
		return nil
	})
	return removed, err
}

func (s *Store) ListClaims(now int64) ([]Claim, error) {
	return queryAll[Claim](s, `SELECT c.*, s.name AS owner_name, s.short AS owner_short, s.account AS owner_account
      FROM claims c JOIN sessions s ON s.key = c.owner_key
      WHERE `+liveOwnerSQL+` AND (c.expires_at IS NULL OR c.expires_at > :now)
      ORDER BY s.last_seen DESC, c.created_at`, sql.Named("live", now-LiveMS), sql.Named("codex_live", now-CodexLiveMS), sql.Named("now", now))
}

// ---- handoffs: a session passes its work to a session on any account ----

func (s *Store) CreateHandoff(in HandoffInput, now int64) (int64, error) {
	t := collapseWS(jsTrim(in.Title))
	b := jsTrim(in.Body)
	if t == "" || jsLen(t) > 120 {
		return 0, errs("A handoff needs a title of 1 to 120 characters.")
	}
	if b == "" {
		return 0, errs("Say what is done and what comes next.")
	}
	if n := jsLen(b); n > MaxMessage {
		return 0, errf("The handoff has %d characters; the limit is %d. Put the rest in a note and name it.", n, MaxMessage)
	}
	var id int64
	err := s.tx(func() error {
		resources, err := queryAll[Resource](s, "SELECT resource, label, kind FROM claims WHERE owner_key = ? AND (expires_at IS NULL OR expires_at > ?)", in.From.Key, now)
		if err != nil {
			return err
		}
		res, err := s.exec(`INSERT INTO handoffs (created_at, from_key, from_label, from_account, for_account, title, body, cwd, project, branch, head, transcript_path, resources)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			now, in.From.Key, Label(in.From), nullStr(in.From.Account), nullStr(jsTrim(in.ForAccount)), t, b,
			nullStr(in.Cwd), nullStr(in.Project), nullStr(in.Branch), nullStr(in.Head), nullStr(in.TranscriptPath), jsonList(resources))
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	return id, err
}

// jsonList writes resources as JSON.stringify does: [] when empty, no HTML escaping.
func jsonList(list []Resource) string {
	if list == nil {
		list = []Resource{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.Encode(list)
	return strings.TrimRight(buf.String(), "\n")
}

func (s *Store) Handoff(id int64) (*Handoff, error) {
	return queryOne[Handoff](s, "SELECT * FROM handoffs WHERE id = ?", id)
}

func (s *Store) ListHandoffs(all bool) ([]Handoff, error) {
	if !all {
		return queryAll[Handoff](s, "SELECT * FROM handoffs WHERE status = 'open' ORDER BY id")
	}
	rows, err := queryAll[Handoff](s, "SELECT * FROM handoffs ORDER BY id DESC LIMIT 20")
	if err != nil {
		return nil, err
	}
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	return rows, nil
}

// TakeHandoff marks the handoff taken and moves its files and tasks to the
// taker: from the first session if it still holds them, else claimed afresh.
func (s *Store) TakeHandoff(id int64, taker *Session, now int64) (TakeResult, error) {
	var out TakeResult
	err := s.tx(func() error {
		h, err := s.Handoff(id)
		if err != nil {
			return err
		}
		if h == nil {
			return errf("There is no handoff #%d.", id)
		}
		if h.Status == "taken" {
			return errf("Handoff #%d was already taken by %s at %s.", id, h.TakenLabel, Stamp(h.TakenAt, false, now))
		}
		if h.Status != "open" {
			return errf("Handoff #%d was cancelled.", id)
		}
		if h.FromKey == taker.Key {
			return errf("Handoff #%d is your own; cancel_handoff takes it back.", id)
		}
		if _, err := s.exec("UPDATE handoffs SET status = 'taken', taken_by = ?, taken_label = ?, taken_at = ? WHERE id = ?", taker.Key, Label(taker), now, h.ID); err != nil {
			return err
		}
		var items []Resource
		raw := h.Resources
		if raw == "" {
			raw = "[]"
		}
		if err := json.Unmarshal([]byte(raw), &items); err != nil {
			return err
		}
		var moved, fresh []Resource
		for _, item := range items {
			// An expired claim, or one that ended when its author closed, is not
			// moved: it is claimed afresh below, or reported as held.
			r, err := s.exec(`UPDATE claims SET owner_key = ?, created_at = ? WHERE resource = ? AND owner_key = ? AND (expires_at IS NULL OR expires_at > ?)
        AND owner_key NOT IN (SELECT key FROM sessions WHERE closed_at IS NOT NULL)`, taker.Key, now, item.Resource, h.FromKey, now)
			if err != nil {
				return err
			}
			if n, _ := r.RowsAffected(); n > 0 {
				moved = append(moved, item)
			} else {
				fresh = append(fresh, item)
			}
		}
		claimed := ClaimResult{OK: true}
		if len(fresh) > 0 {
			if claimed, err = s.claimInTx(taker, fresh, "handoff #"+strconv.FormatInt(h.ID, 10), 0, now); err != nil {
				return err
			}
		}
		taken := *h
		taken.Status = "taken"
		out = TakeResult{Handoff: taken, Moved: moved}
		if claimed.OK {
			out.Claimed = fresh
		} else {
			out.Conflicts = claimed.Conflicts
		}
		return nil
	})
	return out, err
}

func (s *Store) CancelHandoff(id int64, by *Session, now int64) (*Handoff, error) {
	var out *Handoff
	err := s.tx(func() error {
		h, err := s.Handoff(id)
		if err != nil {
			return err
		}
		if h == nil {
			return errf("There is no handoff #%d.", id)
		}
		if h.FromKey != by.Key {
			return errf("Handoff #%d belongs to %s; only it can cancel it.", id, h.FromLabel)
		}
		if h.Status != "open" {
			return errf("Handoff #%d is already %s.", id, h.Status)
		}
		if _, err := s.exec("UPDATE handoffs SET status = 'cancelled', taken_at = ? WHERE id = ?", now, h.ID); err != nil {
			return err
		}
		out = h
		return nil
	})
	return out, err
}

// ---- housekeeping ----

// Tidy runs at most every 6 hours: it drops what is older than KeepDays and
// no longer needed. Notes and open handoffs stay.
func (s *Store) Tidy(now int64) (bool, error) {
	lastText, err := s.Meta("tidied_at")
	if err != nil {
		return false, err
	}
	last, _ := strconv.ParseInt(lastText, 10, 64)
	if now-last < 6*3600_000 {
		return false, nil
	}
	old := now - KeepDays*24*3600_000
	err = s.tx(func() error {
		// A session that ended without closing (a crash, a killed window) kept
		// its claims; they no longer count, and would come back with it.
		if _, err := s.exec("DELETE FROM claims WHERE owner_key IN (SELECT key FROM sessions WHERE last_seen < ?)", now-StaleClaimDays*24*3600_000); err != nil {
			return err
		}
		if _, err := s.exec("DELETE FROM claims WHERE owner_key IN (SELECT key FROM sessions WHERE closed_at < ?)", now-ReopenMS); err != nil {
			return err
		}
		for _, q := range []string{
			"DELETE FROM receipts WHERE message_id IN (SELECT id FROM messages WHERE created_at < ?)",
			"DELETE FROM messages WHERE created_at < ?",
			"DELETE FROM handoffs WHERE status <> 'open' AND COALESCE(taken_at, created_at) < ?",
			"DELETE FROM sessions WHERE last_seen < ? AND key NOT IN (SELECT owner_key FROM claims)",
		} {
			if _, err := s.exec(q, old); err != nil {
				return err
			}
		}
		// Read marks of sessions that are gone.
		if _, err := s.exec("DELETE FROM receipts WHERE session_key NOT IN (SELECT key FROM sessions)"); err != nil {
			return err
		}
		// Codex threads met before 0.5.0 have the start of their id as [id],
		// which the threads of the same hours share; now it is the end.
		threads, err := queryAll[Session](s, "SELECT * FROM sessions WHERE entrypoint = ?", CodexEntrypoint)
		if err != nil {
			return err
		}
		for _, t := range threads {
			if want := codexShort(t.Key); t.Short != want {
				if _, err := s.exec("UPDATE sessions SET short = ? WHERE key = ?", want, t.Key); err != nil {
					return err
				}
			}
		}
		return s.SetMeta("tidied_at", strconv.FormatInt(now, 10))
	})
	return err == nil, err
}
