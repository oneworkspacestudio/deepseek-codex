package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/oneworkspacestudio/one-workspace/pkg/apphost"
	"golang.org/x/crypto/bcrypt"
)

type dashboard struct {
	ctx          context.Context
	h            *apphost.Host
	provider     provider
	mu           sync.Mutex
	providerMu   sync.Mutex
	lifecycle    *job
	check        string
	lastPassword time.Time
	attempts     int
}
type grant struct {
	Token   string
	Expires time.Time
}

const api = "/api/v1/"

var jobID = regexp.MustCompile(`^[0-9a-f]{48}$`)

func newDashboard(ctx context.Context, h *apphost.Host) *dashboard {
	return &dashboard{ctx: ctx, h: h, provider: newProvider(), check: "untested"}
}

func (d *dashboard) routes() {
	h := d.h
	h.Mux.HandleFunc("GET "+api+"status", h.Owner(d.status))
	h.Mux.HandleFunc("GET "+api+"audit", h.Owner(d.audit))
	h.Mux.HandleFunc("POST "+api+"provider/models", h.Owner(d.models))
	h.Mux.HandleFunc("PUT "+api+"provider", h.Owner(d.saveProvider))
	h.Mux.HandleFunc("POST "+api+"runtime/{action}", h.Owner(d.lifecycleAction))
	h.Mux.HandleFunc("POST "+api+"tasks", h.Owner(d.proxy))
	h.Mux.HandleFunc("GET "+api+"jobs/{id}", h.Owner(d.proxy))
	h.Mux.HandleFunc("POST "+api+"jobs/{id}/cancel", h.Owner(d.proxy))
}

func (d *dashboard) status(w http.ResponseWriter, r *http.Request) {
	data := d.h.Config.Data
	cfg, err := readProvider(data)
	var runtime workerStatus
	if code, body, e := workerCall(r.Context(), data, "GET", "/status", nil); e == nil && code == 200 {
		_ = json.Unmarshal(body, &runtime)
	}
	var localJob *job
	d.mu.Lock()
	if d.lifecycle != nil {
		copy := *d.lifecycle
		localJob = &copy
	}
	check := d.check
	d.mu.Unlock()
	state := "not-installed"
	if _, err := os.Stat(filepath.Join(runtimeDir(data), "bin", "codex.exe")); err == nil {
		state = "stopped"
	}
	if runtime.Running {
		state = "running"
	}
	if localJob != nil && localJob.State == "running" {
		state = localJob.Kind
	}
	var budgets allowance
	_ = readJSON(filepath.Join(data, "requests.json"), &budgets)
	if budgets.Date != time.Now().UTC().Format(time.DateOnly) {
		budgets.Count = 0
	}
	apphost.JSON(w, 200, map[string]any{
		"version": version, "pinned": codexVersion, "state": state, "worker": runtime,
		"providerConfigured": err == nil && cfg.Key != "", "providerCheck": check, "selectedModel": cfg.Model,
		"dailyRequests": cfg.DailyRequests, "requestsToday": budgets.Count, "project": filepath.Join(data, "project"),
		"mobile": "unavailable", "chatgpt": "disabled", "job": localJob, "managed": d.h.Config.Issuer != "",
	})
}

func (d *dashboard) audit(w http.ResponseWriter, r *http.Request) {
	rows, err := d.h.DB.QueryContext(r.Context(), `SELECT at,action,object FROM host_audit WHERE action LIKE 'myagent.%' ORDER BY id DESC LIMIT 30`)
	if err != nil {
		apphost.Problem(w, 503, "Audit history is unavailable.")
		return
	}
	defer rows.Close()
	list := []auditEntry{}
	for rows.Next() {
		var entry auditEntry
		if rows.Scan(&entry.At, &entry.Action, &entry.Result) == nil {
			list = append(list, entry)
		}
	}
	apphost.JSON(w, 200, list)
}

func (d *dashboard) models(w http.ResponseWriter, r *http.Request) {
	if !d.rate(1*time.Second, r, "models") {
		apphost.Problem(w, 429, "Wait before checking the provider again.")
		return
	}
	var in struct{ Key string }
	if !apphost.Decode(w, r, &in) {
		return
	}
	if in.Key == "" {
		cfg, _ := readProvider(d.h.Config.Data)
		in.Key = cfg.Key
	}
	if !validKey(in.Key) {
		apphost.Problem(w, 400, "Enter a DeepSeek API key.")
		return
	}
	list, err := d.provider.models(r.Context(), in.Key)
	d.mu.Lock()
	if err != nil {
		d.check = err.Error()
	} else {
		d.check = "catalog verified"
	}
	d.mu.Unlock()
	if err != nil {
		apphost.Problem(w, 502, err.Error())
		return
	}
	apphost.JSON(w, 200, list)
}

