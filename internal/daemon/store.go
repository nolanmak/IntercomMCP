package daemon

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/protocol"
	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS sessions (
  session_id TEXT PRIMARY KEY,
  data TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS messages (
  id TEXT NOT NULL,
  dir TEXT NOT NULL,              -- 'out' (sent by this device) or 'in' (inbox of a local session)
  kind TEXT NOT NULL,
  env TEXT NOT NULL,
  status TEXT NOT NULL,
  fail_reason TEXT NOT NULL DEFAULT '',
  fail_detail TEXT NOT NULL DEFAULT '',
  party TEXT NOT NULL DEFAULT '', -- out: sender session_id; in: target session_id
  thread TEXT NOT NULL DEFAULT '',
  want_reply INTEGER NOT NULL DEFAULT 0,
  wait INTEGER NOT NULL DEFAULT 0,
  reply TEXT NOT NULL DEFAULT '',
  replied_explicit INTEGER NOT NULL DEFAULT 0,
  spawned TEXT NOT NULL DEFAULT '',
  via_hub INTEGER NOT NULL DEFAULT 0,
  hub_acked INTEGER NOT NULL DEFAULT 0,
  not_before INTEGER NOT NULL DEFAULT 0,
  reserved_until INTEGER NOT NULL DEFAULT 0,
  attempts INTEGER NOT NULL DEFAULT 0,
  created INTEGER NOT NULL,
  updated INTEGER NOT NULL,
  expires INTEGER NOT NULL,
  PRIMARY KEY (id, dir)
);
CREATE INDEX IF NOT EXISTS messages_party ON messages(dir, party, status);
CREATE TABLE IF NOT EXISTS hub_status_seen (id TEXT PRIMARY KEY, created INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS threads (
  caller TEXT NOT NULL, target TEXT NOT NULL, cwd TEXT NOT NULL,
  session_id TEXT NOT NULL, created INTEGER NOT NULL, last_used INTEGER NOT NULL,
  history_off INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (caller, target, cwd)
);
CREATE TABLE IF NOT EXISTS asks (id TEXT PRIMARY KEY, created INTEGER NOT NULL, permission_mode TEXT NOT NULL DEFAULT '');
`

// Msg is one row of the messages table.
type Msg struct {
	ID              string
	Dir             string
	Kind            string
	Env             protocol.Envelope
	Status          string
	FailReason      string
	FailDetail      string
	Party           string
	Thread          string
	WantReply       bool
	Wait            bool
	Reply           string
	RepliedExplicit bool
	Spawned         string
	ViaHub          bool
	HubAcked        bool
	NotBefore       int64
	ReservedUntil   int64
	Attempts        int
	Created         int64
	Updated         int64
	Expires         int64
}

type store struct{ db *sql.DB }

func openStore(path string) (*store, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, err
	}
	for _, column := range []struct{ table, name, definition string }{
		{"threads", "history_off", "INTEGER NOT NULL DEFAULT 0"},
		{"asks", "permission_mode", "TEXT NOT NULL DEFAULT ''"},
	} {
		var exists bool
		err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name=?)`, column.table, column.name).Scan(&exists)
		if err == nil && !exists {
			_, err = db.Exec("ALTER TABLE " + column.table + " ADD COLUMN " + column.name + " " + column.definition)
		}
		if err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("migrate %s.%s: %w", column.table, column.name, err)
		}
	}
	return &store{db: db}, nil
}

func (s *store) saveSession(se *Session) error {
	b, _ := json.Marshal(se)
	_, err := s.db.Exec(`INSERT INTO sessions(session_id,data) VALUES(?,?)
	  ON CONFLICT(session_id) DO UPDATE SET data=excluded.data`, se.SessionID, string(b))
	return err
}

