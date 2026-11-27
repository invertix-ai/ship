package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// ---------- environments ----------

func (s *Store) PutEnvironment(ctx context.Context, e *Environment) error {
	d, err := enc(e)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO environments(id,org_id,name,created_at,data) VALUES(?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET name=excluded.name, data=excluded.data`, e.ID, e.OrgID, e.Name, ms(e.CreatedAt), d)
	return wrapUnique(err)
}

func (s *Store) GetEnvironment(ctx context.Context, id string) (*Environment, error) {
	var e Environment
	return &e, getDoc(ctx, s.db, &e, `SELECT data FROM environments WHERE id=?`, id)
}

func (s *Store) GetEnvironmentByName(ctx context.Context, orgID, name string) (*Environment, error) {
	var e Environment
	return &e, getDoc(ctx, s.db, &e, `SELECT data FROM environments WHERE org_id=? AND name=?`, orgID, name)
}

func (s *Store) ListEnvironments(ctx context.Context, orgID string) ([]Environment, error) {
	return listDocs[Environment](ctx, s.db, `SELECT data FROM environments WHERE org_id=? ORDER BY created_at`, orgID)
}

func (s *Store) DeleteEnvironment(ctx context.Context, id string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM env_versions WHERE env_id=?`, id); err != nil {
		return err
	}
	return affected(s.db.ExecContext(ctx, `DELETE FROM environments WHERE id=?`, id))
}

func (s *Store) PutEnvVersion(ctx context.Context, v *EnvVersion) error {
	d, err := enc(v)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO env_versions(id,env_id,number,created_at,data) VALUES(?,?,?,?,?)`, v.ID, v.EnvID, v.Number, ms(v.CreatedAt), d)
	return wrapUnique(err)
}

func (s *Store) GetEnvVersion(ctx context.Context, envID string, number int) (*EnvVersion, error) {
	var v EnvVersion
	return &v, getDoc(ctx, s.db, &v, `SELECT data FROM env_versions WHERE env_id=? AND number=?`, envID, number)
}

// ---------- events ----------

// AppendEvent stores an event with the next per-sandbox sequence number and fills ev.Seq/ID.
func (s *Store) AppendEvent(ctx context.Context, sandboxID string, ev *api.Event) error {
	data, err := json.Marshal(ev.Data)
	if err != nil {
		return err
	}
	if ev.Timestamp == 0 {
		ev.Timestamp = time.Now().UnixMilli()
	}
	err = s.db.QueryRowContext(ctx, `INSERT INTO events(sandbox_id,seq,type,ts,prompt_id,conversation_id,data)
		SELECT ?, COALESCE(MAX(seq),0)+1, ?, ?, ?, ?, ? FROM events WHERE sandbox_id=? RETURNING seq`,
		sandboxID, ev.Type, ev.Timestamp, ev.TaskID, ev.ConversationID, string(data), sandboxID).Scan(&ev.Seq)
	if err != nil {
		return err
	}
	ev.ID = EventID(ev.Seq)
	return nil
}

func EventID(seq int64) string { return "evt_" + itoa(seq) }

type EventFilter struct {
	SandboxID      string
	Types          []string // exact types or "prefix.*"
	ConversationID string
	PromptID       string
	After          int64
	Limit          int
}

func (s *Store) ListEvents(ctx context.Context, f EventFilter) ([]api.Event, bool, error) {
	where := []string{"sandbox_id=?", "seq>?"}
	args := []any{f.SandboxID, f.After}
	if len(f.Types) > 0 {
		var ors []string
		for _, t := range f.Types {
			if p, ok := strings.CutSuffix(t, "*"); ok {
				ors = append(ors, `type LIKE ? ESCAPE '\'`)
				args = append(args, likePrefix(p))
			} else {
				ors = append(ors, "type=?")
				args = append(args, t)
			}
		}
		where = append(where, "("+strings.Join(ors, " OR ")+")")
	}
	if f.ConversationID != "" {
		where = append(where, "conversation_id=?")
		args = append(args, f.ConversationID)
	}
	if f.PromptID != "" {
		where = append(where, "prompt_id=?")
		args = append(args, f.PromptID)
	}
	limit := f.Limit
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	args = append(args, limit+1)
	rows, err := s.db.QueryContext(ctx, `SELECT seq,type,ts,prompt_id,conversation_id,data FROM events WHERE `+strings.Join(where, " AND ")+` ORDER BY seq LIMIT ?`, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []api.Event
	for rows.Next() {
		var ev api.Event
		var pid, cid sql.NullString
		var data string
		if err := rows.Scan(&ev.Seq, &ev.Type, &ev.Timestamp, &pid, &cid, &data); err != nil {
			return nil, false, err
		}
		ev.ID = EventID(ev.Seq)
		if pid.Valid {
			ev.TaskID = &pid.String
		}
		if cid.Valid {
			ev.ConversationID = &cid.String
		}
		_ = json.Unmarshal([]byte(data), &ev.Data)
		out = append(out, ev)
	}
	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	return out, more, rows.Err()
}

