package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oneworkspacestudio/one-workspace/pkg/apphost"
)

func TestScopedFileAndEvent(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "allowed.txt"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := readSelectedFile(dir, "allowed.txt"); err != nil || got != "fixture" {
		t.Fatalf("read: %q %v", got, err)
	}
	for _, name := range []string{"../secret.txt", "nested/file.txt", "x.txt:stream", "C:\\Users\\privacy.txt", "CON.txt", ".env", "notes.exe"} {
		if validTask(task{Prompt: "check", File: name, Consent: true}) {
			t.Errorf("accepted unexpected path %q", name)
		}
	}
	if validTask(task{Prompt: "check"}) {
		t.Fatal("accepted missing consent")
	}
	for _, tc := range []struct {
		payload    string
		file, want bool
	}{
		{`{"type":"response.output_item.done","item":{"type":"function_call","name":"read_project_file"}}`, true, true},
		{`{"type":"response.output_item.done","item":{"type":"function_call","name":"read_project_file"}}`, false, false},
		{`{"type":"response.output_item.added","item":{"type":"custom_tool_call","name":"shell_command"}}`, true, false},
		{`{"type":"response.completed","response":{"output":[{"type":"function_call","name":"shell_command"}]}}`, true, false},
		{`{"type":"response.output_item.done","item":{"type":"message"}}`, false, true},
	} {
		if allowedEvent(tc.payload, tc.file) != tc.want {
			t.Errorf("unexpected event policy %s", tc.payload)
		}
	}
}

