package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

func fingerprint(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }

func writeFile(path string, value []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".write-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(value)
	if writeErr == nil {
		writeErr = f.Sync()
	}
	if err = errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func readJSON(path string, dst any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

func writeJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeFile(path, b)
}

type providerConfig struct {
	Key           string `json:"key"`
	Model         string `json:"model"`
	DailyRequests int    `json:"dailyRequests"`
}

var modelName = regexp.MustCompile(`^deepseek-[a-z0-9][a-z0-9.-]{0,60}$`)

func validKey(s string) bool {
	return strings.HasPrefix(s, "sk-") && len(s) >= 12 && len(s) <= 256 &&
		!strings.ContainsFunc(s, func(r rune) bool { return r < 33 || r > 126 })
}

func readProvider(data string) (providerConfig, error) {
	var cfg providerConfig
	err := readSecret(filepath.Join(data, "provider.dpapi"), &cfg)
	return cfg, err
}

type job struct {
	ID      string     `json:"id"`
	Kind    string     `json:"kind"`
	State   string     `json:"state"`
	Detail  string     `json:"detail,omitempty"`
	Output  string     `json:"output,omitempty"`
	Usage   tokenUsage `json:"usage"`
	Created time.Time  `json:"created"`
}

type task struct {
	Prompt  string `json:"prompt"`
	File    string `json:"file,omitempty"`
	Consent bool   `json:"consent"`
}

type tokenUsage struct {
	Input  int64 `json:"input"`
	Output int64 `json:"output"`
}

type auditEntry struct {
	At     string `json:"at"`
	Action string `json:"action"`
	Result string `json:"result"`
}
