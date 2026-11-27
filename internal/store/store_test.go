package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "ship.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestReopenKeepsSchema(t *testing.T) {
	p := filepath.Join(t.TempDir(), "ship.db")
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := s.CreateUser(ctx, &User{ID: "u1", Login: "alice", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	u, err := s.GetUserByLogin(ctx, "ALICE")
	if err != nil || u.ID != "u1" {
		t.Fatalf("%v %v", u, err)
	}
	if err := s.CreateUser(ctx, &User{ID: "u2", Login: "alice"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("want conflict, got %v", err)
	}
}

func TestSandboxPagingAndFilters(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	base := time.Now().Add(-time.Hour)
	for i := 0; i < 5; i++ {
		sb := &Sandbox{ID: "sb_" + string(rune('a'+i)), OrgID: "o1", CreatedByID: "u1", Name: "n" + string(rune('a'+i)),
			State: api.StateReady, Subdomain: "sub" + string(rune('a'+i)), CreatedAt: base.Add(time.Duration(i) * time.Minute),
			Labels: map[string]string{"env": map[bool]string{true: "ci", false: "dev"}[i%2 == 0]}, Visibility: "private"}
		if err := s.CreateSandbox(ctx, sb); err != nil {
			t.Fatal(err)
		}
	}
	page, next, err := s.ListSandboxes(ctx, SandboxFilter{OrgID: "o1", Limit: 2})
	if err != nil || len(page) != 2 || page[0].ID != "sb_e" || next == "" {
		t.Fatalf("page1 %v %q %v", ids(page), next, err)
	}
	c, _ := ParseCursor(next)
	page, next, _ = s.ListSandboxes(ctx, SandboxFilter{OrgID: "o1", Limit: 2, Cursor: c})
	if ids(page) != "sb_c,sb_b," {
		t.Fatalf("page2 %v", ids(page))
	}
	page, _, _ = s.ListSandboxes(ctx, SandboxFilter{OrgID: "o1", Labels: map[string]string{"env": "ci"}})
	if len(page) != 3 {
		t.Fatalf("labels %v", ids(page))
	}
	page, _, _ = s.ListSandboxes(ctx, SandboxFilter{OrgID: "o1", NamePrefix: "nd"})
	if ids(page) != "sb_d," {
		t.Fatalf("prefix %v", ids(page))
	}
	page, _, _ = s.ListSandboxes(ctx, SandboxFilter{OrgID: "o1", UserID: "u2"})
	if len(page) != 0 {
		t.Fatal("private sandboxes leaked")
	}
	n, _ := s.CountActive(ctx, "o1")
	if n != 5 {
		t.Fatal(n)
	}
}

func ids(l []Sandbox) string {
	s := ""
	for _, x := range l {
		s += x.ID + ","
	}
	return s
}

func TestEventsSeq(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		ev := &api.Event{Type: "sandbox.ready", Data: map[string]any{"i": i}}
		if err := s.AppendEvent(ctx, "sb1", ev); err != nil {
			t.Fatal(err)
		}
		if ev.Seq != int64(i+1) || ev.ID != EventID(int64(i+1)) {
			t.Fatalf("seq %d id %s", ev.Seq, ev.ID)
		}
	}
	s.AppendEvent(ctx, "sb1", &api.Event{Type: "turn.started"})
	evs, more, err := s.ListEvents(ctx, EventFilter{SandboxID: "sb1", After: 1, Types: []string{"sandbox.*"}})
	if err != nil || len(evs) != 2 || more {
		t.Fatalf("%v %v %v", evs, more, err)
	}
}

func TestUsageAndIdem(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	t0 := time.Now().Add(-10 * time.Minute)
	s.OpenUsage(ctx, UsageInterval{SandboxID: "sb", OrgID: "o", Type: "small", Price: 1, Start: t0})
	s.CloseUsage(ctx, "sb", t0.Add(time.Minute))
	s.OpenUsage(ctx, UsageInterval{SandboxID: "sb", OrgID: "o", Type: "small", Price: 1, Start: t0.Add(2 * time.Minute)})
	u, err := s.Usage(ctx, "o", "", t0.Add(-time.Hour), time.Now())
	if err != nil || len(u) != 2 || u[0].End == nil || u[1].End != nil {
		t.Fatalf("%+v %v", u, err)
	}
	r, err := s.IdemBegin(ctx, "o", "k", "fp")
	if r != nil || err != nil {
		t.Fatal(r, err)
	}
	s.IdemFinish(ctx, "o", "k", 201, []byte("{}"))
	r, err = s.IdemBegin(ctx, "o", "k", "fp")
	if err != nil || r == nil || r.Status != 201 {
		t.Fatal(r, err)
	}
}

func TestKVAndTouch(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	s.KVPut(ctx, "cred", "o1/anthropic", []byte("x"))
	s.KVPut(ctx, "cred", "o2/anthropic", []byte("y"))
	m, _ := s.KVList(ctx, "cred", "o1/")
	if len(m) != 1 || string(m["o1/anthropic"]) != "x" {
		t.Fatal(m)
	}
	k := &APIKey{ID: "k1", Hash: "h", UserID: "u", OrgID: "o", CreatedAt: time.Now()}
	s.PutAPIKey(ctx, k)
	s.TouchAPIKey(ctx, "k1", time.Now())
	s.TouchAPIKey(ctx, "k1", time.Now())
	got, err := s.GetAPIKeyByHash(ctx, "h")
	if err != nil || got.Requests != 2 || got.LastUsedAt == nil {
		t.Fatalf("%+v %v", got, err)
	}
}