func TestGatewaySeparatesCredentialsAndBoundsRequests(t *testing.T) {
	ctx := context.Background()
	calls := 0
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer sk-synthetic-deepseek" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Codex-Token") != "" {
			t.Error("credential boundary failed")
		}
		var request map[string]any
		if json.NewDecoder(r.Body).Decode(&request) != nil || request["model"] != "deepseek-flash" ||
			request["max_output_tokens"] != float64(maxOutputTokens) || request["background"] != nil || request["store"] != false {
			t.Error("request bounds were not applied")
		}
		values, _ := request["tools"].([]any)
		if len(values) != 1 || values[0].(map[string]any)["name"] != readTool {
			t.Error("unexpected tool forwarded")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.completed\"}\n\n")
	}))
	defer mock.Close()
	data := t.TempDir()
	g, err := serveGateway(provider{mock.URL, mock.Client()}, data)
	if err != nil {
		t.Fatal(err)
	}
	defer g.server.Close()
	g.mu.Lock()
	g.active = &inference{config: providerConfig{"sk-synthetic-deepseek", "deepseek-flash", 1}, file: true}
	g.mu.Unlock()
	for i, want := range []int{200, 429} {
		req, err := http.NewRequestWithContext(ctx, "POST", g.addr+"/responses", strings.NewReader(`{"model":"deepseek-flash","background":true,"tools":[{"type":"function","name":"shell_command"},{"type":"function","name":"read_project_file"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer dummy-openai-oauth")
		req.Header.Set("Cookie", "sample=secret")
		req.Header.Set("X-Codex-Token", "dummy")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("request %d: status %d want %d", i, res.StatusCode, want)
		}
	}
	if calls != 1 {
		t.Fatalf("unexpected calls: %d", calls)
	}
}

func TestDashboardRejectsUnauthorizedAndCSRF(t *testing.T) {
	h, err := apphost.New(apphost.Config{ID: "myagent", Name: "My Agent", Data: t.TempDir(), Listen: "127.0.0.1:8767", Origin: "http://127.0.0.1:8767"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	d := newDashboard(t.Context(), h)
	d.routes()
	submit := func(method, path, body, csrf, origin string, cookie *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, h.Config.Origin+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:5555"
		r.Header.Set("Origin", origin)
		if csrf != "" {
			r.Header.Set("X-CSRF-Token", csrf)
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.Handler().ServeHTTP(w, r)
		return w
	}
	if got := submit("GET", "/api/v1/status", "", "", "", nil).Code; got != 401 {
		t.Fatalf("anonymous status: %d", got)
	}
	setup := strings.Split(h.SetupURL(), "#setup/")[1]
	r := httptest.NewRequest("POST", h.Config.Origin+"/api/setup", strings.NewReader(`{"email":"owner@example.test","password":"synthetic-only-pass"}`))
	r.RemoteAddr = "127.0.0.1:5555"
	r.Header.Set("Origin", h.Config.Origin)
	r.Header.Set("X-Setup-Token", setup)
	w := httptest.NewRecorder()
	h.Handler().ServeHTTP(w, r)
	if w.Code != 201 {
		t.Fatalf("setup status %d: %s", w.Code, w.Body)
	}
	cookies := w.Result().Cookies()
	me := submit("GET", "/api/me", "", "", "", cookies[0])
	var session apphost.Session
	if json.Unmarshal(me.Body.Bytes(), &session) != nil || session.CSRF == "" {
		t.Fatal("session failed")
	}
	if err := h.Bootstrap("second@example.test", "synthetic-only-pass"); err == nil {
		t.Fatal("owner bootstrap repeated")
	}
	for _, test := range []struct {
		csrf, origin string
		want         int
	}{
		{"", h.Config.Origin, 403},
		{session.CSRF, "https://example.test", 403},
		{session.CSRF, h.Config.Origin, 503},
	} {
		got := submit("POST", "/api/v1/tasks", `{"prompt":"hello","consent":true}`, test.csrf, test.origin, cookies[0]).Code
		if got != test.want {
			t.Fatalf("task endpoint status %d want %d", got, test.want)
		}
	}
	member := func() {
		body := `{"email":"viewer@example.test","password":"synthetic-viewer-only"}`
		res := submit("POST", "/api/local-users", body, session.CSRF, h.Config.Origin, cookies[0])
		if res.Code < 200 || res.Code >= 300 {
			t.Fatalf("member setup %d %s", res.Code, res.Body)
		}
		login := submit("POST", "/api/login", `{"email":"viewer@example.test","password":"synthetic-viewer-only"}`, "", h.Config.Origin, nil)
		if login.Code != 200 {
			t.Fatalf("member login %d", login.Code)
		}
		if got := submit("GET", "/api/v1/status", "", "", "", login.Result().Cookies()[0]).Code; got != 403 {
			t.Fatalf("viewer status: %d", got)
		}
	}
	member()
	if got := submit("POST", "/auth/logout", "", "", h.Config.Origin, cookies[0]).Code; got != 200 {
		t.Fatalf("logout: %d", got)
	}
	if got := submit("GET", "/api/v1/status", "", "", "", cookies[0]).Code; got != 401 {
		t.Fatalf("logged-out status: %d", got)
	}
}

func TestNativeAppServer(t *testing.T) {
	pkg := os.Getenv("MYAGENT_TEST_CODEX_PACKAGE")
	if pkg == "" {
		t.Skip("set MYAGENT_TEST_CODEX_PACKAGE to the verified Windows release archive")
	}
	data := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	if err := installRuntime(ctx, data, pkg); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	calls := 0
	var serialized []string
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body bytes.Buffer
		body.ReadFrom(r.Body)
		mu.Lock()
		calls++
		n := calls
		serialized = append(serialized, body.String())
		mu.Unlock()
		t.Logf("synthetic Responses request %d", n)
		if r.Header.Get("Authorization") != "Bearer sk-synthetic-deepseek" || r.URL.Path != "/responses" {
			t.Error("unexpected request auth or route")
		}
		if n == 1 {
			item := map[string]any{"type": "function_call", "id": "fc_1", "call_id": "call_1", "name": readTool, "arguments": "{}", "status": "completed"}
			emitResponse(w, n, item)
			return
		}
		item := map[string]any{"type": "message", "id": "msg_2", "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": "Scoped native test passed.", "annotations": []any{}}}}
		emitResponse(w, n, item)
	}))
	defer mock.Close()
	g, err := serveGateway(provider{mock.URL, mock.Client()}, data)
	if err != nil {
		t.Fatal(err)
	}
	defer g.server.Close()
	work := filepath.Join(data, "project")
	if err = os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(work, "fixture.txt"), []byte("native-disk-fixture-42"), 0600); err != nil {
		t.Fatal(err)
	}
	output := ""
	err = runCodex(ctx, data, g, providerConfig{"sk-synthetic-deepseek", "deepseek-flash", 10}, task{
		Prompt: "Use read_project_file and report the fixture.", File: "fixture.txt", Consent: true,
	}, func(text string, _ tokenUsage) { output = text })
	if err != nil {
		t.Fatal(err)
	}
	if output != "Scoped native test passed." {
		t.Fatalf("unexpected native output %q", output)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(serialized) != 2 || !strings.Contains(serialized[1], "native-disk-fixture-42") ||
		slices.ContainsFunc(serialized, func(payload string) bool { return strings.Contains(payload, "sk-synthetic-deepseek") }) {
		t.Fatalf("local tool result or credential check failed (%d calls)", len(serialized))
	}
	runtimeFile := filepath.Join(runtimeDir(data), "codex-package.json")
	if err = os.WriteFile(runtimeFile, []byte("modified"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = verifyRuntime(runtimeDir(data)); err == nil {
		t.Fatal("runtime tampering passed verification")
	}
}

func emitResponse(w http.ResponseWriter, n int, item map[string]any) {
	w.Header().Set("Content-Type", "text/event-stream")
	response := map[string]any{"id": fmt.Sprintf("resp_%d", n), "status": "in_progress", "output": []any{}}
	events := []map[string]any{
		{"type": "response.created", "response": response},
		{"type": "response.output_item.added", "output_index": 0, "item": item},
	}
	if item["type"] == "message" {
		events = append(events, map[string]any{"type": "response.output_text.delta", "item_id": "msg_2", "output_index": 0, "content_index": 0, "delta": "Scoped native test passed."})
	}
	events = append(events, map[string]any{"type": "response.output_item.done", "output_index": 0, "item": item})
	events = append(events, map[string]any{"type": "response.completed", "response": map[string]any{
		"id": fmt.Sprintf("resp_%d", n), "status": "completed", "output": []any{item},
		"usage": map[string]any{"input_tokens": 9, "output_tokens": 5, "total_tokens": 14, "input_tokens_details": map[string]any{"cached_tokens": 0}, "output_tokens_details": map[string]any{"reasoning_tokens": 0}},
	}})
	for i, event := range events {
		event["sequence_number"] = i
		frame, _ := json.Marshal(event)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], frame)
	}
}
