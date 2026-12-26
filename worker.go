package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/oneworkspacestudio/one-workspace/pkg/apphost"
)

var errMissing = os.ErrNotExist

func appID() string { return apphost.ID() + apphost.ID() }

type endpoint struct{ Addr, Pin, Token string }

type worker struct {
	mu      sync.Mutex
	start   time.Time
	jobs    map[string]job
	current string
	cancel  context.CancelFunc
	done    chan struct{}
	g       *gateway
}

type workerStatus struct {
	Running         bool      `json:"running"`
	Since           time.Time `json:"since"`
	Active          string    `json:"active,omitempty"`
	VerifiedVersion string    `json:"verifiedVersion,omitempty"`
}

func hostCert() (tls.Certificate, error) {
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, err
	}
	spec := x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "My Agent local worker"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().AddDate(10, 0, 0),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, &spec, &spec, &private.PublicKey, private)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: private}, nil
}

func runWorker(ctx context.Context, data string, p provider) error {
	var marker struct{ ID string }
	if err := readJSON(filepath.Join(data, "app.json"), &marker); err != nil || marker.ID != "myagent" {
		return errors.New("initialize the My Agent data folder from the dashboard")
	}
	if err := apphost.PrepareData(data, "myagent"); err != nil {
		return err
	}
	release, err := lockFile(filepath.Join(data, "worker.lock"))
	if err != nil {
		return err
	}
	defer release()
	if err = verifyRuntime(runtimeDir(data)); err != nil {
		return err
	}
	cert, err := hostCert()
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer l.Close()
	g, err := serveGateway(p, data)
	if err != nil {
		return err
	}
	defer g.server.Close()
	e := endpoint{l.Addr().String(), fingerprint(cert.Certificate[0]), appID()}
	path := filepath.Join(data, "worker.dpapi")
	if err = saveSecret(path, e); err != nil {
		return err
	}
	defer os.Remove(path)
	w := &worker{start: time.Now().UTC(), jobs: map[string]job{}, g: g}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(out http.ResponseWriter, _ *http.Request) {
		w.mu.Lock()
		defer w.mu.Unlock()
		apphost.JSON(out, 200, workerStatus{true, w.start, w.current, codexVersion})
	})
	mux.HandleFunc("POST /shutdown", func(out http.ResponseWriter, _ *http.Request) {
		apphost.JSON(out, 200, map[string]bool{"ok": true})
		stop()
	})
	mux.HandleFunc("POST /tasks", func(out http.ResponseWriter, r *http.Request) {
		var t task
		if !apphost.Decode(out, r, &t) {
			return
		}
		if !validTask(t) {
			apphost.Problem(out, 400, "Enter a task and consent to sending it and any selected file to DeepSeek.")
			return
		}
		cfg, err := readProvider(data)
		if err != nil || !validKey(cfg.Key) || !modelName.MatchString(cfg.Model) || cfg.DailyRequests < 1 || cfg.DailyRequests > 200 {
			apphost.Problem(out, 409, "Save and validate a DeepSeek key and model first.")
			return
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.current != "" {
			apphost.Problem(out, 409, "Another inference task is still running.")
			return
		}
		for id, j := range w.jobs {
			if len(w.jobs) >= 12 || time.Since(j.Created) > 30*time.Minute {
				delete(w.jobs, id)
			}
		}
		j := job{ID: apphost.ID(), Kind: "inference", State: "running", Created: time.Now().UTC()}
		w.current = j.ID
		w.jobs[j.ID] = j
		taskCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		w.cancel = cancel
		w.done = make(chan struct{})
		done := w.done
		go func() {
			defer close(done)
			defer cancel()
			err := runCodex(taskCtx, data, g, cfg, t, func(output string, usage tokenUsage) {
				w.mu.Lock()
				defer w.mu.Unlock()
				item := w.jobs[j.ID]
				item.Output = output
				item.Usage = usage
				w.jobs[j.ID] = item
			})
			w.mu.Lock()
			defer w.mu.Unlock()
			item := w.jobs[j.ID]
			item.State = "completed"
			if err != nil {
				item.State = "failed"
				item.Detail = "The inference turn could not complete."
				if errors.Is(err, context.Canceled) {
					item.State = "cancelled"
					item.Detail = "Task cancelled."
				}
				if errors.Is(err, context.DeadlineExceeded) {
					item.Detail = "Task reached its 90-second limit."
				}
				// runCodex returns sanitized operational error messages.
				if taskCtx.Err() == nil {
					item.Detail = err.Error()
				}
			}
			w.jobs[j.ID] = item
			w.current = ""
			w.cancel = nil
		}()
		apphost.JSON(out, 202, j)
	})
	mux.HandleFunc("GET /jobs/{id}", func(out http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		defer w.mu.Unlock()
		j, found := w.jobs[r.PathValue("id")]
		if !found || (j.State != "running" && time.Since(j.Created) > 30*time.Minute) {
			delete(w.jobs, r.PathValue("id"))
			apphost.Problem(out, 404, "The operation is no longer available.")
			return
		}
		apphost.JSON(out, 200, j)
	})
	mux.HandleFunc("POST /jobs/{id}/cancel", func(out http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.current == r.PathValue("id") && w.cancel != nil {
			w.cancel()
		}
		apphost.JSON(out, 200, map[string]bool{"ok": true})
	})
	server := &http.Server{TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13},
		ReadHeaderTimeout: 4 * time.Second, ReadTimeout: 8 * time.Second, WriteTimeout: 12 * time.Second, MaxHeaderBytes: 16 << 10,
		Handler: http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
			if r.Host != e.Addr || !apphost.Equal(r.Header.Get("Authorization"), "Bearer "+e.Token) || r.Header.Get("Origin") != "" {
				http.Error(out, "Unauthorized", 401)
				return
			}
			mux.ServeHTTP(out, r)
		})}
	serverError := make(chan error, 1)
	go func() { serverError <- server.ServeTLS(l, "", "") }()
	select {
	case <-ctx.Done():
	case err = <-serverError:
		stop()
	}
	shutdownCtx, shutdown := context.WithTimeout(context.Background(), 8*time.Second)
	defer shutdown()
	_ = server.Shutdown(shutdownCtx)
	w.mu.Lock()
	done := w.done
	w.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-shutdownCtx.Done():
		}
	}
	return err
}

func workerCall(ctx context.Context, data, method, path string, body any) (int, []byte, error) {
	var e endpoint
	if err := readSecret(filepath.Join(data, "worker.dpapi"), &e); err != nil {
		return 0, nil, err
	}
	host, port, err := net.SplitHostPort(e.Addr)
	n, portErr := strconv.Atoi(port)
	if err != nil || portErr != nil || host != "127.0.0.1" || n < 1 || n > 65535 || len(e.Pin) != 64 || len(e.Token) != 96 {
		return 0, nil, errors.New("invalid local worker identity")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{
		MinVersion: tls.VersionTLS13,
		// The loopback server generates a new self-signed certificate on each
		// launch. Authenticate that exact certificate before sending credentials.
		InsecureSkipVerify: true,
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) != 1 || !apphost.Equal(fingerprint(state.PeerCertificates[0].Raw), e.Pin) {
				return errors.New("unexpected local worker identity")
			}
			return nil
		},
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://"+e.Addr+path, bytes.NewReader(payload))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+e.Token)
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	output, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return 0, nil, err
	}
	return res.StatusCode, output, nil
}
