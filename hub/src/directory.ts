import { DurableObject } from "cloudflare:workers";
import type { Env } from "./index";

// Directory maps lowercase GitHub logins to numeric user ids (spec D5, §5).
// When a user id signs in with a new login, its old login entry is removed.
export class Directory extends DurableObject<Env> {
  constructor(ctx: DurableObjectState, env: Env) {
    super(ctx, env);
    ctx.storage.sql.exec(`CREATE TABLE IF NOT EXISTS logins (login TEXT PRIMARY KEY, user_id INTEGER NOT NULL)`);
    ctx.storage.sql.exec(`CREATE INDEX IF NOT EXISTS logins_user ON logins(user_id)`);
  }

  async setLogin(login: string, userId: number): Promise<void> {
    this.ctx.storage.sql.exec(`DELETE FROM logins WHERE user_id = ? AND login != ?`, userId, login);
    this.ctx.storage.sql.exec(
      `INSERT INTO logins(login, user_id) VALUES(?, ?) ON CONFLICT(login) DO UPDATE SET user_id = excluded.user_id`,
      login,
      userId,
    );
  }

  async resolve(login: string): Promise<number | null> {
    const rows = this.ctx.storage.sql.exec(`SELECT user_id FROM logins WHERE login = ?`, login.toLowerCase()).toArray();
    return rows.length ? Number(rows[0].user_id) : null;
  }
}