func (s *Store) DeleteEvents(ctx context.Context, sandboxID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM events WHERE sandbox_id=?`, sandboxID)
	return err
}

// ---------- command records ----------

func (s *Store) PutCommand(ctx context.Context, c *api.CommandRecord) error {
	d, err := enc(c)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO commands(id,sandbox_id,mode,started_at,data) VALUES(?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data`,
		c.CommandID, c.SandboxID, c.Mode, ms(c.StartedAt), d)
	return err
}

func (s *Store) GetCommand(ctx context.Context, sandboxID, id string) (*api.CommandRecord, error) {
	var c api.CommandRecord
	return &c, getDoc(ctx, s.db, &c, `SELECT data FROM commands WHERE id=? AND sandbox_id=?`, id, sandboxID)
}

// ListCommands returns command records newest first; cursor is the started_at|id of the last.
func (s *Store) ListCommands(ctx context.Context, sandboxID, mode, q string, limit int, cur Cursor) ([]api.CommandRecord, string, error) {
	where := []string{"sandbox_id=?"}
	args := []any{sandboxID}
	if mode != "" {
		where = append(where, "mode=?")
		args = append(args, mode)
	}
	if q != "" {
		where = append(where, `json_extract(data,'$.command') LIKE ? ESCAPE '\'`)
		args = append(args, "%"+strings.TrimSuffix(likePrefix(q), "%")+"%")
	}
	if cur.ID != "" {
		where = append(where, "(started_at < ? OR (started_at = ? AND id < ?))")
		args = append(args, cur.At, cur.At, cur.ID)
	}
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	args = append(args, limit+1)
	out, err := listDocs[api.CommandRecord](ctx, s.db, `SELECT data FROM commands WHERE `+strings.Join(where, " AND ")+` ORDER BY started_at DESC, id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		l := out[len(out)-1]
		next = Cursor{At: ms(l.StartedAt), ID: l.CommandID}.String()
	}
	return out, next, nil
}

func (s *Store) DeleteCommands(ctx context.Context, sandboxID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM commands WHERE sandbox_id=?`, sandboxID)
	return err
}

// ---------- usage + starts ----------

// OpenUsage starts a metering interval. Any open interval of the sandbox is closed first.
func (s *Store) OpenUsage(ctx context.Context, u UsageInterval) error {
	if err := s.CloseUsage(ctx, u.SandboxID, u.Start); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO usage(sandbox_id,org_id,type,price,start_at,end_at) VALUES(?,?,?,?,?,NULL)`,
		u.SandboxID, u.OrgID, u.Type, u.Price, ms(u.Start))
	return err
}

func (s *Store) CloseUsage(ctx context.Context, sandboxID string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE usage SET end_at=MAX(start_at, ?) WHERE sandbox_id=? AND end_at IS NULL`, ms(at), sandboxID)
	return err
}

