package daemon

import (
	"database/sql"
	"encoding/json"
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
  PRIMARY KEY (caller, target, cwd)
);
CREATE TABLE IF NOT EXISTS asks (id TEXT PRIMARY KEY, created INTEGER NOT NULL);
`

// migrations add columns to tables created by older versions (errors ignored:
// the column already exists).
var migrations = []string{
	`ALTER TABLE threads ADD COLUMN history_off INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE asks ADD COLUMN mode TEXT NOT NULL DEFAULT ''`,
}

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
		return nil, err
	}
	for _, m := range migrations {
		_, _ = db.Exec(m)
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
	env, _ := json.Marshal(m.Env)
	m.Updated = time.Now().Unix()
	if m.Created == 0 {
		m.Created = m.Updated
	}
	_, err := s.db.Exec(`INSERT INTO messages(`+msgCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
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

// threadSession returns the session of an ask thread, or "".
func (s *store) threadSession(caller, target, cwd string) string {
	var id string
	_ = s.db.QueryRow(`SELECT session_id FROM threads WHERE caller=? AND target=? AND cwd=?`, caller, target, cwd).Scan(&id)
	return id
}

func (s *store) putThread(caller, target, cwd, sessionID string, now int64) {
	_, _ = s.db.Exec(`INSERT INTO threads(caller,target,cwd,session_id,created,last_used) VALUES(?,?,?,?,?,?)
	  ON CONFLICT(caller,target,cwd) DO UPDATE SET session_id=excluded.session_id, last_used=excluded.last_used`,
		caller, target, cwd, sessionID, now, now)
}

func (s *store) touchThread(caller, target, cwd string, now int64) {
	_, _ = s.db.Exec(`UPDATE threads SET last_used=? WHERE caller=? AND target=? AND cwd=?`, now, caller, target, cwd)
}

func (s *store) dropThread(caller, target, cwd string) {
	_, _ = s.db.Exec(`DELETE FROM threads WHERE caller=? AND target=? AND cwd=?`, caller, target, cwd)
}

func (s *store) dropThreadsFor(sessionID string) {
	_, _ = s.db.Exec(`DELETE FROM threads WHERE session_id=?`, sessionID)
}

func (s *store) rekeyThreads(oldID, newID string) {
	_, _ = s.db.Exec(`UPDATE threads SET session_id=? WHERE session_id=?`, newID, oldID)
}

func (s *store) markAsk(id string, now int64) {
	_, _ = s.db.Exec(`INSERT OR IGNORE INTO asks(id, created) VALUES(?,?)`, id, now)
}

func (s *store) setAskMode(id, mode string) {
	_, _ = s.db.Exec(`UPDATE asks SET mode=? WHERE id=?`, mode, id)
}

func (s *store) askMode(id string) string {
	var m string
	_ = s.db.QueryRow(`SELECT mode FROM asks WHERE id=?`, id).Scan(&m)
	return m
}

func (s *store) historyOff(caller, target, cwd string) int64 {
	var n int64
	_ = s.db.QueryRow(`SELECT history_off FROM threads WHERE caller=? AND target=? AND cwd=?`, caller, target, cwd).Scan(&n)
	return n
}

func (s *store) setHistoryOff(caller, target, cwd string, off int64) {
	_, _ = s.db.Exec(`UPDATE threads SET history_off=? WHERE caller=? AND target=? AND cwd=?`, off, caller, target, cwd)
}

func (s *store) isAsk(id string) bool {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM asks WHERE id=?`, id).Scan(&n)
	return n > 0
}
