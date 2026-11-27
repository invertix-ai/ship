package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// ---------- users ----------

func (s *Store) CreateUser(ctx context.Context, u *User) error {
	d, err := enc(u)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO users(id,login,created_at,data) VALUES(?,?,?,?)`, u.ID, u.Login, ms(u.CreatedAt), d)
	return wrapUnique(err)
}

func (s *Store) UpdateUser(ctx context.Context, u *User) error {
	d, err := enc(u)
	if err != nil {
		return err
	}
	return affected(s.db.ExecContext(ctx, `UPDATE users SET login=?, data=? WHERE id=?`, u.Login, d, u.ID))
}

func (s *Store) GetUser(ctx context.Context, id string) (*User, error) {
	var u User
	return &u, getDoc(ctx, s.db, &u, `SELECT data FROM users WHERE id=?`, id)
}

func (s *Store) GetUserByLogin(ctx context.Context, login string) (*User, error) {
	var u User
	return &u, getDoc(ctx, s.db, &u, `SELECT data FROM users WHERE login=? COLLATE NOCASE`, login)
}

func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

func (s *Store) ListUsers(ctx context.Context) ([]User, error) {
	return listDocs[User](ctx, s.db, `SELECT data FROM users ORDER BY created_at`)
}

// ---------- sessions ----------

func (s *Store) CreateSession(ctx context.Context, hash, userID string, expires time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions(id,user_id,expires_at) VALUES(?,?,?)`, hash, userID, ms(expires))
	return err
}

// SessionUser returns the user id of a valid session.
func (s *Store) SessionUser(ctx context.Context, hash string) (string, error) {
	var uid string
	var exp int64
	err := s.db.QueryRowContext(ctx, `SELECT user_id, expires_at FROM sessions WHERE id=?`, hash).Scan(&uid, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if exp < ms(time.Now()) {
		return "", ErrNotFound
	}
	return uid, nil
}

func (s *Store) DeleteSession(ctx context.Context, hash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE id=?`, hash)
	return err
}

func (s *Store) DeleteUserSessions(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE user_id=?`, userID)
	return err
}

// ---------- orgs, members, invites ----------

func (s *Store) PutOrg(ctx context.Context, o *Org) error {
	d, err := enc(o)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO orgs(id,created_at,data) VALUES(?,?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data`, o.ID, ms(o.CreatedAt), d)
	return err
}

func (s *Store) GetOrg(ctx context.Context, id string) (*Org, error) {
	var o Org
	return &o, getDoc(ctx, s.db, &o, `SELECT data FROM orgs WHERE id=?`, id)
}

func (s *Store) ListOrgs(ctx context.Context) ([]Org, error) {
	return listDocs[Org](ctx, s.db, `SELECT data FROM orgs ORDER BY created_at`)
}

func (s *Store) PutMember(ctx context.Context, m *Member) error {
	d, err := enc(m)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO members(org_id,user_id,role,joined_at,data) VALUES(?,?,?,?,?)
		ON CONFLICT(org_id,user_id) DO UPDATE SET role=excluded.role, data=excluded.data`, m.OrgID, m.UserID, m.Role, ms(m.JoinedAt), d)
	return err
}

func (s *Store) GetMember(ctx context.Context, orgID, userID string) (*Member, error) {
	var m Member
	return &m, getDoc(ctx, s.db, &m, `SELECT data FROM members WHERE org_id=? AND user_id=?`, orgID, userID)
}

func (s *Store) DeleteMember(ctx context.Context, orgID, userID string) error {
	return affected(s.db.ExecContext(ctx, `DELETE FROM members WHERE org_id=? AND user_id=?`, orgID, userID))
}

func (s *Store) ListMembers(ctx context.Context, orgID string) ([]Member, error) {
	return listDocs[Member](ctx, s.db, `SELECT data FROM members WHERE org_id=? ORDER BY joined_at`, orgID)
}

func (s *Store) ListMemberships(ctx context.Context, userID string) ([]Member, error) {
	return listDocs[Member](ctx, s.db, `SELECT data FROM members WHERE user_id=? ORDER BY joined_at`, userID)
}

func (s *Store) PutInvite(ctx context.Context, i *Invite) error {
	d, err := enc(i)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO invites(code,org_id,created_at,data) VALUES(?,?,?,?) ON CONFLICT(code) DO UPDATE SET data=excluded.data`, i.Code, i.OrgID, ms(i.CreatedAt), d)
	return err
}

func (s *Store) GetInvite(ctx context.Context, code string) (*Invite, error) {
	var i Invite
	return &i, getDoc(ctx, s.db, &i, `SELECT data FROM invites WHERE code=?`, code)
}

// ---------- api keys ----------

func (s *Store) PutAPIKey(ctx context.Context, k *APIKey) error {
	d, err := enc(k)
	if err != nil {
		return err
	}
	revoked := 0
	if k.Revoked {
		revoked = 1
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO api_keys(id,hash,user_id,org_id,sandbox_id,created_at,revoked,data) VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET hash=excluded.hash, revoked=excluded.revoked, data=excluded.data`,
		k.ID, k.Hash, k.UserID, k.OrgID, k.SandboxID, ms(k.CreatedAt), revoked, d)
	return wrapUnique(err)
}

func (s *Store) GetAPIKey(ctx context.Context, id string) (*APIKey, error) {
	var k APIKey
	return &k, getDoc(ctx, s.db, &k, `SELECT data FROM api_keys WHERE id=?`, id)
}

func (s *Store) GetAPIKeyByHash(ctx context.Context, hash string) (*APIKey, error) {
	var k APIKey
	return &k, getDoc(ctx, s.db, &k, `SELECT data FROM api_keys WHERE hash=? AND revoked=0`, hash)
}

// ListAPIKeys lists active keys of a user in an org (bound keys excluded unless withBound).
func (s *Store) ListAPIKeys(ctx context.Context, userID, orgID string, withBound bool) ([]APIKey, error) {
	q := `SELECT data FROM api_keys WHERE user_id=? AND org_id=? AND revoked=0`
	if !withBound {
		q += ` AND sandbox_id IS NULL`
	}
	return listDocs[APIKey](ctx, s.db, q+` ORDER BY created_at DESC`, userID, orgID)
}

// TouchAPIKey records a use (best effort).
func (s *Store) TouchAPIKey(ctx context.Context, id string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE api_keys SET data = json_set(json_set(data, '$.lastUsedAt', ?), '$.requests', COALESCE(json_extract(data,'$.requests'),0)+1) WHERE id=?`,
		at.UTC().Format(time.RFC3339Nano), id)
	return err
}

// ---------- agent auth ----------

func (s *Store) PutAgentAuth(ctx context.Context, a *AgentAuth) error {
	d, err := enc(a)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO agent_auth(id,claim_code,poll_hash,expires_at,data) VALUES(?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data`,
		a.ID, a.ClaimCode, a.PollHash, ms(a.ExpiresAt), d)
	return wrapUnique(err)
}

func (s *Store) GetAgentAuthByClaim(ctx context.Context, code string) (*AgentAuth, error) {
	var a AgentAuth
	return &a, getDoc(ctx, s.db, &a, `SELECT data FROM agent_auth WHERE claim_code=?`, code)
}

func (s *Store) GetAgentAuthByPoll(ctx context.Context, hash string) (*AgentAuth, error) {
	var a AgentAuth
	return &a, getDoc(ctx, s.db, &a, `SELECT data FROM agent_auth WHERE poll_hash=?`, hash)
}

func (s *Store) DeleteExpiredAgentAuth(ctx context.Context, before time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM agent_auth WHERE expires_at < ?`, ms(before))
	return err
}
