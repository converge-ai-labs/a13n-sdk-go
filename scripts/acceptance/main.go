// The same consumer runs against a disposable Service or an offline fixture.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"time"

	a13n "github.com/converge-ai-labs/a13n-sdk-go"
)

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}
func check(ok bool, message string) {
	if !ok {
		panic(message)
	}
}
func required(name string) string {
	value := os.Getenv(name)
	check(value != "", name+" is required")
	return value
}

func options() []a13n.ClientOption {
	if file := os.Getenv("A13N_CA_BUNDLE"); file != "" {
		pem := must(os.ReadFile(file))
		pool := must(x509.SystemCertPool())
		check(pool.AppendCertsFromPEM(pem), "A13N_CA_BUNDLE is not usable")
		rt := http.DefaultTransport.(*http.Transport).Clone()
		rt.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
		return []a13n.ClientOption{a13n.WithRoundTripper(rt)}
	}
	return nil
}

func main() {
	offline := flag.Bool("offline", false, "use local mock Service")
	flag.Parse()
	if *offline {
		fixture := offlineService()
		defer fixture.Close()
		loginFile := must(os.CreateTemp(".", "fixture-login-*.json"))
		defer os.Remove(loginFile.Name())
		check(json.NewEncoder(loginFile).Encode(map[string]string{"email": "fixture@example.invalid", "password": "placeholder", "workspace_id": fixtureWorkspace}) == nil, "write offline login fixture")
		check(loginFile.Close() == nil, "close offline login fixture")
		for k, v := range map[string]string{"A13N_SERVICE_URL": fixture.URL, "A13N_API_KEY": "fixture-key", "A13N_AGENT": "agent", "A13N_CLIENT_TOOL_AGENT": "tool-agent", "A13N_ASYNC_TOOL_AGENT": "async-agent", "A13N_CA_BUNDLE": "", "A13N_WORKSPACE": fixtureWorkspace, "A13N_LOGIN_CREDENTIALS_FILE": loginFile.Name()} {
			if err := os.Setenv(k, v); err != nil {
				panic(err)
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	opts := options()
	client := must(a13n.NewClient(opts...))
	public := must(a13n.NewPublicClient(required("A13N_SERVICE_URL"), opts...))
	must(public.Health(ctx))
	must(public.Ready(ctx))
	agent := client.Agents.Handle(required("A13N_AGENT"))
	var raw a13n.RawResponse
	stream := must(agent.Stream(ctx, a13n.Text("say hello"), a13n.WithResponseInto(&raw)))
	defer stream.Close()
	check(raw.StatusCode == 201 || raw.StatusCode == 200, "unexpected submission status")
	var text strings.Builder
	for chunk, err := range stream.TextStream() {
		var interrupted *a13n.PreviewInterruptedError
		if errors.As(err, &interrupted) {
			break
		}
		if err != nil {
			panic(err)
		}
		text.WriteString(chunk)
	}
	run := must(stream.Result(ctx))
	final, ok := run.Text()
	check(ok && final == "Hello from a13n scripted model.", "unexpected final output")
	if text.Len() > 0 {
		check(strings.HasPrefix(final, text.String()), "unexpected live preview")
	}
	fmt.Println("stream and authoritative result passed")
	chat := agent.Chat(run.ThreadID)
	run = must(chat.Run(ctx, a13n.Text("[json]")))
	result := must(a13n.DecodeOutput[struct {
		OK     bool `json:"ok"`
		Answer int  `json:"answer"`
	}](run))
	check(result.OK && result.Answer == 42, "structured output mismatch")
	check(chat.ThreadID() == run.ThreadID, "chat changed thread")
	limit := 5
	items := must(client.Runs.Handle(run.ID).Items.Get(ctx, &a13n.RunItemsParams{Limit: &limit}))
	check(items.Run.ID == run.ID, "ordinal window names the wrong run")
	session := must(client.Sessions.Handle(run.SessionID).Stream(ctx))
	found := false
	for frame, err := range session.Events() {
		if err != nil {
			panic(err)
		}
		if f, ok := frame.(*a13n.SessionThreadFrame); ok && f.Thread.ID == run.ThreadID {
			found = true
			break
		}
	}
	check(found, "session omitted the thread")
	failed := must(agent.Run(ctx, a13n.Text("[fail]")))
	check(failed.Status == "failed", "failed Run should be data")
	fmt.Println("chat, structured output, ordinal items, Session stream, and failed run passed")
	entry := must(agent.Submit(ctx, a13n.Text("say hello")))
	recovered := must(client.Threads.Handle(entry.ThreadID()).Inbox.Handle(entry.ID()).Wait(ctx))
	check(recovered.Status == "completed", "recovered entry did not complete")
	review := client.Agents.Handle(required("A13N_CLIENT_TOOL_AGENT"))
	reviewed := must(review.RunTools(ctx, a13n.Text("[tool]"), a13n.ToolLoopOptions{Tools: map[string]a13n.ToolHandler{
		"local_review": func(context.Context, a13n.PendingCall) (any, error) { return "go", nil },
	}}))
	toolText, ok := reviewed.Text()
	check(ok && strings.HasPrefix(toolText, "Reviewed:"), "blocking tool loop did not complete")
	fmt.Println("durable submit/recover and blocking tool loop passed")
	verifyWaiting(ctx, client, review)
	held := must(agent.Submit(ctx, a13n.Text("[hold]")))
	for {
		state := must(held.Get(ctx, nil))
		if id, ok := state.AssignedRunID.Get(); ok && id != "" {
			verifyInputPatch(ctx, client.Threads.Handle(held.ThreadID()), id)
			handle := client.Runs.Handle(id)
			must(handle.Cancel(ctx))
			check(must(handle.Result(ctx)).Status == "cancelled", "held Run was not cancelled")
			break
		}
		select {
		case <-ctx.Done():
			panic(ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	fmt.Println("input item patch, cancel, and inbox blocker passed")
	if id := os.Getenv("A13N_ASYNC_TOOL_AGENT"); id != "" {
		entry := must(client.Agents.Handle(id).Submit(ctx, a13n.Text("[async_tool]")))
		tools := client.Threads.Handle(entry.ThreadID()).ToolExecutions
		for {
			active, kind := true, a13n.ExecutionKind("external")
			page := must(tools.List(ctx, &a13n.ListToolExecutionsParams{Active: &active, Kind: &kind}))
			if len(page.Items) > 0 {
				execution := tools.Handle(page.Items[0].ExecutionID)
				must(execution.Succeed(ctx, "go-async"))
				break
			}
			select {
			case <-ctx.Done():
				panic(ctx.Err())
			case <-time.After(100 * time.Millisecond):
			}
		}
		fmt.Println("async external tool response passed")
	}
	if path := os.Getenv("A13N_LOGIN_CREDENTIALS_FILE"); path != "" {
		data := must(os.ReadFile(path))
		var creds struct {
			Email     string `json:"email"`
			Password  string `json:"password"`
			Workspace string `json:"workspace_id"`
		}
		check(json.Unmarshal(data, &creds) == nil, "invalid login fixture")
		if workspace := os.Getenv("A13N_WORKSPACE"); workspace != "" {
			check(creds.Workspace == workspace, "login fixture workspace mismatch")
		}
		login := must(a13n.NewLoginSessionClient(required("A13N_SERVICE_URL"), a13n.LoginSessionConfig{}, opts...))
		must(login.Auth.Login(ctx, a13n.LoginInput{Email: creds.Email, Password: &creds.Password}))
		scoped := must(login.WithOptions(a13n.WithWorkspace(creds.Workspace)))
		must(scoped.Agents.Handle(required("A13N_AGENT")).Get(ctx))
		must(login.Auth.Session.Get(ctx))
		verifyWorkspaceCatalogs(ctx, client, login, scoped)
		verifyAppProviders(ctx, scoped, creds.Workspace, *offline)
		must(login.Auth.Logout(ctx))
		fmt.Println("cookie authentication and workspace scope passed")
	}
	verifyAssetUpload(ctx, client, agent)
	verifyMemories(ctx, client)
	verifyScheduleArchive(ctx, client, run)
	verifyTraceFilters(ctx, client)
	verifyConnectionArchive(ctx, client)
	verifyBudgets(ctx, client)
	verifyModelCatalog(ctx, client, *offline)
	verifyReadContracts(ctx, client, run)
	fmt.Println("Go SDK pinned Service journeys passed")
}

type fixtureRun struct {
	thread, status string
	output         any
	pending        any
	prompt         string
}

func verifyWaiting(ctx context.Context, client *a13n.Client, agent a13n.AgentHandle) {
	waiting := must(agent.Run(ctx, a13n.Text("[tool]")))
	check(waiting.Status == "waiting", "blocking Run did not wait")
	state := a13n.ItemStateWaiting
	items := must(client.Runs.Handle(waiting.ID).Items.Get(ctx, &a13n.RunItemsParams{State: &state}))
	check(len(items.Items) > 0, "waiting Run has no waiting display item")
	for _, item := range items.Items {
		check(string(item.State) == string(state), "waiting filter returned a different state")
	}
	entry := must(agent.Submit(ctx, a13n.Text("blocked"), a13n.WithThread(waiting.ThreadID)))
	_, err := entry.Wait(ctx)
	var blocked *a13n.InboxEntryError
	check(errors.As(err, &blocked), "waiting Run did not block the queued entry")
	id, _ := blocked.Entry.BlockedByRunID.Get()
	check(id == waiting.ID && blocked.Entry.ID == entry.ID(), "wrong inbox blocker")
}

func verifyInputPatch(ctx context.Context, thread a13n.ThreadHandle, runID string) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	stream := must(thread.Stream(ctx, nil))
	defer stream.Close()
	items := map[string]a13n.Item{}
	for frame, err := range stream.Events() {
		if err != nil {
			panic(err)
		}
		if delta, ok := frame.(a13n.DeltaFrame); ok && delta.RunID == runID {
			for _, item := range must(a13n.ApplyItemPatch(items, delta.Item)) {
				items[item.ID] = item
				var text string
				if item.Kind == "text_message" && json.Unmarshal(item.Content["text"], &text) == nil && text == "[hold]" {
					return
				}
			}
		}
	}
	panic("thread did not deliver an input item patch")
}

func offlineService() *httptest.Server {
	var mu sync.Mutex
	runs := map[string]*fixtureRun{}
	entries := map[string]string{}
	blockedEntries := map[string]string{}
	waitingRuns := map[string]string{}
	count := 0
	fixture := &writeFixture{}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		p := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		write := func(code int, value any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(value)
		}
		view := func(id string, run *fixtureRun) map[string]any {
			return map[string]any{"id": id, "thread_id": run.thread, "session_id": "ses", "status": run.status, "output": run.output, "pending": run.pending, "version": 1}
		}
		if serveWorkspaceFixture(w, r, write) {
			return
		}
		if len(p) == 1 && (p[0] == "healthz" || p[0] == "readyz") {
			write(200, map[string]string{"status": "ok"})
			return
		}
		if r.Header.Get("Authorization") != "Bearer fixture-key" {
			write(401, map[string]any{"error": map[string]string{"code": "unauthenticated"}})
			return
		}
		if serveTraceFixture(r, write) || fixture.serve(w, r, write) {
			return
		}
		if len(p) < 3 || p[0] != "api" || p[1] != "v1" {
			write(404, map[string]any{"error": map[string]string{"code": "not_found"}})
			return
		}
		if r.Method == http.MethodGet {
			switch {
			case r.URL.Path == "/api/v1/runs/summary" && r.URL.Query().Get("sealed_after") != "" && r.URL.Query().Get("agent_id") == "agent" && r.URL.Query().Get("session_ids") == "ses":
				write(200, map[string]any{"total": 2, "completed": 2, "groups": []any{}, "omitted_groups": 0})
				return
			case len(p) == 5 && p[2] == "threads" && p[4] == "browsers":
				w.Header().Set("ETag", `"`+p[3]+`:1"`)
				write(200, a13n.BrowserBindingsView{Items: []a13n.BrowserBinding{}})
				return
			case r.URL.Path == "/api/v1/models" && r.URL.Query().Get("include_pricing_status") == "true":
				write(200, map[string]any{"items": []any{map[string]any{"key": "fixture-model"}}, "next_cursor": nil, "pricing_status_by_key": map[string]string{"fixture-model": "off"}})
				return
			case r.URL.Path == "/api/v1/models/fixture-model/pricing":
				write(200, a13n.ModelPricing{Status: a13n.PricingStatusOff})
				return
			}
		}
		if r.Method == "POST" && p[2] == "threads" && (len(p) == 3 || len(p) == 5 && p[4] == "inbox") {
			var body struct {
				Input struct {
					Content []struct {
						Text    string `json:"text"`
						Type    string `json:"type"`
						AssetID string `json:"asset_id"`
					} `json:"content"`
				} `json:"input"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Input.Content) == 0 {
				write(400, map[string]any{"error": map[string]string{"code": "invalid_argument"}})
				return
			}
			parts := body.Input.Content
			prompt := parts[0].Text
			if prompt == assetPrompt && (len(parts) != 2 || parts[1].Type != "asset" || parts[1].AssetID == "" || parts[1].AssetID != fixture.asset.ID) {
				write(400, map[string]any{"error": map[string]string{"code": "invalid_argument"}})
				return
			}
			count++
			id, thread, entry := fmt.Sprintf("run%d", count), fmt.Sprintf("thr%d", count), fmt.Sprintf("ent%d", count)
			if len(p) == 5 {
				thread = p[3]
			}
			run := &fixtureRun{thread: thread, status: "completed", output: "Hello from a13n scripted model.", prompt: prompt}
			switch prompt {
			case "[json]":
				run.output = map[string]any{"ok": true, "answer": 42}
			case "[fail]":
				run.status, run.output = "failed", nil
			case "[hold]":
				run.status, run.output = "running", nil
			case "[tool]":
				run.status, run.output, run.pending = "waiting", nil, map[string]any{"approvals": []any{}, "calls": []any{map[string]any{"tool_call_id": "call", "tool_name": "local_review", "arguments": map[string]any{}}}}
			}
			if blocked := waitingRuns[thread]; blocked != "" {
				blockedEntries[entry] = blocked
			} else {
				entries[entry], runs[id] = id, run
				if run.status == "waiting" {
					waitingRuns[thread] = id
				}
			}
			write(201, map[string]any{"thread": map[string]string{"id": thread}, "entry": map[string]string{"id": entry}, "run": nil})
			return
		}
		if p[2] == "threads" && len(p) > 4 {
			switch p[4] {
			case "inbox":
				if blocked := blockedEntries[p[5]]; blocked != "" {
					write(200, map[string]string{"id": p[5], "thread_id": p[3], "status": "pending", "blocked_by_run_id": blocked})
					return
				}
				id := entries[p[5]]
				write(200, map[string]string{"id": p[5], "thread_id": p[3], "status": "consumed", "assigned_run_id": id})
				return
			case "tool-executions":
				if r.Method == "GET" {
					write(200, map[string]any{"items": []any{map[string]string{"execution_id": "exec", "thread_id": p[3], "status": "running"}}, "next_cursor": nil})
					return
				}
				write(200, map[string]string{"execution_id": "exec", "thread_id": p[3], "status": "succeeded"})
				return
			case "stream":
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(200)
				for id, run := range runs {
					if run.thread == p[3] && run.prompt == "[hold]" {
						_, _ = fmt.Fprintf(w, `id: 1-1
event: delta
data: {"run_id":%q,"attempt":1,"sequence":1,"event":{"type":"CUSTOM"},"item":{"changes":[{"op":"create","item":{"id":"input","kind":"text_message","state":"completed","content":{"text":"[hold]"}}}]}}

`, id)
					}
				}
				return
			}
		}
		if p[2] == "runs" && len(p) >= 4 {
			id, run := p[3], runs[p[3]]
			if run == nil {
				write(404, map[string]any{})
				return
			}
			if len(p) == 4 {
				write(200, view(id, run))
				return
			}
			switch p[4] {
			case "resume":
				count++
				successor := fmt.Sprintf("run%d", count)
				resumed := &fixtureRun{thread: run.thread, status: "completed", output: "Reviewed: go"}
				runs[successor] = resumed
				write(201, view(successor, resumed))
				return
			case "cancel":
				run.status = "cancelled"
				write(200, view(id, run))
				return
			case "items":
				items := []any{}
				if run.status == "waiting" && r.URL.Query().Get("state") == "waiting" {
					items = append(items, map[string]any{"id": "call", "ordinal": 1, "kind": "tool_call", "state": "waiting"})
				}
				write(200, map[string]any{"run": view(id, run), "items": items, "complete": true})
				return
			}
		}
		if p[2] == "sessions" && len(p) == 5 && p[4] == "stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, run := range runs {
				_, _ = fmt.Fprintf(w, "event: thread\ndata: {\"thread\":{\"id\":%q},\"entries\":[],\"current_run\":null,\"last_run\":null}\n\n", run.thread)
			}
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
}