var operationTimes sync.Map

func (d *dashboard) rate(delay time.Duration, r *http.Request, action string) bool {
	// Only the single authorized owner can reach these endpoints.
	key := d.h.Config.Data + "\x00" + action
	now := time.Now()
	old, loaded := operationTimes.LoadOrStore(key, now)
	if !loaded {
		return true
	}
	previous := old.(time.Time)
	return now.Sub(previous) >= delay && operationTimes.CompareAndSwap(key, previous, now)
}

func (d *dashboard) reauth(r *http.Request, proof string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if time.Since(d.lastPassword) > 5*time.Minute {
		d.attempts = 0
	}
	if d.attempts >= 6 {
		return false
	}
	d.attempts++
	d.lastPassword = time.Now()
	if d.h.Config.Issuer == "" {
		var hash []byte
		err := d.h.DB.QueryRowContext(r.Context(), `SELECT password FROM host_users WHERE id=?`, apphost.Current(r).User.ID).Scan(&hash)
		return err == nil && bcrypt.CompareHashAndPassword(hash, []byte(proof)) == nil
	}
	path := filepath.Join(d.h.Config.Data, "provider-grant.dpapi")
	var g grant
	if readSecret(path, &g) != nil || !time.Now().Before(g.Expires) || !apphost.Equal(g.Token, proof) {
		return false
	}
	return os.Remove(path) == nil
}

func (d *dashboard) saveProvider(w http.ResponseWriter, r *http.Request) {
	d.providerMu.Lock()
	defer d.providerMu.Unlock()
	var in struct {
		providerConfig
		Proof string
		Clear bool
	}
	if !apphost.Decode(w, r, &in) {
		return
	}
	if !d.reauth(r, in.Proof) {
		apphost.Problem(w, 403, "Verify owner authorization and try again. Repeated failures are rate limited.")
		return
	}
	var state workerStatus
	if code, body, err := workerCall(r.Context(), d.h.Config.Data, "GET", "/status", nil); err == nil && code == 200 && json.Unmarshal(body, &state) == nil && state.Active != "" {
		apphost.Problem(w, 409, "Wait for the running task or cancel it before changing the key.")
		return
	}
	path := filepath.Join(d.h.Config.Data, "provider.dpapi")
	if in.Clear {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			apphost.Problem(w, 500, "Provider settings could not be cleared.")
			return
		}
		d.h.Audit(apphost.Current(r).User.ID, "myagent.provider.clear", "accepted")
		d.mu.Lock()
		d.check = "untested"
		d.mu.Unlock()
		apphost.JSON(w, 200, map[string]bool{"ok": true})
		return
	}
	if in.Key == "" {
		cfg, _ := readProvider(d.h.Config.Data)
		in.Key = cfg.Key
	}
	if !validKey(in.Key) || !modelName.MatchString(in.Model) || in.DailyRequests < 1 || in.DailyRequests > 200 {
		apphost.Problem(w, 400, "Choose a model and a daily limit from 1 to 200.")
		return
	}
	models, err := d.provider.models(r.Context(), in.Key)
	if err != nil {
		apphost.Problem(w, 502, err.Error())
		return
	}
	found := false
	for _, model := range models {
		if model == in.Model {
			found = true
		}
	}
	if !found {
		apphost.Problem(w, 400, "The selected model is absent from the DeepSeek catalog.")
		return
	}
	if err = saveSecret(path, in.providerConfig); err != nil {
		apphost.Problem(w, 500, "Could not encrypt provider settings for this Windows user.")
		return
	}
	d.h.Audit(apphost.Current(r).User.ID, "myagent.provider.save", "accepted")
	d.mu.Lock()
	d.check = "catalog verified"
	d.mu.Unlock()
	apphost.JSON(w, 200, map[string]bool{"ok": true})
}

func (d *dashboard) queue(kind string, work func(context.Context) error) (job, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lifecycle != nil && d.lifecycle.State == "running" {
		return *d.lifecycle, false
	}
	j := job{ID: apphost.ID(), Kind: kind, State: "running", Created: time.Now().UTC()}
	d.lifecycle = &j
	go func() {
		err := work(d.ctx)
		d.mu.Lock()
		defer d.mu.Unlock()
		d.lifecycle.State = "completed"
		if err != nil {
			d.lifecycle.State = "failed"
			d.lifecycle.Detail = err.Error()
		}
	}()
	return j, true
}

