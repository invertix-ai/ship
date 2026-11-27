// Package webhooks delivers signed lifecycle events to customer endpoints.
//
// Each POST carries headers Ship-Event, Ship-Delivery and
// Ship-Signature: t=<unix>,v1=<hex hmac-sha256(secret, "<t>.<body>")>. Failed deliveries are
// retried with exponential backoff for 24 hours.
package webhooks

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/VishiATChoudhary/ship/internal/store"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// Backoff is the wait before attempt n+1 (n starts at 1).
var Backoff = []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour}

// GiveUpAfter is how long a delivery is retried.
var GiveUpAfter = 24 * time.Hour

type Dispatcher struct {
	st     *store.Store
	secret func(*store.Webhook) string
	client *http.Client
	log    *slog.Logger
	now    func() time.Time
	kick   chan struct{}
	stop   chan struct{}
	wg     sync.WaitGroup
	once   sync.Once
}

func New(st *store.Store, secret func(*store.Webhook) string, log *slog.Logger) *Dispatcher {
	if log == nil {
		log = slog.Default()
	}
	return &Dispatcher{st: st, secret: secret, log: log, now: time.Now,
		client: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		kick:   make(chan struct{}, 1), stop: make(chan struct{})}
}

// Sign returns the Ship-Signature header value for body at time t.
func Sign(secret string, t time.Time, body []byte) string {
	ts := strconv.FormatInt(t.Unix(), 10)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(ts + "."))
	m.Write(body)
	return "t=" + ts + ",v1=" + hex.EncodeToString(m.Sum(nil))
}

// Verify checks a Ship-Signature header (tolerance bounds the timestamp age).
func Verify(secret, header string, body []byte, tolerance time.Duration, now time.Time) bool {
	var ts string
	var sigs []string
	for _, part := range strings.Split(header, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch k {
		case "t":
			ts = v
		case "v1":
			sigs = append(sigs, v)
		}
	}
	n, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return false
	}
	t := time.Unix(n, 0)
	if tolerance > 0 && (now.Sub(t) > tolerance || t.Sub(now) > tolerance) {
		return false
	}
	want := Sign(secret, t, body)
	_, wantSig, _ := strings.Cut(want, ",v1=")
	for _, s := range sigs {
		if hmac.Equal([]byte(s), []byte(wantSig)) {
			return true
		}
	}
	return false
}

func newID(prefix string) string {
	b := make([]byte, 10)
	rand.Read(b)
	return prefix + "_" + hex.EncodeToString(b)
}

// Notify queues a delivery to every webhook of the org subscribed to event.
func (d *Dispatcher) Notify(ctx context.Context, orgID, event string, sb api.Sandbox, data map[string]any) {
	hooks, err := d.st.ListWebhooks(context.WithoutCancel(ctx), orgID)
	if err != nil || len(hooks) == 0 {
		return
	}
	now := d.now().UTC()
	body, err := json.Marshal(api.WebhookDelivery{ID: newID("evt"), Type: event, CreatedAt: now, Sandbox: sb, Data: data})
	if err != nil {
		return
	}
	queued := false
	for _, h := range hooks {
		if len(h.Events) > 0 && !slices.Contains(h.Events, event) {
			continue
		}
		del := &store.Delivery{ID: newID("whd"), WebhookID: h.ID, Event: event, Body: string(body), Status: "pending", NextAt: now, CreatedAt: now}
		if err := d.st.PutDelivery(context.WithoutCancel(ctx), del); err != nil {
			d.log.Warn("queue webhook delivery", "webhook", h.ID, "err", err)
			continue
		}
		queued = true
	}
	if queued {
		select {
		case d.kick <- struct{}{}:
		default:
		}
	}
}

// Start runs the delivery worker until Close.
func (d *Dispatcher) Start() {
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-d.stop:
				return
			case <-t.C:
			case <-d.kick:
			}
			d.RunOnce(context.Background())
		}
	}()
}

func (d *Dispatcher) Close() {
	d.once.Do(func() { close(d.stop) })
	d.wg.Wait()
}

// RunOnce attempts every due delivery.
func (d *Dispatcher) RunOnce(ctx context.Context) {
	due, err := d.st.DueDeliveries(ctx, d.now(), 50)
	if err != nil {
		return
	}
	var wg sync.WaitGroup
	for i := range due {
		del := due[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			d.attempt(ctx, &del)
		}()
	}
	wg.Wait()
}

func (d *Dispatcher) attempt(ctx context.Context, del *store.Delivery) {
	h, err := d.st.GetWebhook(ctx, del.WebhookID)
	if err != nil {
		del.Status = "failed"
		del.LastError = "webhook deleted"
		_ = d.st.PutDelivery(ctx, del)
		return
	}
	del.Attempts++
	status, err := d.send(ctx, h, del)
	del.LastStatus = status
	if err == nil {
		del.Status, del.LastError = "delivered", ""
	} else {
		del.LastError = err.Error()
		if d.now().Sub(del.CreatedAt) > GiveUpAfter {
			del.Status = "failed"
		} else {
			i := min(del.Attempts-1, len(Backoff)-1)
			del.NextAt = d.now().Add(Backoff[i])
		}
		d.log.Info("webhook delivery failed", "webhook", h.ID, "event", del.Event, "attempt", del.Attempts, "err", err)
	}
	_ = d.st.PutDelivery(ctx, del)
}

func (d *Dispatcher) send(ctx context.Context, h *store.Webhook, del *store.Delivery) (int, error) {
	body := []byte(del.Body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "ship-webhooks/1")
	req.Header.Set("Ship-Event", del.Event)
	req.Header.Set("Ship-Delivery", del.ID)
	req.Header.Set("Ship-Signature", Sign(d.secret(h), d.now(), body))
	resp, err := d.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode/100 != 2 {
		return resp.StatusCode, fmt.Errorf("endpoint answered %d", resp.StatusCode)
	}
	return resp.StatusCode, nil
}
