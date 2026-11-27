package webhooks

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VishiATChoudhary/ship/internal/store"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

func TestSignVerify(t *testing.T) {
	now := time.Now()
	h := Sign("whsec_x", now, []byte(`{"a":1}`))
	if !Verify("whsec_x", h, []byte(`{"a":1}`), time.Minute, now) {
		t.Fatal("verify failed")
	}
	if Verify("whsec_y", h, []byte(`{"a":1}`), time.Minute, now) || Verify("whsec_x", h, []byte(`{}`), time.Minute, now) {
		t.Fatal("bad signature accepted")
	}
	if Verify("whsec_x", h, []byte(`{"a":1}`), time.Minute, now.Add(time.Hour)) {
		t.Fatal("stale signature accepted")
	}
}

func TestDeliverAndRetry(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var calls atomic.Int32
	var gotSig, gotEvent string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(500)
			return
		}
		gotSig, gotEvent = r.Header.Get("Ship-Signature"), r.Header.Get("Ship-Event")
		gotBody, _ = io.ReadAll(r.Body)
	}))
	defer srv.Close()
	ctx := context.Background()
	st.PutWebhook(ctx, &store.Webhook{ID: "wh1", OrgID: "o1", URL: srv.URL, Events: []string{"sandbox.ready"}, CreatedAt: time.Now()})
	st.PutWebhook(ctx, &store.Webhook{ID: "wh2", OrgID: "o1", URL: srv.URL, Events: []string{"sandbox.error"}, CreatedAt: time.Now()})
	d := New(st, func(*store.Webhook) string { return "whsec_test" }, nil)
	clock := time.Now()
	d.now = func() time.Time { return clock }
	d.Notify(ctx, "o1", "sandbox.ready", api.Sandbox{ID: "sb_1"}, map[string]any{"x": 1})
	d.RunOnce(ctx)
	if calls.Load() != 1 {
		t.Fatalf("calls %d", calls.Load())
	}
	d.RunOnce(ctx) // not due yet
	if calls.Load() != 1 {
		t.Fatal("retried too early")
	}
	clock = clock.Add(31 * time.Second)
	d.RunOnce(ctx)
	if calls.Load() != 2 || gotEvent != "sandbox.ready" {
		t.Fatalf("calls %d event %q", calls.Load(), gotEvent)
	}
	if !Verify("whsec_test", gotSig, gotBody, time.Minute, clock) {
		t.Fatal("signature does not verify")
	}
	ds, _ := st.ListDeliveries(ctx, "wh1", 10)
	if len(ds) != 1 || ds[0].Status != "delivered" || ds[0].Attempts != 2 {
		t.Fatalf("%+v", ds)
	}
	if ds2, _ := st.ListDeliveries(ctx, "wh2", 10); len(ds2) != 0 {
		t.Fatal("unsubscribed webhook got a delivery")
	}
}
