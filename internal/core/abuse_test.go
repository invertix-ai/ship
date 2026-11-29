package core_test

import (
	"context"
	"testing"
	"time"

	"github.com/invertix-ai/ship/internal/config"
	"github.com/invertix-ai/ship/internal/core"
	"github.com/invertix-ai/ship/internal/core/coretest"
	"github.com/invertix-ai/ship/internal/store"
	"github.com/invertix-ai/ship/pkg/api"
)

// freeUser creates a user on the default (free) plan and returns its principal.
func freeUser(t *testing.T, e *coretest.Env, login string) *core.Principal {
	t.Helper()
	ctx := context.Background()
	if _, err := e.Core.CreateUser(ctx, core.CreateUserOptions{Login: login}); err != nil {
		t.Fatal(err)
	}
	key, err := e.Core.AdminCreateKey(ctx, login, "test", 0)
	if err != nil {
		t.Fatal(err)
	}
	p, err := e.Core.AuthenticateKey(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if p.Org.Plan != "free" {
		t.Fatalf("plan %q", p.Org.Plan)
	}
	return p
}

func createAs(t *testing.T, e *coretest.Env, p *core.Principal, req api.CreateSandboxRequest) (*store.Sandbox, error) {
	t.Helper()
	res, err := e.Core.Create(context.Background(), p, req, false, true)
	if err != nil {
		return nil, err
	}
	return res.Sandboxes[0], nil
}

func code(err error) string {
	if e := core.AsError(err); e != nil {
		return e.Code
	}
	return ""
}

func TestFreePlanEgressRestricted(t *testing.T) {
	e := coretest.New(t)
	ctx := context.Background()
	u := freeUser(t, e, "mallory")

	if _, err := createAs(t, e, u, api.CreateSandboxRequest{Network: &api.NetworkPolicyRequest{Mode: "open"}}); code(err) != "plan_egress_restricted" {
		t.Fatalf("open on free: %v", err)
	}
	if _, err := createAs(t, e, u, api.CreateSandboxRequest{Network: &api.NetworkPolicyRequest{Mode: "allow", Allow: []string{"0.0.0.0/0"}}}); code(err) != "plan_egress_restricted" {
		t.Fatalf("cidr on free: %v", err)
	}
	sb, err := createAs(t, e, u, api.CreateSandboxRequest{})
	if err != nil {
		t.Fatal(err)
	}
	st, _ := e.Store.GetSandbox(ctx, sb.ID)
	n := st.Network
	if n.Mode != "allow" || n.Source != "plan" || !has(n.Allow, "github.com") || !has(n.Allow, "registry.npmjs.org") || !has(n.Allow, "ship.test") || !has(n.Allow, "*.on.ship.test") {
		t.Fatalf("default free policy %+v", n)
	}
	// The applied policy on the host is the clamped one.
	if got := e.Driver.Policies[sb.ID]; got.Mode != "allow" {
		t.Fatalf("driver got %+v", got)
	}
	// Users may add domains, not IPs, and not open mode.
	if _, err := e.Core.SetNetwork(ctx, u, sb.ID, api.NetworkPolicyRequest{Mode: "allow", Allow: []string{"example.com"}}); err != nil {
		t.Fatal(err)
	}
	st, _ = e.Store.GetSandbox(ctx, sb.ID)
	if !has(st.Network.Allow, "example.com") || !has(st.Network.Allow, "github.com") {
		t.Fatalf("after adding a domain %+v", st.Network.Allow)
	}
	if _, err := e.Core.SetNetwork(ctx, u, sb.ID, api.NetworkPolicyRequest{Mode: "open"}); code(err) != "plan_egress_restricted" {
		t.Fatalf("set open: %v", err)
	}
	if _, err := e.Core.SetNetwork(ctx, u, sb.ID, api.NetworkPolicyRequest{Allow: []string{"1.2.3.4"}}); code(err) != "plan_egress_restricted" {
		t.Fatalf("set ip: %v", err)
	}
	// Deny stays deny.
	if _, err := e.Core.SetNetwork(ctx, u, sb.ID, api.NetworkPolicyRequest{Mode: "deny"}); err != nil {
		t.Fatal(err)
	}
	if st, _ = e.Store.GetSandbox(ctx, sb.ID); st.Network.Mode != "deny" {
		t.Fatalf("deny became %s", st.Network.Mode)
	}
	// An environment cannot open it either.
	env, err := e.Core.CreateEnvironment(ctx, u, "x")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Core.UpdateEnvironment(ctx, u, env.ID, api.UpdateEnvironmentRequest{Network: &api.NetworkPolicyRequest{Mode: "open"}}); code(err) != "plan_egress_restricted" {
		t.Fatalf("env open: %v", err)
	}
	// Admin (unlimited plan) is not restricted.
	asb := create(t, e, api.CreateSandboxRequest{Network: &api.NetworkPolicyRequest{Mode: "open"}})
	if st, _ := e.Store.GetSandbox(ctx, asb); st.Network.Mode != "open" {
		t.Fatalf("admin policy %+v", st.Network)
	}
}

func TestCPUGuardStopsSustainedFullLoad(t *testing.T) {
	e := coretest.New(t)
	ctx := context.Background()
	u := freeUser(t, e, "miner")
	busy, err := createAs(t, e, u, api.CreateSandboxRequest{})
	if err != nil {
		t.Fatal(err)
	}
	half, err := createAs(t, e, u, api.CreateSandboxRequest{})
	if err != nil {
		t.Fatal(err)
	}
	admin := create(t, e, api.CreateSandboxRequest{})
	vcpu := time.Duration(e.Config.Sizes[busy.Type].VCPU)
	if vcpu == 0 {
		t.Fatal("no vcpu")
	}

	// 10 minutes in, all at full load: not enough history, nothing stops.
	var used, usedHalf time.Duration
	step := func(d time.Duration) {
		e.Advance(d)
		used += d * vcpu * 98 / 100
		usedHalf += d * vcpu / 2
		e.Driver.SetCPU(busy.ID, used)
		e.Driver.SetCPU(half.ID, usedHalf)
		e.Driver.SetCPU(admin, used)
		e.Core.RunCPUGuard(ctx)
	}
	e.Core.RunCPUGuard(ctx) // base samples at 0
	for range 10 {
		step(time.Minute)
	}
	if st, _ := e.Store.GetSandbox(ctx, busy.ID); !st.State.Live() {
		t.Fatalf("stopped after 10 min: %s", st.State)
	}
	for range 21 {
		step(time.Minute)
	}
	sb := e.WaitState(t, busy.ID, "archived")
	if sb.LastStop == nil {
		t.Fatal("no stop record")
	}
	evs, _, err := e.Core.Events(ctx, storeFilter(busy.ID))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range evs {
		if ev.Type == "sandbox.cpu_guard" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no sandbox.cpu_guard event in %v", evs)
	}
	if st, _ := e.Store.GetSandbox(ctx, half.ID); !st.State.Live() {
		t.Fatalf("50%% load stopped: %s", st.State)
	}
	if st, _ := e.Store.GetSandbox(ctx, admin); !st.State.Live() {
		t.Fatalf("unlimited plan stopped: %s", st.State)
	}
}

func has(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func TestSuspendStopsAndBlocks(t *testing.T) {
	e := coretest.New(t)
	ctx := context.Background()
	u := freeUser(t, e, "spammer")
	sb, err := createAs(t, e, u, api.CreateSandboxRequest{})
	if err != nil {
		t.Fatal(err)
	}
	org, err := e.Core.OrgForLogin(ctx, "spammer")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Core.SuspendOrg(ctx, org.ID, "port scan report", true); err != nil {
		t.Fatal(err)
	}
	e.Core.RunReconcile(ctx)
	e.WaitState(t, sb.ID, "archived")
	u = reauth(t, e, u)
	if _, err := createAs(t, e, u, api.CreateSandboxRequest{}); code(err) != "account_suspended" {
		t.Fatalf("create while suspended: %v", err)
	}
	if _, err := e.Core.Resume(ctx, u, sb.ID, api.ResumeRequest{}, true); code(err) != "account_suspended" {
		t.Fatalf("resume while suspended: %v", err)
	}
	if _, err := e.Core.SuspendOrg(ctx, org.ID, "", false); err != nil {
		t.Fatal(err)
	}
	u = reauth(t, e, u)
	if _, err := e.Core.Resume(ctx, u, sb.ID, api.ResumeRequest{}, true); err != nil {
		t.Fatalf("resume after unsuspend: %v", err)
	}
	// set-plan lifts the free plan's network restriction.
	if _, err := e.Core.SetOrgPlan(ctx, org.ID, "pro"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Core.SetOrgPlan(ctx, org.ID, "nope"); err == nil {
		t.Fatal("unknown plan accepted")
	}
	u = reauth(t, e, u)
	if _, err := createAs(t, e, u, api.CreateSandboxRequest{Network: &api.NetworkPolicyRequest{Mode: "open"}}); err != nil {
		t.Fatalf("open on pro: %v", err)
	}
}

// reauth reloads the principal (its org) as a new request would.
func reauth(t *testing.T, e *coretest.Env, p *core.Principal) *core.Principal {
	t.Helper()
	key, err := e.Core.AdminCreateKey(context.Background(), p.User.Login, "re", 0)
	if err != nil {
		t.Fatal(err)
	}
	np, err := e.Core.AuthenticateKey(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	return np
}

func TestEmailDomainPlan(t *testing.T) {
	e := coretest.New(t, func(c *config.Config) {
		c.AllowedEmailDomains = []string{"invertix.ai"}
		c.EmailDomainPlans = map[string]string{"invertix.ai": "unlimited"}
	})
	ctx := context.Background()
	staff := core.GoogleIdentity{Email: "ada@invertix.ai", EmailVerified: true, HostedDomain: "invertix.ai", Name: "Ada"}
	u, _, err := e.Core.GoogleSignIn(ctx, staff)
	if err != nil {
		t.Fatal(err)
	}
	org, _ := e.Store.GetOrg(ctx, u.PersonalOrgID)
	if org.Plan != "unlimited" {
		t.Fatalf("staff plan %q", org.Plan)
	}
	p := reauth(t, e, &core.Principal{User: u})
	sb, err := createAs(t, e, p, api.CreateSandboxRequest{Network: &api.NetworkPolicyRequest{Mode: "open"}})
	if err != nil {
		t.Fatalf("open network for staff: %v", err)
	}
	if st, _ := e.Store.GetSandbox(ctx, sb.ID); st.Network.Mode != "open" {
		t.Fatalf("staff policy %+v", st.Network)
	}
	// An existing account on the default plan is upgraded at its next sign-in.
	org.Plan = "free"
	_ = e.Store.PutOrg(ctx, org)
	if _, _, err := e.Core.GoogleSignIn(ctx, staff); err != nil {
		t.Fatal(err)
	}
	if org, _ = e.Store.GetOrg(ctx, u.PersonalOrgID); org.Plan != "unlimited" {
		t.Fatalf("not upgraded at sign-in: %q", org.Plan)
	}
	// An explicit admin choice other than the default plan is kept.
	_, _ = e.Core.SetOrgPlan(ctx, org.ID, "pro")
	_, _, _ = e.Core.GoogleSignIn(ctx, staff)
	if org, _ = e.Store.GetOrg(ctx, u.PersonalOrgID); org.Plan != "pro" {
		t.Fatalf("admin plan overwritten: %q", org.Plan)
	}
	// Without the Workspace claim (a consumer account with that address) no plan applies.
	e2 := coretest.New(t, func(c *config.Config) {
		c.OpenSignup = true
		c.EmailDomainPlans = map[string]string{"invertix.ai": "unlimited"}
	})
	u2, _, err := e2.Core.GoogleSignIn(ctx, core.GoogleIdentity{Email: "eve@invertix.ai", EmailVerified: true})
	if err != nil {
		t.Fatal(err)
	}
	if o, _ := e2.Store.GetOrg(ctx, u2.PersonalOrgID); o.Plan != "free" {
		t.Fatalf("plan without hd claim: %q", o.Plan)
	}
}
