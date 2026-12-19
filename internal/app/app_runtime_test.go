package app

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vaultory/internal/config"
)

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

type client struct {
	t    *testing.T
	base string
	c    *http.Client
}

func (c client) call(method, path, body string) (int, map[string]any) {
	c.t.Helper()
	req, err := http.NewRequest(method, c.base+path, strings.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Vaultory-CSRF", "1")
	resp, err := c.c.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(b, &out) // badan bukan JSON → out nil; pemanggil memeriksa kode status
	return resp.StatusCode, out
}

func data(m map[string]any) map[string]any { d, _ := m["data"].(map[string]any); return d }

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestEndToEndFilesBackupToTwoLocalAccounts(t *testing.T) {
	dataDir := t.TempDir()
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "hello.txt"), []byte("hello vaultory"), 0o644); err != nil {
		t.Fatal(err)
	}
	destA, destB := t.TempDir(), t.TempDir()

	t.Setenv("VAULTORY_MASTER_KEY", "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=") // 32 byte base64
	cfg := config.Default()
	cfg.DataDir = dataDir
	cfg.MasterKeyFile = filepath.Join(dataDir, "master.key")
	cfg.Server.Listen = freeAddr(t)
	cfg.Worker.PollIntervalMillis = 50

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, &cfg, "test", quietLog()) }()

	jar, _ := cookiejar.New(nil)
	cl := client{t: t, base: "http://" + cfg.Server.Listen, c: &http.Client{Jar: jar, Timeout: 5 * time.Second}}
	deadline := time.Now().Add(5 * time.Second)
	for {
		req, _ := http.NewRequest("GET", cl.base+"/api/v1/health", nil)
		if resp, err := cl.c.Do(req); err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		select {
		case err := <-done:
			t.Fatalf("Run exited early: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("server did not start")
		}
		time.Sleep(50 * time.Millisecond)
	}

	// SPA tersemat (index hasil build atau placeholder bila frontend belum di-build) disajikan di "/" tanpa sesi,
	// termasuk query redirect OAuth; path API tak dikenal tetap 404 JSON.
	if resp, err := cl.c.Get(cl.base + "/?gdrive=ok"); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/html; charset=utf-8" {
			t.Fatalf("GET /: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
		}
	}
	if resp, err := cl.c.Get(cl.base + "/api/v1/nope"); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
		if resp.StatusCode != 404 || resp.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("GET /api/v1/nope: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
		}
	}

	if code, out := cl.call("POST", "/api/v1/auth/setup", `{"username":"admin","password":"a-long-password"}`); code != 200 && code != 201 {
		t.Fatalf("setup: %d %v", code, out)
	}
	if code, out := cl.call("POST", "/api/v1/auth/login", `{"username":"admin","password":"a-long-password"}`); code != 200 {
		t.Fatalf("login: %d %v", code, out)
	}

	// Semua grup rute yang dijaga dependensi di router harus terpasang oleh wiring app (bukan 404).
	for _, p := range []string{"/api/v1/storage-accounts", "/api/v1/connections", "/api/v1/jobs",
		"/api/v1/executions", "/api/v1/artifacts", "/api/v1/dashboard"} {
		if code, out := cl.call("GET", p, ""); code != 200 {
			t.Fatalf("GET %s: %d %v (route group not wired?)", p, code, out)
		}
	}

	var accIDs []string
	for i, dir := range []string{destA, destB} {
		cfgJSON, _ := json.Marshal(map[string]string{"base_path": dir})
		body := fmt.Sprintf(`{"name":"local-%d","provider":"local","config":%s,"secrets":{}}`, i+1, cfgJSON)
		code, out := cl.call("POST", "/api/v1/storage-accounts", body)
		if code != 200 && code != 201 {
			t.Fatalf("account: %d %v", code, out)
		}
		accIDs = append(accIDs, data(out)["id"].(string))
	}
	srcJSON, _ := json.Marshal(src)
	jobBody := fmt.Sprintf(`{"name":"Docs","job_type":"files","files_config":{"paths":[%s]},"destinations":[{"account_id":%q,"remote_dir":"bk"},{"account_id":%q,"remote_dir":"bk"}]}`,
		srcJSON, accIDs[0], accIDs[1])
	code, out := cl.call("POST", "/api/v1/jobs", jobBody)
	if code != 201 {
		t.Fatalf("job: %d %v", code, out)
	}
	jobID := data(out)["id"].(string)

	code, out = cl.call("POST", "/api/v1/jobs/"+jobID+"/run", "")
	if code != 202 {
		t.Fatalf("run: %d %v", code, out)
	}
	execID := data(out)["id"].(string)

	var status string
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		_, out = cl.call("GET", "/api/v1/executions/"+execID, "")
		status, _ = data(out)["status"].(string)
		if status == "succeeded" || status == "failed" || status == "partial" {
			break
		}
	}
	if status != "succeeded" {
		t.Fatalf("status = %q, detail: %v", status, out)
	}
	for _, dir := range []string{destA, destB} {
		matches, _ := filepath.Glob(filepath.Join(dir, "bk", "docs", "docs-*.zip"))
		if len(matches) != 1 {
			t.Fatalf("expected one zip under %s, got %v", dir, matches)
		}
	}

	// Stream SSE yang masih terbuka tidak boleh menahan shutdown (hub.Close lewat RegisterOnShutdown).
	sseCtx, sseCancel := context.WithCancel(context.Background())
	defer sseCancel()
	req, _ := http.NewRequestWithContext(sseCtx, "GET", cl.base+"/api/v1/events", nil)
	sse := &http.Client{Jar: jar} // tanpa Timeout: stream berumur panjang
	resp, err := sse.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("events: %d", resp.StatusCode)
	}
	streamEnded := make(chan struct{})
	go func() {
		defer close(streamEnded)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
		}
	}()

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(10 * time.Second): // batas shutdown HTTP 15 detik: stream yang tidak ditutup akan melewatinya
		t.Fatal("graceful shutdown timed out")
	}
	select {
	case <-streamEnded:
	case <-time.After(5 * time.Second):
		t.Fatal("SSE stream must end on shutdown")
	}
}
