package telemetry_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/VishiATChoudhary/ship/internal/core/coretest"
	"github.com/VishiATChoudhary/ship/internal/telemetry"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

func TestExport(t *testing.T) {
	e := coretest.New(t)
	ctx := context.Background()
	var mu sync.Mutex
	got := map[string]string{}
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got[r.URL.Path] += string(b)
		auth = r.Header.Get("Authorization")
		mu.Unlock()
	}))
	defer srv.Close()
	ex := telemetry.New(e.Core, nil)
	cfg, err := e.Core.SetTelemetry(ctx, e.Admin, api.TelemetryRequest{Endpoint: srv.URL, Headers: map[string]string{"Authorization": "Bearer x"}})
	if err != nil {
		t.Fatal(err)
	}
	if ok, _, msg := ex.Test(ctx, cfg); !ok {
		t.Fatalf("test export: %v", *msg)
	}
	res, err := e.Core.Create(ctx, e.Admin, api.CreateSandboxRequest{}, false, true)
	if err != nil || res.Sandboxes[0].State != api.StateReady {
		t.Fatal(err)
	}
	ex.ExportAll(ctx)
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(got["/v1/metrics"], "ship.sandbox.cpu.utilization") || auth != "Bearer x" {
		t.Fatalf("metrics %s", got["/v1/metrics"])
	}
	var logs map[string]any
	if err := json.Unmarshal([]byte(got["/v1/logs"]), &logs); err != nil || !strings.Contains(got["/v1/logs"], "sandbox.ready") {
		t.Fatalf("logs %s", got["/v1/logs"])
	}
	tc, _ := e.Store.GetTelemetry(ctx, e.Admin.OrgID())
	if tc.LastExportAt == nil {
		t.Fatal("last export not recorded")
	}
}
