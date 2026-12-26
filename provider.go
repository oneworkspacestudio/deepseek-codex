package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const deepSeekOrigin = "https://api.deepseek.com"
const maxInputBytes = 512 << 10
const maxOutputTokens = 1600
const maxTurnRequests = 6

type provider struct {
	origin string
	client *http.Client
}

func newProvider() provider {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return provider{deepSeekOrigin, &http.Client{
		Transport: transport, Timeout: 35 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (p provider) send(ctx context.Context, method, path, key string, payload io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, p.origin+path, payload)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	if method == "POST" {
		req.Header.Set("Content-Type", "application/json")
	}
	return p.client.Do(req)
}

func providerError(status int) string {
	switch status {
	case 401, 403:
		return "DeepSeek rejected the credentials or permissions."
	case 402:
		return "DeepSeek reports insufficient balance."
	case 404:
		return "DeepSeek could not find the selected endpoint or model."
	case 429:
		return "DeepSeek rate limit reached. Wait before retrying."
	default:
		return fmt.Sprintf("DeepSeek returned HTTP %d.", status)
	}
}

func (p provider) models(ctx context.Context, key string) ([]string, error) {
	res, err := p.send(ctx, "GET", "/models", key, nil)
	if err != nil {
		return nil, errors.New("Could not reach the official DeepSeek API.")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, errors.New(providerError(res.StatusCode))
	}
	var list struct{ Data []struct{ ID string } }
	if json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&list) != nil {
		return nil, errors.New("DeepSeek returned an unreadable model list.")
	}
	models := []string{}
	for _, model := range list.Data {
		if modelName.MatchString(model.ID) && !slices.Contains(models, model.ID) {
			models = append(models, model.ID)
		}
	}
	slices.Sort(models)
	if len(models) == 0 {
		return nil, errors.New("DeepSeek returned no eligible model IDs.")
	}
	return models, nil
}

type allowance struct {
	Date  string
	Count int
}

func reserveRequest(data string, limit int) error {
	path := filepath.Join(data, "requests.json")
	stored := allowance{}
	if err := readJSON(path, &stored); err != nil && !errors.Is(err, errMissing) {
		return err
	}
	today := time.Now().UTC().Format(time.DateOnly)
	if stored.Date != today {
		stored = allowance{Date: today}
	}
	if stored.Count >= limit {
		return errors.New("Daily request limit reached (UTC).")
	}
	stored.Count++
	return writeJSON(path, stored)
}

func boundedRequest(body io.Reader, model string, allowRead bool) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(body, maxInputBytes+1))
	if err != nil || len(raw) > maxInputBytes {
		return nil, errors.New("Inference request exceeded its size limit.")
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, errors.New("Invalid inference request.")
	}
	var declared string
	if json.Unmarshal(fields["model"], &declared) != nil || declared != model {
		return nil, errors.New("Inference requested a model outside the selected profile.")
	}
	// Responses flags supported by this preview. Exclude provider routing, background
	// mode, prompt caching keys, external tools and server-side conversation handles.
	out := map[string]any{"model": model, "max_output_tokens": maxOutputTokens, "stream": true, "store": false}
	for _, name := range []string{"input", "instructions", "reasoning", "text", "parallel_tool_calls", "include"} {
		if value, found := fields[name]; found {
			out[name] = value
		}
	}
	var tools []struct {
		Name string
		Type string
	}
	if allowRead && json.Unmarshal(fields["tools"], &tools) == nil && slices.ContainsFunc(tools, func(t struct {
		Name string
		Type string
	}) bool {
		return t.Type == "function" && t.Name == readTool
	}) {
		out["tools"] = []any{map[string]any{
			"type": "function", "name": readTool, "description": "Reads the one project text file explicitly selected by the owner.",
			"parameters": toolSchema, "strict": true,
		}}
		out["tool_choice"] = "auto"
	} else {
		out["tools"] = []any{}
	}
	return json.Marshal(out)
}

type gateway struct {
	addr   string
	server *http.Server
	mu     sync.Mutex
	active *inference
}

type inference struct {
	config   providerConfig
	file     bool
	requests int
	last     string
}

func serveGateway(p provider, data string) (*gateway, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	token := appID()
	g := &gateway{addr: "http://" + listener.Addr().String() + "/" + token}
	g.server = &http.Server{ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 40 * time.Second, MaxHeaderBytes: 32 << 10}
	g.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != listener.Addr().String() || r.URL.RawQuery != "" || r.Method != "POST" || r.URL.Path != "/"+token+"/responses" {
			http.NotFound(w, r)
			return
		}
		g.mu.Lock()
		active := g.active
		if active == nil || active.requests >= maxTurnRequests {
			g.mu.Unlock()
			http.Error(w, "No inference allowance remaining.", 429)
			return
		}
		active.requests++
		g.mu.Unlock()
		fail := func(status int, message string) {
			g.mu.Lock()
			active.last = message
			g.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": message}})
		}
		payload, err := boundedRequest(r.Body, active.config.Model, active.file)
		if err != nil {
			fail(400, err.Error())
			return
		}
		g.mu.Lock()
		err = reserveRequest(data, active.config.DailyRequests)
		g.mu.Unlock()
		if err != nil {
			fail(429, "Daily request allowance is exhausted or unavailable.")
			return
		}
		res, err := p.send(r.Context(), "POST", "/responses", active.config.Key, bytes.NewReader(payload))
		if err != nil {
			fail(502, "Could not reach the official DeepSeek API.")
			return
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			fail(res.StatusCode, providerError(res.StatusCode))
			return
		}
		if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
			fail(502, "DeepSeek did not return a Responses event stream.")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-store")
		// Flush complete SSE lines. Limit the full upstream response and do not
		// relay its headers or attach HTTP credentials to the app-server process.
		streamResponse(w, res.Body, active.file)
	})
	go g.server.Serve(listener)
	return g, nil
}
