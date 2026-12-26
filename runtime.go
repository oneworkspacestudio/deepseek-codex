package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/oneworkspacestudio/one-workspace/pkg/apphost"
)

const (
	codexVersion = "0.180.0"
	archiveSize  = 209374184
	archiveHash  = "d2a45511115ca306fe7827d55e202af3ac25a200962a6ac4cdbb35a621dcfa8b"
	archiveURL   = "https://github.com/openai/codex/releases/download/rust-v0.180.0/codex-package-x86_64-pc-windows-msvc.tar.gz"
)

//go:embed runtime-files.json
var inventoryJSON []byte

type member struct {
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

var inventory = func() map[string]member {
	var result map[string]member
	if err := json.Unmarshal(bytes.TrimPrefix(inventoryJSON, []byte{0xef, 0xbb, 0xbf}), &result); err != nil {
		panic("invalid embedded runtime inventory")
	}
	return result
}()

func runtimeDir(data string) string { return filepath.Join(data, "runtime", codexVersion) }

func verifyRuntime(root string) error {
	seen := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err = apphost.RejectReparse(path); err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		expected, found := inventory[filepath.ToSlash(relative)]
		if !found || !entry.Type().IsRegular() {
			return errors.New("unexpected file in the Codex package")
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		if err = verifyBytes(f, expected.Bytes, expected.SHA256); err != nil {
			return err
		}
		seen++
		return nil
	})
	if err != nil {
		return err
	}
	if seen != len(inventory) {
		return errors.New("Codex package is incomplete")
	}
	return nil
}

func verifyBytes(r io.Reader, size int64, sha string) error {
	sum := sha256.New()
	n, err := io.Copy(sum, io.LimitReader(r, size+1))
	if err != nil {
		return err
	}
	if n != size || hex.EncodeToString(sum.Sum(nil)) != sha {
		return errors.New("Codex package failed integrity verification")
	}
	return nil
}

func fetchRuntime(ctx context.Context, parent string) (*os.File, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport, Timeout: 12 * time.Minute,
		CheckRedirect: func(r *http.Request, previous []*http.Request) error {
			host := r.URL.Host
			if len(previous) >= 4 || r.URL.Scheme != "https" || r.URL.User != nil ||
				(host != "github.com" && host != "release-assets.githubusercontent.com" && host != "objects.githubusercontent.com") {
				return errors.New("unapproved runtime download redirect")
			}
			return nil
		},
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, archiveURL, nil)
	res, err := client.Do(req)
	if err != nil {
		return nil, errors.New("could not reach the official Codex release")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("official runtime download returned HTTP %d", res.StatusCode)
	}
	f, err := os.CreateTemp(parent, ".codex-package-")
	if err != nil {
		return nil, err
	}
	if _, err = io.Copy(f, io.LimitReader(res.Body, archiveSize+1)); err != nil {
		f.Close()
		os.Remove(f.Name())
		return nil, errors.New("runtime download was interrupted")
	}
	return f, nil
}

func installRuntime(ctx context.Context, data, localArchive string) error {
	root := runtimeDir(data)
	if _, err := os.Stat(root); err == nil {
		return verifyRuntime(root)
	}
	parent := filepath.Dir(root)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return err
	}
	release, err := lockFile(filepath.Join(parent, "install.lock"))
	if err != nil {
		return errors.New("runtime installation already in progress")
	}
	defer release()
	if _, err := os.Stat(root); err == nil {
		return verifyRuntime(root)
	}
	var archive *os.File
	if localArchive == "" {
		archive, err = fetchRuntime(ctx, parent)
	} else {
		archive, err = os.Open(localArchive)
	}
	if err != nil {
		return err
	}
	defer func() {
		archive.Close()
		if localArchive == "" {
			os.Remove(archive.Name())
		}
	}()
	if _, err = archive.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err = verifyBytes(archive, archiveSize, archiveHash); err != nil {
		return err
	}
	if _, err = archive.Seek(0, io.SeekStart); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(parent, ".install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err = unpackRuntime(archive, stage); err != nil {
		return err
	}
	if err = verifyRuntime(stage); err != nil {
		return err
	}
	return os.Rename(stage, root)
}

func unpackRuntime(archive io.Reader, target string) error {
	gz, err := gzip.NewReader(archive)
	if err != nil {
		return err
	}
	defer gz.Close()
	reader := tar.NewReader(gz)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if header.Typeflag == tar.TypeDir {
			continue
		}
		name := strings.TrimPrefix(header.Name, "./")
		expected, allowed := inventory[name]
		if !allowed || header.Typeflag != tar.TypeReg || header.Size != expected.Bytes {
			return errors.New("unrecognized member in the pinned Codex archive")
		}
		targetFile := filepath.Join(target, filepath.FromSlash(name))
		if err = os.MkdirAll(filepath.Dir(targetFile), 0700); err != nil {
			return err
		}
		f, err := os.OpenFile(targetFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, reader)
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			return errors.Join(err, closeErr)
		}
	}
}
