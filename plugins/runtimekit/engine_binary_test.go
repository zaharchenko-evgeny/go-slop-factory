package runtimekit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

// engineServer serves one release asset and its sidecar, and counts the requests it answered.
func engineServer(t *testing.T, body []byte, sum string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/o/r/1.0.0/factory-linux-arm64", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write(body)
	})
	mux.HandleFunc("/o/r/1.0.0/factory-linux-arm64.sha256", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(sum + "  factory-linux-arm64\n"))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	old := engineReleaseURL
	engineReleaseURL = func(repo, version string) string { return srv.URL + "/" + repo + "/" + version }
	t.Cleanup(func() { engineReleaseURL = old })
	t.Setenv(FactoryLinuxBinEnv, "")
	return srv, &hits
}

func digest(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestEnsureEngineBinaryDownloadsAndCaches(t *testing.T) {
	body := []byte("#!/bin/sh\necho factory\n")
	_, hits := engineServer(t, body, digest(body))
	cache := t.TempDir()
	engine := EngineSpec{Version: "1.0.0", Repo: "o/r"}

	bin, err := EnsureEngineBinary(context.Background(), engine, "darwin", "arm64", cache)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(cache, "engine", "1.0.0", "linux-arm64", "factory")
	if bin != want {
		t.Fatalf("bin = %q, want %q", bin, want)
	}
	got, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(body) {
		t.Fatalf("binary = %q, want %q", got, body)
	}
	if st, err := os.Stat(bin); err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("mode = %v, err = %v; want 0755", st.Mode(), err)
	}

	// A second call answers from the cache and makes no request.
	before := hits.Load()
	again, err := EnsureEngineBinary(context.Background(), engine, "darwin", "arm64", cache)
	if err != nil || again != bin {
		t.Fatalf("cached call = %q, %v", again, err)
	}
	if n := hits.Load() - before; n != 0 {
		t.Fatalf("cached call made %d requests", n)
	}
}

func TestEnsureEngineBinaryRejectsABadDigest(t *testing.T) {
	body := []byte("#!/bin/sh\necho factory\n")
	_, _ = engineServer(t, body, digest([]byte("other")))
	cache := t.TempDir()
	bin, err := EnsureEngineBinary(context.Background(), EngineSpec{Version: "1.0.0", Repo: "o/r"}, "darwin", "arm64", cache)
	if err == nil || !strings.Contains(err.Error(), "digest") {
		t.Fatalf("err = %v", err)
	}
	if bin != "" {
		t.Fatalf("bin = %q, want empty", bin)
	}
	final := filepath.Join(cache, "engine", "1.0.0", "linux-arm64", "factory")
	if _, err := os.Stat(final); !os.IsNotExist(err) {
		t.Fatalf("a failed download left %s behind", final)
	}
	entries, err := os.ReadDir(filepath.Dir(final))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}

func TestEnsureEngineBinaryNeedsAPinOffLinux(t *testing.T) {
	t.Setenv(FactoryLinuxBinEnv, "")
	_, err := EnsureEngineBinary(context.Background(), EngineSpec{}, "darwin", "arm64", t.TempDir())
	if err == nil {
		t.Fatal("want an error without a pinned engine")
	}
	for _, want := range []string{"engine", FactoryLinuxBinEnv} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want it to name %q", err, want)
		}
	}
}

func TestEngineReleaseURLStripsTheGitHubPrefix(t *testing.T) {
	for _, repo := range []string{"o/r", "github.com/o/r"} {
		if got, want := engineReleaseURL(repo, "1.0.0"), "https://github.com/o/r/releases/download/v1.0.0"; got != want {
			t.Fatalf("engineReleaseURL(%q) = %q, want %q", repo, got, want)
		}
	}
}

func TestEngineCacheDirHonoursXDG(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", dir)
	if got, want := EngineCacheDir(), filepath.Join(dir, "factory"); got != want {
		t.Fatalf("EngineCacheDir() = %q, want %q", got, want)
	}
	t.Setenv("XDG_CACHE_HOME", "")
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	if got, want := EngineCacheDir(), filepath.Join(home, ".cache", "factory"); got != want {
		t.Fatalf("EngineCacheDir() = %q, want %q", got, want)
	}
}

func TestEnsureEngineBinaryHonoursTheExplicitBinary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "factory")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(FactoryLinuxBinEnv, path)
	got, err := EnsureEngineBinary(context.Background(), EngineSpec{Version: "1.0.0", Repo: "o/r"}, "darwin", "arm64", t.TempDir())
	if err != nil || got != path {
		t.Fatalf("got = %q, %v; want %q", got, err, path)
	}
}

func TestEnsureEngineBinaryRejectsAMissingExplicitBinary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent")
	t.Setenv(FactoryLinuxBinEnv, path)
	_, err := EnsureEngineBinary(context.Background(), EngineSpec{Version: "1.0.0", Repo: "o/r"}, "darwin", "arm64", t.TempDir())
	if err == nil || !strings.Contains(err.Error(), FactoryLinuxBinEnv) {
		t.Fatalf("err = %v, want it to name %s", err, FactoryLinuxBinEnv)
	}
}

func TestEnsureEngineBinaryUsesTheRunningBinaryOnLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the running binary is only a linux engine on a linux host")
	}
	t.Setenv(FactoryLinuxBinEnv, "")
	got, err := EnsureEngineBinary(context.Background(), EngineSpec{}, "linux", runtime.GOARCH, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := os.Executable(); got != want {
		t.Fatalf("got = %q, want %q", got, want)
	}
}