// Usage returns intervals overlapping [since, until) for an org (sandboxID optional).
func (s *Store) Usage(ctx context.Context, orgID, sandboxID string, since, until time.Time) ([]UsageInterval, error) {
	q := `SELECT sandbox_id,org_id,type,price,start_at,end_at FROM usage WHERE start_at < ? AND (end_at IS NULL OR end_at > ?)`
	args := []any{ms(until), ms(since)}
	if orgID != "" {
		q += ` AND org_id=?`
		args = append(args, orgID)
	}
	if sandboxID != "" {
		q += ` AND sandbox_id=?`
		args = append(args, sandboxID)
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY start_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UsageInterval
	for rows.Next() {
		var u UsageInterval
		var start int64
		var end sql.NullInt64
		if err := rows.Scan(&u.SandboxID, &u.OrgID, &u.Type, &u.Price, &start, &end); err != nil {
			return nil, err
		}
		u.Start = fromMS(start)
		if end.Valid {
			t := fromMS(end.Int64)
			u.End = &t
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Store) RecordStart(ctx context.Context, orgID string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO starts(org_id,at) VALUES(?,?)`, orgID, ms(at))
	return err
}

// StartTimes returns start times of an org since t, oldest first.
func (s *Store) StartTimes(ctx context.Context, orgID string, since time.Time) ([]time.Time, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT at FROM starts WHERE org_id=? AND at>=? ORDER BY at`, orgID, ms(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []time.Time
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, fromMS(v))
	}
	return out, rows.Err()
}

func (s *Store) PruneStarts(ctx context.Context, before time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM starts WHERE at < ?`, ms(before))
	return err
}

// ---------- idempotency ----------

type IdemRecord struct {
	Fingerprint string
	Status      int // 0 while in progress
	Body        []byte
	CreatedAt   time.Time
}

// IdemBegin reserves key. It returns the existing record when the key was already used.
func (s *Store) IdemBegin(ctx context.Context, orgID, key, fingerprint string) (*IdemRecord, error) {
	_, err := s.db.ExecContext(ctx, `INSERT INTO idempotency(org_id,key,fingerprint,created_at,status,body) VALUES(?,?,?,?,0,NULL)`,
		orgID, key, fingerprint, ms(time.Now()))
	if err == nil {
		return nil, nil
	}
	if !isUnique(err) {
		return nil, err
	}
	var r IdemRecord
	var at int64
	err = s.db.QueryRowContext(ctx, `SELECT fingerprint,status,body,created_at FROM idempotency WHERE org_id=? AND key=?`, orgID, key).Scan(&r.Fingerprint, &r.Status, &r.Body, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrConflict
	}
	r.CreatedAt = fromMS(at)
	return &r, err
}

func (s *Store) IdemFinish(ctx context.Context, orgID, key string, status int, body []byte) error {
	_, err := s.db.ExecContext(ctx, `UPDATE idempotency SET status=?, body=? WHERE org_id=? AND key=?`, status, body, orgID, key)
	return err
}

func (s *Store) IdemDelete(ctx context.Context, orgID, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM idempotency WHERE org_id=? AND key=?`, orgID, key)
	return err
}

func (s *Store) IdemPrune(ctx context.Context, before time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM idempotency WHERE created_at < ?`, ms(before))
	return err
}

// ---------- webhooks + deliveries ----------

func (s *Store) PutWebhook(ctx context.Context, w *Webhook) error {
	d, err := enc(w)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO webhooks(id,org_id,created_at,data) VALUES(?,?,?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data`, w.ID, w.OrgID, ms(w.CreatedAt), d)
	return err
}

func (s *Store) GetWebhook(ctx context.Context, id string) (*Webhook, error) {
	var w Webhook
	return &w, getDoc(ctx, s.db, &w, `SELECT data FROM webhooks WHERE id=?`, id)
}

