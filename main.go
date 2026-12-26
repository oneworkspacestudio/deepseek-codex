package main

import (
	"context"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/oneworkspacestudio/one-workspace/pkg/apphost"
)

var version = "dev"

//go:embed web/*
var assets embed.FS

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if len(os.Args) == 1 {
			showError(err.Error())
		}
		os.Exit(1)
	}
}

func defaultData() string {
	if base := os.Getenv("LOCALAPPDATA"); base != "" {
		return filepath.Join(base, "One Workspace", "My Agent")
	}
	return ""
}

func run(args []string) error {
	command := "run"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command, args = args[0], args[1:]
	}
	f := flag.NewFlagSet("MyAgent "+command, flag.ContinueOnError)
	data := f.String("data", defaultData(), "Dedicated NTFS app directory")
	listen := f.String("listen", "127.0.0.1:8767", "Loopback dashboard address")
	origin := f.String("origin", "", "Dashboard origin, including Workspace route in managed mode")
	headless := f.Bool("headless", false, "Do not open a browser")
	noBrowser := f.Bool("no-browser", false, "Do not open a browser (Workspace launcher)")
	resume := f.Bool("resume", false, "Resume an explicitly enabled agent")
	localArchive := f.String("archive", "", "Use an offline copy of the exact pinned Codex package")
	showVersion := f.Bool("version", false, "Print the version")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	if *showVersion {
		fmt.Println(version)
		return nil
	}
	if runtime.GOARCH != "amd64" {
		return errors.New("My Agent requires Windows x64")
	}
	if !filepath.IsAbs(*data) || filepath.Dir(filepath.Clean(*data)) == filepath.Clean(*data) {
		return errors.New("choose a dedicated absolute NTFS data directory")
	}
	*data = filepath.Clean(*data)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	switch command {
	case "worker":
		return runWorker(ctx, *data, newProvider())
	case "status":
		code, body, err := workerCall(ctx, *data, "GET", "/status", nil)
		if err != nil || code != 200 {
			return errors.New("My Agent worker is stopped or unavailable")
		}
		fmt.Println(string(body))
		return nil
	case "setup-link":
		var link string
		if err := readSecret(filepath.Join(*data, "setup.dpapi"), &link); err != nil {
			return errors.New("start the dashboard before requesting a setup link")
		}
		fmt.Println(link)
		return nil
	case "stop", "uninstall":
		if err := stopWorker(ctx, *data); err != nil {
			return err
		}
		if command == "uninstall" {
			if err := stopDashboard(ctx, *data); err != nil {
				return err
			}
			return autostart(*data, false)
		}
		return nil
	case "enable-autostart", "disable-autostart":
		if os.Getenv("WORKSPACE_OIDC_ISSUER") != "" {
			return errors.New("use Workspace to manage startup")
		}
		return autostart(*data, command == "enable-autostart")
	case "authorize-provider":
		var marker struct{ ID string }
		if err := readJSON(filepath.Join(*data, "app.json"), &marker); err != nil || marker.ID != "myagent" {
			return errors.New("initialize My Agent before requesting a provider authorization")
		}
		token := apphost.ID()
		err := saveSecret(filepath.Join(*data, "provider-grant.dpapi"), grant{token, time.Now().Add(5 * time.Minute)})
		if err != nil {
			return err
		}
		fmt.Println(token)
		return nil
	case "install-runtime":
		if err := apphost.PrepareData(*data, "myagent"); err != nil {
			return err
		}
		return installRuntime(ctx, *data, *localArchive)
	case "run":
		// Continue below.
	default:
		return errors.New("unknown command. See README for run, status, stop and install-runtime")
	}
	if *origin == "" {
		*origin = "http://" + *listen
	}
	cfg := apphost.FromEnv(apphost.Config{ID: "myagent", Name: "My Agent", Version: version, Data: *data, Listen: *listen, Origin: *origin})
	u, err := url.Parse(cfg.Origin)
	if err != nil {
		return err
	}
	if cfg.Issuer == "" && (u.Host != *listen || u.Scheme != "http" || strings.TrimRight(u.Path, "/") != "") {
		return errors.New("standalone dashboard requires the configured HTTP loopback address")
	}
	if _, err = net.ResolveTCPAddr("tcp", cfg.Listen); err != nil {
		return err
	}
	if err = cfg.Validate(); err != nil {
		return err
	}
	l, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		if !*headless && !*noBrowser && ownDashboard(ctx, cfg.Origin) {
			return openBrowser(cfg.Origin + "/")
		}
		return errors.New("dashboard port unavailable; use --listen with another loopback port")
	}
	defer l.Close()
	web, _ := fs.Sub(assets, "web")
	h, err := apphost.New(cfg, web)
	if err != nil {
		return err
	}
	defer h.Close()
	if err = os.MkdirAll(filepath.Join(*data, "project"), 0700); err != nil {
		return err
	}
	if link := h.SetupURL(); link != "" {
		setupPath := filepath.Join(*data, "setup.dpapi")
		if err = saveSecret(setupPath, link); err != nil {
			return err
		}
		defer os.Remove(setupPath)
	}
	d := newDashboard(ctx, h)
	d.routes()
	if cfg.Issuer == "" {
		if err = dashboardControl(h, cancel); err != nil {
			return err
		}
		defer os.Remove(filepath.Join(*data, "dashboard.dpapi"))
	}
	if *resume {
		if _, err = os.Stat(filepath.Join(*data, "enabled")); err == nil {
			go func() { _, _ = d.queue("startup", d.launch) }()
		}
	}
	server := &http.Server{Handler: h.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 55 * time.Second, IdleTimeout: 45 * time.Second, MaxHeaderBytes: 32 << 10}
	done := make(chan error, 1)
	go func() { done <- server.Serve(l) }()
	if !*headless && !*noBrowser {
		link := h.SetupURL()
		if link == "" {
			link = cfg.Origin + "/"
		}
		if err = openBrowser(link); err != nil {
			return errors.New("could not open the My Agent dashboard")
		}
	} else if link := h.SetupURL(); link != "" {
		// Never write a bootstrap capability from unattended/managed mode.
		// Run the interactive executable to complete first setup.
		fmt.Fprintln(os.Stdout, "Initial owner setup requires an interactive launch.")
	}
	select {
	case <-ctx.Done():
	case err = <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}
	stop, closeCtx := context.WithTimeout(context.Background(), 7*time.Second)
	defer closeCtx()
	return server.Shutdown(stop)
}

