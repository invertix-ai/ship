package store

import (
	"context"
	"strings"
	"time"
)

func (s *Store) CreateSandbox(ctx context.Context, sb *Sandbox) error {
	d, err := enc(sb)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO sandboxes(id,org_id,created_by,name,state,subdomain,created_at,deleted,api_key_id,data) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		sb.ID, sb.OrgID, sb.CreatedByID, sb.Name, string(sb.State), sb.Subdomain, ms(sb.CreatedAt), b2i(sb.Deleted), nullStr(sb.APIKeyID), d)
	return wrapUnique(err)
}

func (s *Store) UpdateSandbox(ctx context.Context, sb *Sandbox) error {
	sb.UpdatedAt = time.Now().UTC()
	d, err := enc(sb)
	if err != nil {
		return err
	}
	return affected(s.db.ExecContext(ctx, `UPDATE sandboxes SET name=?, state=?, subdomain=?, deleted=?, data=? WHERE id=?`,
		sb.Name, string(sb.State), sb.Subdomain, b2i(sb.Deleted), d, sb.ID))
}

func (s *Store) GetSandbox(ctx context.Context, id string) (*Sandbox, error) {
	var sb Sandbox
	return &sb, getDoc(ctx, s.db, &sb, `SELECT data FROM sandboxes WHERE id=?`, id)
}

func (s *Store) GetSandboxBySubdomain(ctx context.Context, sub string) (*Sandbox, error) {
	var sb Sandbox
	return &sb, getDoc(ctx, s.db, &sb, `SELECT data FROM sandboxes WHERE subdomain=? AND deleted=0`, sub)
}

// SandboxFilter selects sandboxes of an org.
type SandboxFilter struct {
	OrgID      string
	UserID     string // when set: only sandboxes the user can see (own or shared)
	States     []string
	Name       string
	NamePrefix string
	Labels     map[string]string
	APIKeyID   string
	Limit      int
	Cursor     Cursor
	Asc        bool
}

// ListSandboxes returns one page and the cursor of the next page ("" when done).
func (s *Store) ListSandboxes(ctx context.Context, f SandboxFilter) ([]Sandbox, string, error) {
	var where []string
	var args []any
	where = append(where, "deleted=0")
	if f.OrgID != "" {
		where = append(where, "org_id=?")
		args = append(args, f.OrgID)
	}
	if f.UserID != "" {
		where = append(where, "(created_by=? OR json_extract(data,'$.visibility')='shared')")
		args = append(args, f.UserID)
	}
	if len(f.States) > 0 {
		where = append(where, "state IN ("+strings.TrimSuffix(strings.Repeat("?,", len(f.States)), ",")+")")
		for _, st := range f.States {
			args = append(args, st)
		}
	}
	if f.Name != "" {
		where = append(where, "name=?")
		args = append(args, f.Name)
	}
	if f.NamePrefix != "" {
		where = append(where, `name LIKE ? ESCAPE '\'`)
		args = append(args, likePrefix(f.NamePrefix))
	}
	for k, v := range f.Labels {
		where = append(where, "json_extract(data, ?)=?")
		args = append(args, `$.labels."`+strings.ReplaceAll(k, `"`, ``)+`"`, v)
	}
	if f.APIKeyID != "" {
		where = append(where, "api_key_id=?")
		args = append(args, f.APIKeyID)
	}
	order := "DESC"
	cmp := "<"
	if f.Asc {
		order, cmp = "ASC", ">"
	}
	if f.Cursor.ID != "" {
		where = append(where, "(created_at "+cmp+" ? OR (created_at = ? AND id "+cmp+" ?))")
		args = append(args, f.Cursor.At, f.Cursor.At, f.Cursor.ID)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 1 << 30
	}
	q := "SELECT data FROM sandboxes WHERE " + strings.Join(where, " AND ") +
		" ORDER BY created_at " + order + ", id " + order + " LIMIT ?"
	args = append(args, limit+1)
	out, err := listDocs[Sandbox](ctx, s.db, q, args...)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		next = Cursor{At: ms(last.CreatedAt), ID: last.ID}.String()
	}
	return out, next, nil
}

// AllSandboxes returns every non-deleted sandbox (background loops).
func (s *Store) AllSandboxes(ctx context.Context) ([]Sandbox, error) {
	return listDocs[Sandbox](ctx, s.db, `SELECT data FROM sandboxes WHERE deleted=0 ORDER BY created_at`)
}