func (s *Store) ListWebhooks(ctx context.Context, orgID string) ([]Webhook, error) {
	return listDocs[Webhook](ctx, s.db, `SELECT data FROM webhooks WHERE org_id=? ORDER BY created_at`, orgID)
}

func (s *Store) DeleteWebhook(ctx context.Context, id string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM deliveries WHERE webhook_id=?`, id); err != nil {
		return err
	}
	return affected(s.db.ExecContext(ctx, `DELETE FROM webhooks WHERE id=?`, id))
}

func (s *Store) PutDelivery(ctx context.Context, d *Delivery) error {
	data, err := enc(d)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO deliveries(id,webhook_id,status,next_at,created_at,data) VALUES(?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET status=excluded.status, next_at=excluded.next_at, data=excluded.data`,
		d.ID, d.WebhookID, d.Status, ms(d.NextAt), ms(d.CreatedAt), data)
	return err
}

// DueDeliveries returns pending deliveries whose next attempt is due.
func (s *Store) DueDeliveries(ctx context.Context, now time.Time, limit int) ([]Delivery, error) {
	return listDocs[Delivery](ctx, s.db, `SELECT data FROM deliveries WHERE status='pending' AND next_at<=? ORDER BY next_at LIMIT ?`, ms(now), limit)
}

func (s *Store) ListDeliveries(ctx context.Context, webhookID string, limit int) ([]Delivery, error) {
	return listDocs[Delivery](ctx, s.db, `SELECT data FROM deliveries WHERE webhook_id=? ORDER BY created_at DESC LIMIT ?`, webhookID, limit)
}

func (s *Store) PruneDeliveries(ctx context.Context, before time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM deliveries WHERE status!='pending' AND created_at < ?`, ms(before))
	return err
}

// ---------- telemetry ----------

func (s *Store) PutTelemetry(ctx context.Context, t *Telemetry) error {
	d, err := enc(t)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO telemetry(org_id,data) VALUES(?,?) ON CONFLICT(org_id) DO UPDATE SET data=excluded.data`, t.OrgID, d)
	return err
}

func (s *Store) GetTelemetry(ctx context.Context, orgID string) (*Telemetry, error) {
	var t Telemetry
	return &t, getDoc(ctx, s.db, &t, `SELECT data FROM telemetry WHERE org_id=?`, orgID)
}

func (s *Store) DeleteTelemetry(ctx context.Context, orgID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM telemetry WHERE org_id=?`, orgID)
	return err
}

func (s *Store) ListTelemetry(ctx context.Context) ([]Telemetry, error) {
	return listDocs[Telemetry](ctx, s.db, `SELECT data FROM telemetry`)
}

// ---------- deletions ----------

func (s *Store) PutDeletion(ctx context.Context, d *Deletion) error {
	data, err := enc(d)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO deletions(id,target_id,status,requested_at,data) VALUES(?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET status=excluded.status, data=excluded.data`, d.ID, d.TargetID, d.Status, ms(d.RequestedAt), data)
	return err
}

func (s *Store) GetDeletion(ctx context.Context, id string) (*Deletion, error) {
	var d Deletion
	return &d, getDoc(ctx, s.db, &d, `SELECT data FROM deletions WHERE id=?`, id)
}

func (s *Store) PendingDeletions(ctx context.Context) ([]Deletion, error) {
	return listDocs[Deletion](ctx, s.db, `SELECT data FROM deletions WHERE status IN ('pending','processing') ORDER BY requested_at`)
}

func (s *Store) DeletionForTarget(ctx context.Context, targetID string) (*Deletion, error) {
	var d Deletion
	return &d, getDoc(ctx, s.db, &d, `SELECT data FROM deletions WHERE target_id=? ORDER BY requested_at DESC LIMIT 1`, targetID)
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
