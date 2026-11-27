package credentials

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

func newSvc(t *testing.T) (*Service, *MemStore) {
	t.Helper()
	sealer, err := NewAESGCM(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	st := NewMemStore()
	return NewService(st, sealer), st
}

func TestSealerRoundTrip(t *testing.T) {
	s, err := NewAESGCMBase64(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.Seal([]byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(c, []byte("secret")) {
		t.Fatal("plaintext visible")
	}
	p, err := s.Open(c)
	if err != nil || string(p) != "secret" {
		t.Fatalf("open: %q %v", p, err)
	}
	c[len(c)-1] ^= 1
	if _, err := s.Open(c); err == nil {
		t.Fatal("tampered ciphertext opened")
	}
	if _, err := NewAESGCM([]byte("short")); err == nil {
		t.Fatal("short key accepted")
	}
}

func TestProfilesAndKeys(t *testing.T) {
	ctx := context.Background()
	s, st := newSvc(t)
	ps, err := s.List(ctx, "u1")
	if err != nil || len(ps) != 1 || !ps[0].IsDefault || ps[0].Name != "default" {
		t.Fatalf("default profile: %+v %v", ps, err)
	}
	if _, err := s.SetKey(ctx, "u1", "default", AnthropicAPIKey, api.ValueRequest{Value: "sk-ant-abcd1234"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetKey(ctx, "u1", "", ClaudeSubscription, api.ValueRequest{Value: "x"}); !IsCode(err, "not_an_api_key") {
		t.Fatalf("want not_an_api_key, got %v", err)
	}
	if _, err := s.SetKey(ctx, "u1", "", OpenAIAPIKey, api.ValueRequest{Value: "has space"}); !IsCode(err, "invalid_key") {
		t.Fatalf("want invalid_key, got %v", err)
	}
	if _, _, err := s.AddAccount(ctx, "u1", "", ClaudeSubscription, api.ValueRequest{Value: "sk-ant-oat01-zzzz"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetCustomAPI(ctx, "u1", "", "STRIPE_KEY", api.ValueRequest{Value: "sk_live_1", BaseURL: "https://api.stripe.com/v1/"}); err != nil {
		t.Fatal(err)
	}

	// secrets never stored in clear
	for _, b := range st.profiles {
		if bytes.Contains(b, []byte("sk-ant-abcd1234")) || bytes.Contains(b, []byte("sk_live_1")) {
			t.Fatal("secret stored in clear")
		}
	}

	ci, err := s.Create(ctx, "u1", api.CreateProfileRequest{Name: "ci", CopyFrom: "default"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ci.Connected, ",") != AnthropicAPIKey || len(ci.CustomAPIs) != 1 {
		t.Fatalf("copyFrom should copy keys and custom APIs only: %+v", ci)
	}
	if _, err := s.Create(ctx, "u1", api.CreateProfileRequest{Name: "ci"}); !IsCode(err, "name_taken") {
		t.Fatalf("want name_taken, got %v", err)
	}
	if err := s.Delete(ctx, "u1", "default", nil); !IsCode(err, "is_default") {
		t.Fatalf("want is_default, got %v", err)
	}
	if err := s.Delete(ctx, "u1", "ci", func(string) bool { return true }); !IsCode(err, "in_use") {
		t.Fatalf("want in_use, got %v", err)
	}
	yes := true
	if _, err := s.Update(ctx, "u1", "ci", api.UpdateProfileRequest{IsDefault: &yes}); err != nil {
		t.Fatal(err)
	}
	def, _ := s.Get(ctx, "u1", "default")
	if def.IsDefault {
		t.Fatal("old default still default")
	}
	if _, err := s.Get(ctx, "u2", ci.ID); !IsCode(err, "not_found") {
		t.Fatal("other owner can see profile")
	}

	snap, err := s.Snapshot(ctx, def.ID)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Keys[AnthropicAPIKey].Value != "sk-ant-abcd1234" || snap.Keys[ClaudeSubscription].Value != "sk-ant-oat01-zzzz" {
		t.Fatalf("snapshot: %+v", snap.Keys)
	}
	if len(snap.CustomAPIs) != 1 || snap.CustomAPIs[0].BaseURL != "https://api.stripe.com/v1" {
		t.Fatalf("custom: %+v", snap.CustomAPIs)
	}
}

func TestAccountsSwitchForgetFailover(t *testing.T) {
	ctx := context.Background()
	s, _ := newSvc(t)
	pid, _, err := s.AddAccount(ctx, "u", "", OpenAIAPIKey, api.ValueRequest{Value: "sk-one-1111"})
	if err != nil {
		t.Fatal(err)
	}
	_, accts, err := s.AddAccount(ctx, "u", "", OpenAIAPIKey, api.ValueRequest{Value: "sk-two-2222", KeepCurrent: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(accts) != 2 || !accts[0].Active || accts[1].Active || accts[1].Label != "…2222" {
		t.Fatalf("accounts: %+v", accts)
	}
	sec, _ := s.Active(ctx, pid, OpenAIAPIKey)
	if sec.Value != "sk-one-1111" {
		t.Fatalf("active: %+v", sec)
	}
	// failover moves to the next account and persists
	next, ok, err := s.Failover(ctx, pid, OpenAIAPIKey, sec.AccountID)
	if err != nil || !ok || next.Value != "sk-two-2222" {
		t.Fatalf("failover: %+v %v %v", next, ok, err)
	}
	// a second failover from the stale id returns the current one without moving
	again, ok, _ := s.Failover(ctx, pid, OpenAIAPIKey, sec.AccountID)
	if !ok || again.AccountID != next.AccountID {
		t.Fatal("stale failover moved the account")
	}
	if _, accts, err = s.SwitchAccount(ctx, "u", "", OpenAIAPIKey, "…1111"); err != nil || !accts[0].Active {
		t.Fatalf("switch by suffix: %+v %v", accts, err)
	}
	if _, accts, err = s.SwitchAccount(ctx, "u", "", OpenAIAPIKey, "2"); err != nil || !accts[1].Active {
		t.Fatalf("switch by index: %+v %v", accts, err)
	}
	_, accts, err = s.ForgetAccount(ctx, "u", "", OpenAIAPIKey, "2")
	if err != nil || len(accts) != 1 || !accts[0].Active {
		t.Fatalf("forget active: %+v %v", accts, err)
	}
	if _, ok, _ := s.Failover(ctx, pid, OpenAIAPIKey, accts[0].ID); ok {
		t.Fatal("failover with one account")
	}
	if _, accts, _ = s.ForgetAccount(ctx, "u", "", OpenAIAPIKey, "1"); len(accts) != 0 {
		t.Fatal("last account not removed")
	}
	if c, _ := s.Connected(ctx, pid); len(c) != 0 {
		t.Fatalf("still connected: %v", c)
	}
}

func TestCheckProvider(t *testing.T) {
	if err := CheckProvider("claude", []string{AnthropicAPIKey}, false); err != nil {
		t.Fatal(err)
	}
	err := CheckProvider("codex", []string{AnthropicAPIKey}, false)
	if !IsCode(err, "provider_not_configured") {
		t.Fatalf("want provider_not_configured, got %v", err)
	}
	if e := err.(*Error); e.Status != 409 || !strings.Contains(e.Message, "ChatGPT") {
		t.Fatalf("bad error: %+v", e)
	}
	if err := CheckProvider("kimi", []string{KimiSubscription}, true); !IsCode(err, "provider_not_configured") {
		t.Fatal("kimi sign-in must be withheld behind the proxy")
	}
	if err := CheckProvider("kimi", []string{KimiSubscription}, false); err != nil {
		t.Fatal(err)
	}
}

func TestValidation(t *testing.T) {
	for _, n := range []string{"OPENAI_THING", "FOO_BASE_URL", "lower", "1ABC", ""} {
		if ValidateCustomAPIName(n) == nil {
			t.Errorf("name %q accepted", n)
		}
	}
	if ValidateCustomAPIName("STRIPE_KEY") != nil {
		t.Error("STRIPE_KEY rejected")
	}
	for _, u := range []string{"http://api.x.com", "https://1.2.3.4", "https://localhost", "https://api.x.com:8443", "https://intranet"} {
		if _, err := ValidateBaseURL(u); err == nil {
			t.Errorf("base url %q accepted", u)
		}
	}
	if got, err := ValidateBaseURL("https://API.Stripe.com/v1/"); err != nil || got != "https://api.stripe.com/v1" {
		t.Errorf("base url: %q %v", got, err)
	}
	// ChatGPT label uses the email from the id token
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"me@work.dev"}`))
	if l := accountLabel(ChatGPTSubscription, `{"tokens":{"id_token":"h.`+payload+`.s"}}`); l != "me@work.dev" {
		t.Errorf("label %q", l)
	}
}

func TestProxySwitch(t *testing.T) {
	ctx := context.Background()
	s, _ := newSvc(t)
	p, _ := s.Proxy(ctx, "u")
	if p.Enabled {
		t.Fatal("proxy on by default")
	}
	p, _ = s.SetProxy(ctx, "u", true)
	if !p.Enabled || p.EnabledAt == nil {
		t.Fatalf("%+v", p)
	}
	p, _ = s.SetProxy(ctx, "u", false)
	if p.Enabled || p.EnabledAt != nil {
		t.Fatalf("%+v", p)
	}
}
