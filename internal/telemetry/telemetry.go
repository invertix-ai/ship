// Package telemetry exports sandbox metrics and lifecycle events to a customer's OTLP/HTTP
// collector (JSON encoding): metrics to <endpoint>/v1/metrics every 60 s, lifecycle events
// as logs to <endpoint>/v1/logs.
package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/VishiATChoudhary/ship/internal/core"
	"github.com/VishiATChoudhary/ship/internal/store"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

type Exporter struct {
	c        *core.Core
	client   *http.Client
	log      *slog.Logger
	interval time.Duration

	mu   sync.Mutex
	logs map[string][]logRecord // org -> pending lifecycle logs
	stop chan struct{}
	wg   sync.WaitGroup
	once sync.Once
}

func New(c *core.Core, log *slog.Logger) *Exporter {
	if log == nil {
		log = slog.Default()
	}
	e := &Exporter{c: c, client: &http.Client{Timeout: 15 * time.Second}, log: log, interval: 60 * time.Second,
		logs: map[string][]logRecord{}, stop: make(chan struct{})}
	c.AddEventListener(e.onEvent)
	return e
}

func (e *Exporter) onEvent(orgID, sandboxID string, ev api.Event) {
	if orgID == "" || !strings.HasPrefix(ev.Type, "sandbox.") {
		return
	}
	attrs := []kv{str("sandbox.id", sandboxID), str("event.type", ev.Type)}
	for k, v := range ev.Data {
		attrs = append(attrs, str("event."+k, fmt.Sprint(v)))
	}
	sev := "INFO"
	if ev.Type == "sandbox.error" || ev.Type == "sandbox.degraded" {
		sev = "WARN"
	}
	e.mu.Lock()
	if len(e.logs[orgID]) < 10000 {
		e.logs[orgID] = append(e.logs[orgID], logRecord{TimeUnixNano: nanos(time.UnixMilli(ev.Timestamp)), SeverityText: sev,
			Body: anyValue{StringValue: &ev.Type}, Attributes: attrs})
	}
	e.mu.Unlock()
}

func (e *Exporter) Start() {
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		t := time.NewTicker(e.interval)
		defer t.Stop()
		for {
			select {
			case <-e.stop:
				return
			case <-t.C:
				e.ExportAll(context.Background())
			}
		}
	}()
}

func (e *Exporter) Close() {
	e.once.Do(func() { close(e.stop) })
	e.wg.Wait()
}

// ExportAll exports every configured org once.
func (e *Exporter) ExportAll(ctx context.Context) {
	cfgs, err := e.c.Store().ListTelemetry(ctx)
	if err != nil {
		return
	}
	for i := range cfgs {
		t := cfgs[i]
		status, err := e.exportOrg(ctx, &t)
		now := time.Now().UTC()
		if err != nil {
			msg := err.Error()
			t.LastError, t.LastErrorAt = msg, &now
			if status != 0 {
				s := status
				t.LastStatus = &s
			}
			e.log.Info("telemetry export failed", "org", t.OrgID, "err", err)
		} else {
			t.LastExportAt, t.LastError, t.LastStatus = &now, "", nil
		}
		_ = e.c.Store().PutTelemetry(ctx, &t)
	}
}

func (e *Exporter) exportOrg(ctx context.Context, t *store.Telemetry) (int, error) {
	org, err := e.c.Store().GetOrg(ctx, t.OrgID)
	if err != nil {
		return 0, err
	}
	metrics := e.collect(ctx, org)
	headers := e.c.TelemetryHeaders(t)
	if st, err := e.post(ctx, t.Endpoint+"/v1/metrics", headers, metricsPayload(metrics)); err != nil {
		return st, err
	}
	e.mu.Lock()
	logs := e.logs[t.OrgID]
	delete(e.logs, t.OrgID)
	e.mu.Unlock()
	if len(logs) > 0 {
		if st, err := e.post(ctx, t.Endpoint+"/v1/logs", headers, logsPayload(logs)); err != nil {
			return st, err
		}
	}
	return 200, nil
}