func (s *store) deleteSession(id string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE session_id=?`, id)
	return err
}

func (s *store) loadSessions() (map[string]*Session, error) {
	rows, err := s.db.Query(`SELECT data FROM sessions`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*Session{}
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		se := &Session{}
		if json.Unmarshal([]byte(d), se) == nil {
			out[se.SessionID] = se
		}
	}
	return out, rows.Err()
}

const msgCols = `id,dir,kind,env,status,fail_reason,fail_detail,party,thread,want_reply,wait,reply,replied_explicit,spawned,via_hub,hub_acked,not_before,reserved_until,attempts,created,updated,expires`

func scanMsg(sc interface{ Scan(...any) error }) (*Msg, error) {
	m := &Msg{}
	var env string
	var wr, w, rx, vh, ha int
	if err := sc.Scan(&m.ID, &m.Dir, &m.Kind, &env, &m.Status, &m.FailReason, &m.FailDetail, &m.Party, &m.Thread,
		&wr, &w, &m.Reply, &rx, &m.Spawned, &vh, &ha, &m.NotBefore, &m.ReservedUntil, &m.Attempts, &m.Created, &m.Updated, &m.Expires); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(env), &m.Env)
	m.WantReply, m.Wait, m.RepliedExplicit, m.ViaHub, m.HubAcked = wr == 1, w == 1, rx == 1, vh == 1, ha == 1
	return m, nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (s *store) putMsg(m *Msg) error {
	return putMsg(s.db.Exec, m)
}

func putMsg(exec func(string, ...any) (sql.Result, error), m *Msg) error {
	env, _ := json.Marshal(m.Env)
	m.Updated = time.Now().Unix()
	if m.Created == 0 {
		m.Created = m.Updated
	}
	_, err := exec(`INSERT INTO messages(`+msgCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
	  ON CONFLICT(id,dir) DO UPDATE SET kind=excluded.kind, env=excluded.env, status=excluded.status,
	  fail_reason=excluded.fail_reason, fail_detail=excluded.fail_detail, party=excluded.party, thread=excluded.thread,
	  want_reply=excluded.want_reply, wait=excluded.wait, reply=excluded.reply, replied_explicit=excluded.replied_explicit,
	  spawned=excluded.spawned, via_hub=excluded.via_hub, hub_acked=excluded.hub_acked, not_before=excluded.not_before,
	  reserved_until=excluded.reserved_until, attempts=excluded.attempts, updated=excluded.updated, expires=excluded.expires`,
		m.ID, m.Dir, m.Kind, string(env), m.Status, m.FailReason, m.FailDetail, m.Party, m.Thread,
		b2i(m.WantReply), b2i(m.Wait), m.Reply, b2i(m.RepliedExplicit), m.Spawned, b2i(m.ViaHub), b2i(m.HubAcked),
		m.NotBefore, m.ReservedUntil, m.Attempts, m.Created, m.Updated, m.Expires)
	return err
}

func (s *store) getMsg(id, dir string) *Msg {
	row := s.db.QueryRow(`SELECT `+msgCols+` FROM messages WHERE id=? AND dir=?`, id, dir)
	m, err := scanMsg(row)
	if err != nil {
		return nil
	}
	return m
}

func (s *store) queryMsgs(where string, args ...any) []*Msg {
	rows, err := s.db.Query(`SELECT `+msgCols+` FROM messages WHERE `+where, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []*Msg
	for rows.Next() {
		if m, err := scanMsg(rows); err == nil {
			out = append(out, m)
		}
	}
	return out
}

func (s *store) count(where string, args ...any) int {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE `+where, args...).Scan(&n)
	return n
}

// purge deletes rows older than the retention window (§7.11).
func (s *store) purge(before int64) {
	_, _ = s.db.Exec(`DELETE FROM messages WHERE updated < ?`, before)
	_, _ = s.db.Exec(`DELETE FROM hub_status_seen WHERE created < ?`, before)
	_, _ = s.db.Exec(`DELETE FROM threads WHERE last_used < ?`, before)
	_, _ = s.db.Exec(`DELETE FROM asks WHERE created < ?`, before)
}

// thread returns the target session and transcript byte offset for an ask thread.
func (s *store) thread(caller, target, cwd string) (id string, historyOff int64) {
	_ = s.db.QueryRow(`SELECT session_id,history_off FROM threads WHERE caller=? AND target=? AND cwd=?`,
		caller, target, cwd).Scan(&id, &historyOff)
	return
}

// queueAsk commits both message rows and advances the cursor together, so a
// restart cannot skip transcript records whose prompt was never queued.
func (s *store) queueAsk(out, in *Msg, caller, target, cwd string, now, historyOff int64, mode string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := putMsg(tx.Exec, out); err != nil {
		return err
	}
	if err := putMsg(tx.Exec, in); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO asks(id,created,permission_mode) VALUES(?,?,?)`, out.ID, now, mode); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO threads(caller,target,cwd,session_id,created,last_used,history_off) VALUES(?,?,?,?,?,?,?)
	  ON CONFLICT(caller,target,cwd) DO UPDATE SET session_id=excluded.session_id, last_used=excluded.last_used,
	  history_off=excluded.history_off`, caller, target, cwd, in.Party, now, now, historyOff); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *store) dropThreadsFor(sessionID string) {
	_, _ = s.db.Exec(`DELETE FROM threads WHERE session_id=?`, sessionID)
}

func (s *store) rekeyThreads(oldID, newID string) {
	_, _ = s.db.Exec(`UPDATE threads SET session_id=? WHERE session_id=?`, newID, oldID)
}

func (s *store) askPermission(id string) string {
	var mode string
	_ = s.db.QueryRow(`SELECT permission_mode FROM asks WHERE id=?`, id).Scan(&mode)
	return mode
}

func (s *store) isAsk(id string) bool {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM asks WHERE id=?`, id).Scan(&n)
	return n > 0
}
