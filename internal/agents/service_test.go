package agents

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

func claudeScript(sid string, expectSteer bool) script {
	return func(p *fakeProc) {
		first, _ := p.readStdin(2 * time.Second)
		p.line(`{"type":"system","subtype":"init","session_id":"` + sid + `"}`)
		p.line(strings.TrimSpace(first)) // --replay-user-messages echo
		p.line(`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"hmm"},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}]}}`)
		p.line(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"a.txt"}]}}`)
		if expectSteer {
			if s, ok := p.readStdin(3 * time.Second); ok {
				p.line(strings.TrimSpace(s))
				p.line(`{"type":"assistant","message":{"content":[{"type":"text","text":"steered"}]}}`)
			}
		}
		p.line(`{"type":"assistant","message":{"content":[{"type":"text","text":"done"}]}}`)
		p.line(`{"type":"result","subtype":"success","is_error":false,"result":"done","usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":3,"cache_creation_input_tokens":2},"total_cost_usd":0.01}`)
		p.waitClosed(3 * time.Second)
		p.exit(0)
	}
}

func codexBlocking(p *fakeProc) {
	p.readStdin(time.Second)
	p.line(`{"type":"thread.started","thread_id":"thr-1"}`)
	p.line(`{"type":"item.started","item":{"id":"i1","type":"command_execution","command":"sleep 100","status":"in_progress"}}`)
	<-p.signals
	p.exit(130)
}

func codexDone(p *fakeProc) {
	in, _ := p.readStdin(time.Second)
	p.line(`{"type":"thread.started","thread_id":"thr-1"}`)
	b, _ := json.Marshal(map[string]any{"type": "item.completed", "item": map[string]any{"id": "i2", "type": "agent_message", "text": "ok: " + in}})
	p.line(string(b))
	p.line(`{"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":40,"output_tokens":7}}`)
	p.exit(0)
}

func TestPromptClaudeFlowAndResume(t *testing.T) {
	e := newEnv(t, Config{}, claudeScript("sess-1", false), claudeScript("sess-1", false))
	ctx := context.Background()
	run, err := e.svc.Prompt(ctx, "sb1", api.PromptRequest{Provider: "claude-code", Prompt: "list files"})
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != StatusQueued || run.Provider != "claude" || *run.Model != "claude-sonnet-5-5" {
		t.Fatalf("run %+v", run)
	}
	fin := e.wait(run.PromptID)
	if fin.Status != StatusFinished || *fin.Result != "done" || fin.Usage.InputTokens != 10 || fin.Usage.CacheWriteTokens != 2 {
		t.Fatalf("finished run %+v usage %+v", fin, fin.Usage)
	}
	types := e.types(run.PromptID)
	if !hasSeq(types, "prompt.queued", "turn.started", "reasoning", "tool.call", "tool.result", "message", "turn.completed") {
		t.Fatalf("events %s", joined(types))
	}
	if strings.Count(joined(types), "turn.completed") != 1 {
		t.Fatalf("one terminal event expected: %s", joined(types))
	}
	call := e.eventsOf(run.PromptID, "tool.call")[0]
	if call.Data["name"] != "Bash" || call.Data["provider"] != "claude" || *call.ConversationID != *run.ConversationID {
		t.Fatalf("tool.call %+v", call)
	}
	ex := e.guest.execsSnapshot()[0]
	if !strings.Contains(ex.Command, "--session-id") || ex.Cwd != "/home/user/repo" || ex.Env["FROM_HOST"] != "1" ||
		ex.Env["IS_SANDBOX"] != "1" || !ex.KeepStdin || ex.User != "user" || !ex.Detached {
		t.Fatalf("exec %+v", ex)
	}

	// The next prompt continues the same conversation and resumes the native session.
	run2, err := e.svc.Prompt(ctx, "sb1", api.PromptRequest{Prompt: "now add tests"})
	if err != nil {
		t.Fatal(err)
	}
	if *run2.ConversationID != *run.ConversationID {
		t.Fatal("bare prompt did not continue the current conversation")
	}
	e.wait(run2.PromptID)
	if ex := e.guest.execsSnapshot()[1]; !strings.Contains(ex.Command, "--resume sess-1") {
		t.Fatalf("second exec did not resume: %s", ex.Command)
	}
	cl, _ := e.svc.Conversations(ctx, "sb1")
	if len(cl.Conversations) != 1 || cl.Conversations[0].Prompts != 2 || !cl.Conversations[0].Current || *cl.Conversations[0].LastHarness != "claude" {
		t.Fatalf("conversations %+v", cl.Conversations)
	}
	for i := 0; i < 200 && e.svc.Running("sb1"); i++ { // the slot is released just after the run is saved
		time.Sleep(5 * time.Millisecond)
	}
	e.host.mu.Lock()
	defer e.host.mu.Unlock()
	if len(e.host.running) < 2 || !e.host.running[0] || e.host.running[len(e.host.running)-1] || e.host.keepAlive == 0 {
		t.Fatalf("running %v keepAlive %d", e.host.running, e.host.keepAlive)
	}
}

func waitEvent(t *testing.T, e *env, promptID, typ string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(e.eventsOf(promptID, typ)) > 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no %s event", typ)
}

func TestNativeSteerClaude(t *testing.T) {
	e := newEnv(t, Config{}, claudeScript("sess-9", true))
	ctx := context.Background()
	if _, err := e.svc.Steer(ctx, "sb1", api.SteerRequest{Message: "x"}); !IsCode(err, "no_running_turn") {
		t.Fatalf("want no_running_turn, got %v", err)
	}
	run, _ := e.svc.Prompt(ctx, "sb1", api.PromptRequest{Provider: "claude", Prompt: "refactor"})
	waitEvent(t, e, run.PromptID, "tool.result")
	resp, err := e.svc.Steer(ctx, "sb1", api.SteerRequest{Message: "skip integration tests", Conversation: run.ConversationID})
	if err != nil || !resp.Native || resp.Mode != "native" || resp.PromptID != run.PromptID {
		t.Fatalf("steer %+v %v", resp, err)
	}
	fin := e.wait(run.PromptID)
	if fin.Status != StatusFinished {
		t.Fatalf("run %+v", fin)
	}
	msgs := e.eventsOf(run.PromptID, "message")
	if len(msgs) != 2 || msgs[0].Data["text"] != "steered" {
		t.Fatalf("messages %+v", msgs)
	}
	if len(e.guest.execsSnapshot()) != 1 {
		t.Fatal("native steer must not restart the harness")
	}
	if !hasSeq(e.types(run.PromptID), "steer.accepted", "turn.completed") {
		t.Fatal(e.types(run.PromptID))
	}
}

func TestFallbackSteerCodex(t *testing.T) {
	e := newEnv(t, Config{}, codexBlocking, codexDone)
	ctx := context.Background()
	run, _ := e.svc.Prompt(ctx, "sb1", api.PromptRequest{Provider: "codex", Prompt: "run the suite"})
	waitEvent(t, e, run.PromptID, "tool.call")
	resp, err := e.svc.Steer(ctx, "sb1", api.SteerRequest{Message: "only unit tests"})
	if err != nil || resp.Native || resp.Mode != "fallback" {
		t.Fatalf("steer %+v %v", resp, err)
	}
	fin := e.wait(run.PromptID)
	if fin.Status != StatusFinished || !strings.Contains(*fin.Result, "only unit tests") {
		t.Fatalf("run %+v", fin)
	}
	ex := e.guest.execsSnapshot()
	if len(ex) != 2 || !strings.Contains(ex[1].Command, "resume thr-1") || !strings.Contains(ex[1].Stdin, "Continue what you were doing") {
		t.Fatalf("execs %+v", ex)
	}
	if fin.Usage == nil || fin.Usage.InputTokens != 60 || fin.Usage.CacheReadTokens != 40 {
		t.Fatalf("usage %+v", fin.Usage)
	}
}

func TestInterruptDropsQueue(t *testing.T) {
	e := newEnv(t, Config{}, codexBlocking)
	ctx := context.Background()
	r1, _ := e.svc.Prompt(ctx, "sb1", api.PromptRequest{Provider: "codex", Prompt: "one"})
	r2, _ := e.svc.Prompt(ctx, "sb1", api.PromptRequest{Prompt: "two"}) // same conversation: waits
	e.waitStatus(r1.PromptID, StatusRunning)
	if g, _ := e.svc.GetPrompt(ctx, "sb1", r2.PromptID); g.Status != StatusQueued {
		t.Fatalf("second prompt should wait: %s", g.Status)
	}
	n, err := e.svc.Interrupt(ctx, "sb1", *r1.ConversationID)
	if err != nil || n != 2 {
		t.Fatalf("interrupt %d %v", n, err)
	}
	if f := e.wait(r1.PromptID); f.Status != StatusInterrupted {
		t.Fatalf("r1 %+v", f)
	}
	if f := e.wait(r2.PromptID); f.Status != StatusInterrupted {
		t.Fatalf("r2 %+v", f)
	}
	if len(e.guest.execsSnapshot()) != 1 {
		t.Fatal("queued prompt started after interrupt")
	}
	if _, err := e.svc.Interrupt(ctx, "sb1", "conv_nope"); !IsCode(err, "conversation_not_found") {
		t.Fatalf("want conversation_not_found, got %v", err)
	}
}

func TestParallelCapAndConversationQueue(t *testing.T) {
	e := newEnv(t, Config{MaxParallel: 1}, codexBlocking, codexDone)
	ctx := context.Background()
	a, _ := e.svc.Prompt(ctx, "sb1", api.PromptRequest{Provider: "codex", Prompt: "a"})
	b, _ := e.svc.Prompt(ctx, "sb1", api.PromptRequest{Provider: "codex", Prompt: "b", New: true})
	if *a.ConversationID == *b.ConversationID {
		t.Fatal("new:true reused the conversation")
	}
	e.waitStatus(a.PromptID, StatusRunning)
	time.Sleep(30 * time.Millisecond)
	if g, _ := e.svc.GetPrompt(ctx, "sb1", b.PromptID); g.Status != StatusQueued {
		t.Fatal("cap of 1 exceeded")
	}
	if !e.svc.Running("sb1") {
		t.Fatal("sandbox should be running")
	}
	e.svc.Interrupt(ctx, "sb1", *a.ConversationID)
	if f := e.wait(b.PromptID); f.Status != StatusFinished {
		t.Fatalf("b %+v", f)
	}
}

func TestSandboxStoppedThenResume(t *testing.T) {
	e := newEnv(t, Config{}, codexBlocking, codexDone)
	ctx := context.Background()
	r1, _ := e.svc.Prompt(ctx, "sb1", api.PromptRequest{Provider: "codex", Prompt: "long job"})
	waitEvent(t, e, r1.PromptID, "tool.call")
	e.svc.SandboxStopped(ctx, "sb1")
	f := e.wait(r1.PromptID)
	if f.Status != StatusInterrupted || f.Error == nil || *f.Error != "sandbox stopped" {
		t.Fatalf("r1 %+v", f)
	}
	// later prompt resumes the same native session
	r2, _ := e.svc.Prompt(ctx, "sb1", api.PromptRequest{Prompt: "go on"})
	e.wait(r2.PromptID)
	if ex := e.guest.execsSnapshot()[1]; !strings.Contains(ex.Command, "resume thr-1") {
		t.Fatalf("no resume after stop: %s", ex.Command)
	}
}

func TestRecoverReattaches(t *testing.T) {
	release := make(chan struct{})
	slow := func(p *fakeProc) {
		p.readStdin(time.Second)
		p.line(`{"type":"thread.started","thread_id":"thr-r"}`)
		p.line(`{"type":"item.completed","item":{"id":"m1","type":"agent_message","text":"before"}}`)
		<-release
		p.line(`{"type":"item.completed","item":{"id":"m2","type":"agent_message","text":"after"}}`)
		p.line(`{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}`)
		p.exit(0)
	}
	e := newEnv(t, Config{}, slow)
	ctx := context.Background()
	run, _ := e.svc.Prompt(ctx, "sb1", api.PromptRequest{Provider: "codex", Prompt: "x"})
	waitEvent(t, e, run.PromptID, "message")
	time.Sleep(1100 * time.Millisecond) // let the offset be saved
	e.svc.Close()                       // shipd stops; the harness keeps running
	if r, _ := e.store.GetRun(ctx, "sb1", run.PromptID); r.Status != StatusRunning || r.PID == 0 || r.StdoutOffset == 0 {
		t.Fatalf("run after close %+v", r)
	}
	svc2 := NewService(e.store, e.events, e.host, Config{InterruptGrace: 50 * time.Millisecond})
	defer svc2.Close()
	if err := svc2.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	close(release)
	e.svc = svc2
	f := e.wait(run.PromptID)
	if f.Status != StatusFinished || *f.Result != "after" {
		t.Fatalf("recovered run %+v", f)
	}
	if msgs := e.eventsOf(run.PromptID, "message"); len(msgs) != 2 {
		t.Fatalf("messages replayed or lost after re-attach: %d", len(msgs))
	}
}

func TestHarnessSwitchCarriesTranscript(t *testing.T) {
	var piPrompt string
	piScript := func(p *fakeProc) {
		in, _ := p.readStdin(time.Second)
		piPrompt = in
		p.line(`{"type":"response","command":"prompt","success":true}`)
		p.line(`{"type":"response","command":"get_state","success":true,"data":{"sessionFile":"/home/user/.pi/agent/sessions/x.jsonl"}}`)
		p.line(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"pi here"}],"usage":{"input":3,"output":4,"cacheRead":0,"cacheWrite":0,"cost":{"total":0.001}},"stopReason":"stop"}}`)
		p.line(`{"type":"agent_end","messages":[]}`)
		p.waitClosed(3 * time.Second)
		p.exit(0)
	}
	e := newEnv(t, Config{}, claudeScript("sess-c", false), piScript)
	ctx := context.Background()
	r1, _ := e.svc.Prompt(ctx, "sb1", api.PromptRequest{Provider: "claude", Prompt: "first task"})
	e.wait(r1.PromptID)
	r2, err := e.svc.Prompt(ctx, "sb1", api.PromptRequest{Provider: "pi", Prompt: "take it from here"})
	if err != nil {
		t.Fatal(err)
	}
	f := e.wait(r2.PromptID)
	if f.Status != StatusFinished || *f.Result != "pi here" || *f.Model != "anthropic/claude-sonnet-5-5" {
		t.Fatalf("pi run %+v", f)
	}
	ex := e.guest.execsSnapshot()[1]
	if strings.Contains(ex.Command, "--session") || !strings.Contains(ex.Command, "--provider anthropic --model claude-sonnet-5-5") {
		t.Fatalf("pi command %s", ex.Command)
	}
	if !strings.Contains(piPrompt, "first task") || !strings.Contains(piPrompt, "[assistant (claude)]: done") || !strings.Contains(piPrompt, "take it from here") {
		t.Fatalf("transcript not carried: %s", piPrompt)
	}
	c, _ := e.store.GetConversation(ctx, "sb1", *r1.ConversationID)
	if c.SessionHarness != "pi" || c.Sessions["pi"] == "" || c.Sessions["claude"] != "sess-c" {
		t.Fatalf("sessions %+v", c)
	}
}