// collect gathers account gauges and per-sandbox guest metrics.
func (e *Exporter) collect(ctx context.Context, org *store.Org) []metric {
	now := nanos(time.Now())
	live := []string{string(api.StateReady), string(api.StateIdle), string(api.StateRunning)}
	sbs, _, _ := e.c.Store().ListSandboxes(ctx, store.SandboxFilter{OrgID: org.ID, States: live})
	all, _, _ := e.c.Store().ListSandboxes(ctx, store.SandboxFilter{OrgID: org.ID})
	g := func(name, unit string, v float64, attrs ...kv) metric {
		return metric{Name: name, Unit: unit, Gauge: &gauge{DataPoints: []point{{TimeUnixNano: now, AsDouble: v, Attributes: attrs}}}}
	}
	out := []metric{
		g("ship.account.sandboxes.active", "{sandbox}", float64(len(sbs))),
		g("ship.account.sandboxes.total", "{sandbox}", float64(len(all))),
	}
	if org.MonitoringOff {
		return out
	}
	for i := range sbs {
		sb := &sbs[i]
		if !sb.Monitoring {
			continue
		}
		cl, err := e.c.AgentClient(ctx, sb.ID)
		if err != nil {
			continue
		}
		mctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		m, err := cl.Metrics(mctx)
		cancel()
		if err != nil {
			continue
		}
		a := []kv{str("sandbox.id", sb.ID), str("sandbox.name", sb.Name), str("sandbox.type", sb.Type)}
		out = append(out,
			g("ship.sandbox.cpu.utilization", "%", m.CPUPercent, a...),
			g("ship.sandbox.load.1m", "1", m.LoadAvg1, a...),
			g("ship.sandbox.memory.used", "MiBy", m.MemUsedMB, a...),
			g("ship.sandbox.memory.total", "MiBy", m.MemTotalMB, a...),
			g("ship.sandbox.disk.used", "GiBy", m.DiskUsedGB, a...),
			g("ship.sandbox.disk.total", "GiBy", m.DiskTotalGB, a...),
			g("ship.sandbox.network.rx", "By", float64(m.NetRxBytes), a...),
			g("ship.sandbox.network.tx", "By", float64(m.NetTxBytes), a...),
			g("ship.sandbox.processes", "{process}", float64(m.Processes), a...),
		)
	}
	return out
}

func (e *Exporter) post(ctx context.Context, url string, headers map[string]string, body []byte) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 != 2 {
		return resp.StatusCode, fmt.Errorf("collector answered %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return resp.StatusCode, nil
}

// Test sends one gauge to the collector and reports the result (PUT /telemetry).
func (e *Exporter) Test(ctx context.Context, t *store.Telemetry) (ok bool, status *int, message *string) {
	m := []metric{{Name: "ship.telemetry.test", Unit: "1", Gauge: &gauge{DataPoints: []point{{TimeUnixNano: nanos(time.Now()), AsDouble: 1}}}}}
	st, err := e.post(ctx, t.Endpoint+"/v1/metrics", e.c.TelemetryHeaders(t), metricsPayload(m))
	if st != 0 {
		status = &st
	}
	if err != nil {
		msg := err.Error()
		return false, status, &msg
	}
	return true, status, nil
}

// ---------- OTLP JSON ----------

type kv struct {
	Key   string   `json:"key"`
	Value anyValue `json:"value"`
}

type anyValue struct {
	StringValue *string `json:"stringValue,omitempty"`
}

func str(k, v string) kv { return kv{Key: k, Value: anyValue{StringValue: &v}} }

func nanos(t time.Time) string { return strconv.FormatInt(t.UnixNano(), 10) }

type point struct {
	TimeUnixNano string  `json:"timeUnixNano"`
	AsDouble     float64 `json:"asDouble"`
	Attributes   []kv    `json:"attributes,omitempty"`
}

type gauge struct {
	DataPoints []point `json:"dataPoints"`
}

type metric struct {
	Name  string `json:"name"`
	Unit  string `json:"unit,omitempty"`
	Gauge *gauge `json:"gauge,omitempty"`
}

type logRecord struct {
	TimeUnixNano string   `json:"timeUnixNano"`
	SeverityText string   `json:"severityText"`
	Body         anyValue `json:"body"`
	Attributes   []kv     `json:"attributes,omitempty"`
}

func resource() map[string]any {
	return map[string]any{"attributes": []kv{str("service.name", "ship"), str("service.namespace", "ship")}}
}

func metricsPayload(ms []metric) []byte {
	b, _ := json.Marshal(map[string]any{"resourceMetrics": []any{map[string]any{
		"resource":     resource(),
		"scopeMetrics": []any{map[string]any{"scope": map[string]string{"name": "ship"}, "metrics": ms}},
	}}})
	return b
}

func logsPayload(ls []logRecord) []byte {
	b, _ := json.Marshal(map[string]any{"resourceLogs": []any{map[string]any{
		"resource":  resource(),
		"scopeLogs": []any{map[string]any{"scope": map[string]string{"name": "ship"}, "logRecords": ls}},
	}}})
	return b
}