func (d *dashboard) launch(ctx context.Context) error {
	data := d.h.Config.Data
	if code, _, err := workerCall(ctx, data, "GET", "/status", nil); err == nil && code == 200 {
		return nil
	}
	if _, err := os.Stat(filepath.Join(runtimeDir(data), "bin", "codex.exe")); err != nil {
		return errors.New("Install the pinned Codex package first.")
	}
	if err := startWorker(data); err != nil {
		return errors.New("Windows could not launch the private worker.")
	}
	retry, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-retry.Done():
			return errors.New("The worker did not verify its runtime and become ready. Run status or check the package installation.")
		case <-ticker.C:
			if code, _, err := workerCall(retry, data, "GET", "/status", nil); err == nil && code == 200 {
				return writeFile(filepath.Join(data, "enabled"), []byte("enabled\n"))
			}
		}
	}
}

func (d *dashboard) lifecycleAction(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	data := d.h.Config.Data
	var work func(context.Context) error
	switch action {
	case "install":
		work = func(ctx context.Context) error { return installRuntime(ctx, data, "") }
	case "start":
		work = d.launch
	case "stop":
		work = func(ctx context.Context) error { return stopWorker(ctx, data) }
	case "restart":
		work = func(ctx context.Context) error {
			if err := stopWorker(ctx, data); err != nil {
				return err
			}
			return d.launch(ctx)
		}
	default:
		apphost.Problem(w, 404, "Unknown runtime action.")
		return
	}
	j, ok := d.queue(action, work)
	if !ok {
		apphost.Problem(w, 409, "Another runtime operation is in progress.")
		return
	}
	d.h.Audit(apphost.Current(r).User.ID, "myagent.runtime."+action, "accepted")
	apphost.JSON(w, 202, j)
}

func (d *dashboard) proxy(w http.ResponseWriter, r *http.Request) {
	path := "/tasks"
	var body any
	if id := r.PathValue("id"); id != "" {
		if !jobID.MatchString(id) {
			apphost.Problem(w, 404, "Unknown operation.")
			return
		}
		path = "/jobs/" + id
		if strings.HasSuffix(r.URL.Path, "/cancel") {
			path += "/cancel"
		}
	} else {
		d.providerMu.Lock()
		defer d.providerMu.Unlock()
		var t task
		if !apphost.Decode(w, r, &t) {
			return
		}
		if !validTask(t) {
			apphost.Problem(w, 400, "Enter a task and consent to sending it and the selected file to DeepSeek.")
			return
		}
		body = t
	}
	code, payload, err := workerCall(r.Context(), d.h.Config.Data, r.Method, path, body)
	if err != nil {
		apphost.Problem(w, 503, "Start the My Agent worker first.")
		return
	}
	if code == 202 {
		d.h.Audit(apphost.Current(r).User.ID, "myagent.task", "accepted")
	}
	if r.Method == "POST" && strings.HasSuffix(path, "/cancel") && code == 200 {
		d.h.Audit(apphost.Current(r).User.ID, "myagent.task.cancel", "requested")
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_, _ = w.Write(payload)
}

func dashboardControl(h *apphost.Host, stop context.CancelFunc) error {
	ctrl := endpoint{Addr: h.Config.Listen, Token: appID()}
	if err := saveSecret(filepath.Join(h.Config.Data, "dashboard.dpapi"), ctrl); err != nil {
		return err
	}
	h.Mux.HandleFunc("POST /_local/shutdown", func(w http.ResponseWriter, r *http.Request) {
		peer, _, _ := net.SplitHostPort(r.RemoteAddr)
		if r.Host != ctrl.Addr || !net.ParseIP(peer).IsLoopback() || r.Header.Get("Origin") != "" ||
			!apphost.Equal(r.Header.Get("Authorization"), "Bearer "+ctrl.Token) {
			http.NotFound(w, r)
			return
		}
		apphost.JSON(w, 200, map[string]bool{"ok": true})
		stop()
	})
	return nil
}

func stopDashboard(ctx context.Context, data string) error {
	path := filepath.Join(data, "dashboard.dpapi")
	var ctrl endpoint
	if err := readSecret(path, &ctrl); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	host, _, err := net.SplitHostPort(ctrl.Addr)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return errors.New("invalid local dashboard endpoint")
	}
	client := &http.Client{Transport: &http.Transport{}, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, "POST", "http://"+ctrl.Addr+"/_local/shutdown", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+ctrl.Token)
	res, err := client.Do(req)
	if err != nil || res.StatusCode != 200 {
		return errors.New("the local dashboard could not be stopped")
	}
	res.Body.Close()
	return nil
}