// CountActive counts sandboxes of an org whose machine is starting or live.
func (s *Store) CountActive(ctx context.Context, orgID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sandboxes WHERE org_id=? AND deleted=0 AND state IN ('provisioning','provisioned','cloning','ready','idle','running')`, orgID).Scan(&n)
	return n, err
}

func (s *Store) SubdomainTaken(ctx context.Context, sub string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sandboxes WHERE subdomain=?`, sub).Scan(&n)
	return n > 0, err
}

// ---------- snapshots ----------

func (s *Store) PutSnapshot(ctx context.Context, sn *Snapshot) error {
	d, err := enc(sn)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO snapshots(id,sandbox_id,kind,created_at,data) VALUES(?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data`,
		sn.ID, sn.SandboxID, sn.Kind, ms(sn.CreatedAt), d)
	return err
}

func (s *Store) GetSnapshot(ctx context.Context, id string) (*Snapshot, error) {
	var sn Snapshot
	return &sn, getDoc(ctx, s.db, &sn, `SELECT data FROM snapshots WHERE id=?`, id)
}

// ListSnapshots returns snapshots of a sandbox, newest first.
func (s *Store) ListSnapshots(ctx context.Context, sandboxID string) ([]Snapshot, error) {
	return listDocs[Snapshot](ctx, s.db, `SELECT data FROM snapshots WHERE sandbox_id=? ORDER BY created_at DESC, id DESC`, sandboxID)
}

// ListOrgSnapshots returns snapshots of every sandbox of an org, newest first.
func (s *Store) ListOrgSnapshots(ctx context.Context, orgID string, limit int) ([]Snapshot, error) {
	return listDocs[Snapshot](ctx, s.db, `SELECT data FROM snapshots WHERE json_extract(data,'$.orgId')=? ORDER BY created_at DESC LIMIT ?`, orgID, limit)
}

func (s *Store) DeleteSnapshot(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM snapshots WHERE id=?`, id)
	return err
}

func (s *Store) DeleteSandboxSnapshots(ctx context.Context, sandboxID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM snapshots WHERE sandbox_id=?`, sandboxID)
	return err
}

// ---------- saved snapshots and shares ----------

func (s *Store) PutSaved(ctx context.Context, sv *SavedSnapshot) error {
	d, err := enc(sv)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO saved_snapshots(id,org_id,name,created_at,data) VALUES(?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data`,
		sv.ID, sv.OrgID, sv.Name, ms(sv.CreatedAt), d)
	return wrapUnique(err)
}

func (s *Store) GetSaved(ctx context.Context, orgID, name string) (*SavedSnapshot, error) {
	var sv SavedSnapshot
	return &sv, getDoc(ctx, s.db, &sv, `SELECT data FROM saved_snapshots WHERE org_id=? AND name=?`, orgID, name)
}

func (s *Store) GetSavedByID(ctx context.Context, id string) (*SavedSnapshot, error) {
	var sv SavedSnapshot
	return &sv, getDoc(ctx, s.db, &sv, `SELECT data FROM saved_snapshots WHERE id=?`, id)
}

func (s *Store) ListSaved(ctx context.Context, orgID string) ([]SavedSnapshot, error) {
	return listDocs[SavedSnapshot](ctx, s.db, `SELECT data FROM saved_snapshots WHERE org_id=? ORDER BY created_at DESC`, orgID)
}

func (s *Store) DeleteSaved(ctx context.Context, id string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM shares WHERE saved_id=?`, id); err != nil {
		return err
	}
	return affected(s.db.ExecContext(ctx, `DELETE FROM saved_snapshots WHERE id=?`, id))
}

func (s *Store) PutShare(ctx context.Context, sh *Share) error {
	d, err := enc(sh)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO shares(id,saved_id,code_hash,created_at,data) VALUES(?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data`,
		sh.ID, sh.SavedID, sh.CodeHash, ms(sh.CreatedAt), d)
	return wrapUnique(err)
}

func (s *Store) GetShareByHash(ctx context.Context, hash string) (*Share, error) {
	var sh Share
	return &sh, getDoc(ctx, s.db, &sh, `SELECT data FROM shares WHERE code_hash=?`, hash)
}

func (s *Store) GetShare(ctx context.Context, id string) (*Share, error) {
	var sh Share
	return &sh, getDoc(ctx, s.db, &sh, `SELECT data FROM shares WHERE id=?`, id)
}

func (s *Store) ListShares(ctx context.Context, savedID string) ([]Share, error) {
	return listDocs[Share](ctx, s.db, `SELECT data FROM shares WHERE saved_id=? ORDER BY created_at DESC`, savedID)
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}