func TestPromptValidation(t *testing.T) {
	e := newEnv(t, Config{})
	ctx := context.Background()
	cases := []struct {
		req  api.PromptRequest
		code string
	}{
		{api.PromptRequest{Prompt: " "}, "invalid_prompt"},
		{api.PromptRequest{Provider: "gemini", Prompt: "x"}, "unknown_provider"},
		{api.PromptRequest{Provider: "codex", Model: ptr("gpt-5.6-terra"), Fast: ptr(true), Prompt: "x"}, "fast_mode_not_supported"},
		{api.PromptRequest{Provider: "codex", Model: ptr("gpt-6-sol"), Speed: "ultrafast", Prompt: "x"}, "ultrafast_not_supported"},
		{api.PromptRequest{Provider: "claude", ReasoningEffort: ptr("none"), Prompt: "x"}, "invalid_reasoning_effort"},
		{api.PromptRequest{ConversationID: ptr("conv_missing"), Prompt: "x"}, "conversation_not_found"},
	}
	for _, c := range cases {
		if _, err := e.svc.Prompt(ctx, "sb1", c.req); !IsCode(err, c.code) {
			t.Errorf("%+v: want %s, got %v", c.req, c.code, err)
		}
	}
	e.host.prepErr = errf(409, "provider_not_configured", "no key")
	if _, err := e.svc.Prompt(ctx, "sb1", api.PromptRequest{Prompt: "x"}); !IsCode(err, "provider_not_configured") {
		t.Fatalf("want provider_not_configured, got %v", err)
	}
}

