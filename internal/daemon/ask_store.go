package daemon

type askThread struct {
	caller, target, cwd string
}

func (s *store) askThreadSession(key askThread, since int64) string {
	var id string
	_ = s.db.QueryRow(`SELECT session_id FROM threads WHERE caller=? AND target=? AND cwd=? AND last_used>=?`,
		key.caller, key.target, key.cwd, since).Scan(&id)
	return id
}

func (s *store) askSession(messageID string) string {
	var id string
	_ = s.db.QueryRow(`SELECT session_id FROM ask_messages WHERE id=?`, messageID).Scan(&id)
	return id
}

func (s *store) dropAskSession(sessionID string) error {
	_, err := s.db.Exec(`DELETE FROM threads WHERE session_id=?`, sessionID)
	return err
}

func (s *store) queueAsk(key askThread, se *Session, fresh, remember bool, now int64, out, in *Msg) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if fresh {
		if err := saveSession(tx, se); err != nil {
			return err
		}
	}
	if remember {
		_, err := tx.Exec(`INSERT INTO threads(caller,target,cwd,session_id,created,last_used) VALUES(?,?,?,?,?,?)
			ON CONFLICT(caller,target,cwd) DO UPDATE SET session_id=excluded.session_id,
			created=CASE WHEN threads.session_id=excluded.session_id THEN threads.created ELSE excluded.created END,
			last_used=excluded.last_used`, key.caller, key.target, key.cwd, se.SessionID, now, now)
		if err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO ask_messages(id,session_id) VALUES(?,?)`, out.ID, se.SessionID); err != nil {
		return err
	}
	if err := putMsg(tx, out); err != nil {
		return err
	}
	if err := putMsg(tx, in); err != nil {
		return err
	}
	return tx.Commit()
}