func openBrowser(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("invalid dashboard URL")
	}
	cmd := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "rundll32.exe"), "url.dll,FileProtocolHandler", u.String())
	if err = cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func ownDashboard(ctx context.Context, origin string) bool {
	r, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(origin, "/")+"/healthz", nil)
	if err != nil {
		return false
	}
	client := http.Client{Timeout: 700 * time.Millisecond, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(r)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1024))
	return err == nil && res.StatusCode == 200 && strings.Contains(string(body), `"app":"myagent"`)
}

func stopWorker(ctx context.Context, data string) error {
	code, _, err := workerCall(ctx, data, "POST", "/shutdown", nil)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		// A forced shutdown or reboot may leave an old endpoint file. Only the
		// holder of the worker lock can replace or remove that stale reference.
		release, lockErr := lockFile(filepath.Join(data, "worker.lock"))
		if lockErr != nil {
			return errors.New("could not authenticate the private worker to stop it")
		}
		defer release()
		if removeErr := os.Remove(filepath.Join(data, "worker.dpapi")); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return removeErr
		}
		err = os.ErrNotExist
	}
	if err == nil && code != 200 {
		return errors.New("worker stop failed")
	}
	if err == nil {
		wait := time.NewTimer(9 * time.Second)
		defer wait.Stop()
		poll := time.NewTicker(100 * time.Millisecond)
		defer poll.Stop()
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-wait.C:
				return errors.New("worker did not finish shutdown")
			case <-poll.C:
				if _, e := os.Stat(filepath.Join(data, "worker.dpapi")); errors.Is(e, os.ErrNotExist) {
					goto stopped
				}
			}
		}
	}
stopped:
	err = os.Remove(filepath.Join(data, "enabled"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