func TestFailedTurn(t *testing.T) {
	fail := func(p *fakeProc) {
		p.readStdin(time.Second)
		p.write("this is not json\n")
		p.line(`{"type":"turn.failed","error":{"message":"401 unauthorized"}}`)
		p.exit(1)
	}
	crash := func(p *fakeProc) {
		p.readStdin(time.Second)
		p.exit(2)
	}
	e := newEnv(t, Config{}, fail, crash)
	ctx := context.Background()
	r, _ := e.svc.Prompt(ctx, "sb1", api.PromptRequest{Provider: "codex", Prompt: "x"})
	f := e.wait(r.PromptID)
	if f.Status != StatusFailed || *f.Error != "401 unauthorized" {
		t.Fatalf("%+v", f)
	}
	if raws := e.eventsOf(r.PromptID, "raw"); len(raws) != 1 || raws[0].Data["text"] != "this is not json" {
		t.Fatalf("raw %+v", raws)
	}
	r2, _ := e.svc.Prompt(ctx, "sb1", api.PromptRequest{Prompt: "y"})
	f2 := e.wait(r2.PromptID)
	if f2.Status != StatusFailed || !strings.Contains(*f2.Error, "code 2") {
		t.Fatalf("%+v", f2)
	}
}

func TestNativeSteerFallsBackWhenStdinGone(t *testing.T) {
	blockingClaude := func(p *fakeProc) {
		p.readStdin(time.Second)
		p.line(`{"type":"system","subtype":"init","session_id":"sess-x"}`)
		p.line(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{}}]}}`)
		<-p.signals
		p.exit(130)
	}
	e := newEnv(t, Config{}, blockingClaude, claudeScript("sess-x", false))
	e.host.guest = closedStdinGuest{e.guest}
	ctx := context.Background()
	run, _ := e.svc.Prompt(ctx, "sb1", api.PromptRequest{Provider: "claude", Prompt: "work"})
	waitEvent(t, e, run.PromptID, "tool.call")
	resp, err := e.svc.Steer(ctx, "sb1", api.SteerRequest{Message: "change plan"})
	if err != nil || resp.Mode != "fallback" {
		t.Fatalf("steer %+v %v", resp, err)
	}
	if f := e.wait(run.PromptID); f.Status != StatusFinished {
		t.Fatalf("%+v", f)
	}
	ex := e.guest.execsSnapshot()
	if len(ex) != 2 || !strings.Contains(ex[1].Command, "--resume sess-x") || !strings.Contains(ex[1].Stdin, "change plan") {
		t.Fatalf("execs %+v", ex)
	}
}

func TestPiExtensionDialogIsCancelled(t *testing.T) {
	var reply string
	piScript := func(p *fakeProc) {
		p.readStdin(time.Second) // prompt + get_state
		p.line(`{"type":"extension_ui_request","id":"dlg-1","method":"select","title":"Allow?","options":["Allow","Block"]}`)
		reply, _ = p.readStdin(2 * time.Second)
		p.line(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"ok"}],"stopReason":"stop"}}`)
		p.line(`{"type":"agent_end","messages":[]}`)
		p.waitClosed(3 * time.Second)
		p.exit(0)
	}
	e := newEnv(t, Config{}, piScript)
	run, _ := e.svc.Prompt(context.Background(), "sb1", api.PromptRequest{Provider: "pi", Prompt: "go"})
	if f := e.wait(run.PromptID); f.Status != StatusFinished {
		t.Fatalf("%+v", f)
	}
	if !strings.Contains(reply, `"type":"extension_ui_response"`) || !strings.Contains(reply, `"id":"dlg-1"`) || !strings.Contains(reply, `"cancelled":true`) {
		t.Fatalf("reply %q", reply)
	}
}
