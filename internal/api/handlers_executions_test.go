package api

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"vaultory/internal/domain"
	"vaultory/internal/events"
	"vaultory/internal/executions"
)

// newJob membuat akun, koneksi, dan satu job lewat API; mengembalikan id job.
func newJob(t *testing.T, e *testEnv, c *http.Cookie) string {
	t.Helper()
	a1, _, conn := seedAccountsAndConn(t, e, c)
	return createJob(t, e, c, jobBody(conn, a1))
}

func executionsArtifact(id string) executions.Artifact {
	return executions.Artifact{ExecutionID: id, FileName: "x.zip", SizeBytes: 1, SHA256: strings.Repeat("a", 64), StagingPath: "/secret/staging/x.zip"}
}

func mustEnqueue(t *testing.T, e *testEnv, jobID string) executions.Execution {
	t.Helper()
	x, err := e.execs.Enqueue(context.Background(), jobID, domain.TriggerManual, true)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func TestExecutionListDetailLogs(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	jobID := newJob(t, e, c)
	x := mustEnqueue(t, e, jobID)
	if err := e.execs.AddLog(context.Background(), x.ID, "info", "dumping", "hello log"); err != nil {
		t.Fatal(err)
	}

	r := e.do(t, "GET", "/api/v1/executions?job_id="+jobID+"&limit=10", "", false, c)
	if r.Code != 200 || !strings.Contains(r.Raw, x.ID) || !strings.Contains(r.Raw, "Nightly PG") {
		t.Fatalf("list: %d %s", r.Code, r.Raw)
	}
	r = e.do(t, "GET", "/api/v1/executions/"+x.ID, "", false, c)
	if r.Code != 200 || !strings.Contains(r.Raw, `"destinations"`) || !strings.Contains(r.Raw, `"queued"`) {
		t.Fatalf("detail: %d %s", r.Code, r.Raw)
	}
	r = e.do(t, "GET", "/api/v1/executions/"+x.ID+"/logs", "", false, c)
	if r.Code != 200 || !strings.Contains(r.Raw, "hello log") {
		t.Fatalf("logs: %d %s", r.Code, r.Raw)
	}
	if r := e.do(t, "GET", "/api/v1/executions/nope", "", false, c); r.Code != 404 {
		t.Fatalf("missing: %d", r.Code)
	}
	if r := e.do(t, "GET", "/api/v1/executions/nope/logs", "", false, c); r.Code != 404 {
		t.Fatalf("missing logs: %d", r.Code)
	}
	// Parameter query tidak valid → 422 "validation", konsisten dengan mapStoreError.
	for _, q := range []string{"status=bogus", "limit=abc", "before=nope"} {
		if r := e.do(t, "GET", "/api/v1/executions?"+q, "", false, c); r.Code != 422 || errCode(r) != "validation" {
			t.Fatalf("%s: %d %s", q, r.Code, r.Raw)
		}
	}
	if r := e.do(t, "GET", "/api/v1/executions/"+x.ID+"/logs?after=x", "", false, c); r.Code != 422 || errCode(r) != "validation" {
		t.Fatalf("bad after: %d %s", r.Code, r.Raw)
	}
}

func TestExecutionDetailAndArtifactsHideStagingPath(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	x := mustEnqueue(t, e, newJob(t, e, c))
	if _, err := e.execs.SaveArtifact(context.Background(), executionsArtifact(x.ID)); err != nil {
		t.Fatal(err)
	}
	r := e.do(t, "GET", "/api/v1/executions/"+x.ID, "", false, c)
	if r.Code != 200 || !strings.Contains(r.Raw, `"x.zip"`) || strings.Contains(r.Raw, "/secret/staging") {
		t.Fatalf("detail: %d %s", r.Code, r.Raw)
	}
	r = e.do(t, "GET", "/api/v1/artifacts", "", false, c)
	if r.Code != 200 || !strings.Contains(r.Raw, x.ID) || strings.Contains(r.Raw, "/secret/staging") {
		t.Fatalf("artifacts: %d %s", r.Code, r.Raw)
	}
	if r := e.do(t, "GET", "/api/v1/artifacts?limit=-x", "", false, c); r.Code != 422 {
		t.Fatalf("bad limit: %d", r.Code)
	}
}

func TestCancelDelegatesToPool(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	jobID := newJob(t, e, c)
	x := mustEnqueue(t, e, jobID)
	e.pool.allow(x.ID)
	if r := e.do(t, "POST", "/api/v1/executions/"+x.ID+"/cancel", "", false, c); r.Code != 403 {
		t.Fatalf("cancel without csrf: %d", r.Code)
	}
	// Pool palsu tidak mengubah status: respons melaporkan status terkini, bukan mengasumsikan "cancelled".
	r := e.do(t, "POST", "/api/v1/executions/"+x.ID+"/cancel", "", true, c)
	if r.Code != 200 || !strings.Contains(r.Raw, `"cancel_requested":true`) || !strings.Contains(r.Raw, `"status":"queued"`) {
		t.Fatalf("cancel: %d %s", r.Code, r.Raw)
	}
	if r := e.do(t, "POST", "/api/v1/executions/nope/cancel", "", true, c); r.Code != 404 {
		t.Fatalf("unknown: %d", r.Code)
	}
	y := mustEnqueue(t, e, jobID) // tidak terdaftar di pool → ErrNotCancellable
	if r := e.do(t, "POST", "/api/v1/executions/"+y.ID+"/cancel", "", true, c); r.Code != 409 || errCode(r) != "invalid_state" {
		t.Fatalf("not cancellable: %d %s", r.Code, r.Raw)
	}
}

func TestRetryUploadRequeuesAndWakes(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	jobID := newJob(t, e, c)
	ctx := context.Background()
	x := mustEnqueue(t, e, jobID)
	if _, err := e.execs.Claim(ctx); err != nil {
		t.Fatal(err)
	}
	if r := e.do(t, "POST", "/api/v1/executions/"+x.ID+"/retry-upload", "", true, c); r.Code != 409 {
		t.Fatalf("running execution cannot be retried: %d", r.Code)
	}
	if err := e.execs.Finish(ctx, x.ID, domain.StatusFailed, "boom", 0, 0); err != nil {
		t.Fatal(err)
	}
	if r := e.do(t, "POST", "/api/v1/executions/"+x.ID+"/retry-upload", "", true, c); r.Code != 409 || errCode(r) != "no_artifact" {
		t.Fatalf("without artifact: %d %s", r.Code, r.Raw)
	}
	if e.pool.wakes.Load() != 0 {
		t.Fatal("failed retry must not wake the pool")
	}
	if _, err := e.execs.SaveArtifact(ctx, executionsArtifact(x.ID)); err != nil {
		t.Fatal(err)
	}
	r := e.do(t, "POST", "/api/v1/executions/"+x.ID+"/retry-upload", "", true, c)
	if r.Code != 202 || !strings.Contains(r.Raw, `"queued"`) {
		t.Fatalf("retry: %d %s", r.Code, r.Raw)
	}
	if e.pool.wakes.Load() == 0 {
		t.Fatal("pool must be woken")
	}
	if r := e.do(t, "POST", "/api/v1/executions/nope/retry-upload", "", true, c); r.Code != 404 {
		t.Fatalf("unknown: %d", r.Code)
	}
}

func TestArtifactsAndDashboard(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	if r := e.do(t, "GET", "/api/v1/artifacts", "", false, c); r.Code != 200 || !strings.Contains(r.Raw, `"data":[]`) {
		t.Fatalf("artifacts: %d %s", r.Code, r.Raw)
	}
	r := e.do(t, "GET", "/api/v1/dashboard", "", false, c)
	if r.Code != 200 || !strings.Contains(r.Raw, `"tracked_bytes"`) || !strings.Contains(r.Raw, `"health"`) {
		t.Fatalf("dashboard: %d %s", r.Code, r.Raw)
	}
}

func TestExecutionRoutesRequireAuth(t *testing.T) {
	e := newFullEnv(t)
	for _, p := range []string{"/api/v1/executions", "/api/v1/executions/x", "/api/v1/executions/x/logs",
		"/api/v1/artifacts", "/api/v1/dashboard", "/api/v1/events"} {
		if r := e.do(t, "GET", p, "", false); r.Code != 401 {
			t.Fatalf("%s: want 401, got %d", p, r.Code)
		}
	}
	for _, p := range []string{"/api/v1/executions/x/cancel", "/api/v1/executions/x/retry-upload"} {
		if r := e.do(t, "POST", p, "", true); r.Code != 401 {
			t.Fatalf("%s: want 401, got %d", p, r.Code)
		}
	}
}

func TestExecutionRoutesAbsentWithoutDeps(t *testing.T) {
	e := newEnv(t) // hanya Auth
	c := e.login(t)
	for _, p := range []string{"/api/v1/executions", "/api/v1/artifacts", "/api/v1/dashboard", "/api/v1/events"} {
		if r := e.do(t, "GET", p, "", false, c); r.Code != 404 {
			t.Fatalf("%s: want 404, got %d", p, r.Code)
		}
	}
}

// openEvents membuka stream SSE dan menunggu komentar ": connected" (dikirim setelah subscribe).
func openEvents(t *testing.T, url string, c *http.Cookie) (*http.Response, <-chan string, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	if c != nil {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); resp.Body.Close() })
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("status %d type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if resp.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("cache-control %q", resp.Header.Get("Cache-Control"))
	}
	lines := make(chan string, 64)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	waitLine(t, lines, func(l string) bool { return l == ": connected" })
	return resp, lines, cancel
}

// waitLine membaca baris sampai match atau batas waktu; mengembalikan baris yang dilewati sebelum match.
func waitLine(t *testing.T, lines <-chan string, match func(string) bool) []string {
	t.Helper()
	deadline := time.After(5 * time.Second)
	var seen []string
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatalf("stream closed; seen %q", seen)
			}
			if match(l) {
				return seen
			}
			seen = append(seen, l)
		case <-deadline:
			t.Fatalf("timed out; seen %q", seen)
		}
	}
}

func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestEventsStreamDeliversPublishedEvents(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	_, lines, _ := openEvents(t, e.srv.URL+"/api/v1/events", c)

	// Tipe event dengan baris baru akan merusak framing SSE: harus dilewati.
	e.hub.Publish(events.Event{Type: "bad\nevent: injected", Data: 1})
	e.hub.Publish(events.Event{Type: "execution.updated", Data: map[string]any{"id": "x1"}})
	seen := waitLine(t, lines, func(l string) bool { return l == "event: execution.updated" })
	for _, l := range seen {
		if strings.Contains(l, "injected") || strings.HasPrefix(l, "event:") {
			t.Fatalf("unexpected line before event: %q", l)
		}
	}
	waitLine(t, lines, func(l string) bool { return l == `data: {"id":"x1"}` })
}

func TestEventsUnsubscribeOnDisconnect(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	resp, _, cancel := openEvents(t, e.srv.URL+"/api/v1/events", c)
	if n := e.hub.Len(); n != 1 {
		t.Fatalf("want 1 subscriber, got %d", n)
	}
	cancel()
	resp.Body.Close()
	waitFor(t, func() bool { return e.hub.Len() == 0 }, "subscriber removal after disconnect")
}

func TestEventsKeepalive(t *testing.T) {
	hub := events.NewHub()
	srv := httptest.NewServer(eventsHandler(hub, 10*time.Millisecond))
	t.Cleanup(srv.Close)
	_, lines, _ := openEvents(t, srv.URL, nil)
	waitLine(t, lines, func(l string) bool { return l == ": ping" })
}

func TestEventsRequireAuth(t *testing.T) {
	e := newFullEnv(t)
	if r := e.do(t, "GET", "/api/v1/events", "", false); r.Code != 401 {
		t.Fatalf("want 401, got %d", r.Code)
	}
}

// recvExecEvent menunggu satu event execution.updated dari hub untuk id tertentu.
func recvExecEvent(t *testing.T, ch <-chan events.Event, id string) map[string]any {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatal("hub closed")
			}
			d, _ := ev.Data.(map[string]any)
			if ev.Type == "execution.updated" && d["id"] == id {
				return d
			}
		case <-deadline:
			t.Fatalf("no execution.updated event for %s", id)
		}
	}
}

func TestCancelQueuedPublishesExecutionUpdated(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	jobID := newJob(t, e, c)
	x := mustEnqueue(t, e, jobID)
	e.pool.allow(x.ID)
	e.pool.onCancel = func(ctx context.Context, id string) {
		if _, err := e.execs.CancelQueued(ctx, id); err != nil {
			t.Error(err)
		}
	}
	ch, unsub := e.hub.Subscribe()
	defer unsub()
	r := e.do(t, "POST", "/api/v1/executions/"+x.ID+"/cancel", "", true, c)
	if r.Code != 200 || !strings.Contains(r.Raw, `"status":"cancelled"`) {
		t.Fatalf("cancel: %d %s", r.Code, r.Raw)
	}
	d := recvExecEvent(t, ch, x.ID)
	if d["status"] != domain.StatusCancelled || d["job_id"] != jobID {
		t.Fatalf("event payload: %v", d)
	}
}

func TestCancelStillRunningPublishesNothing(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	jobID := newJob(t, e, c)
	x := mustEnqueue(t, e, jobID)
	e.pool.allow(x.ID) // pool palsu tidak mengubah status: worker yang akan mengirim status akhir
	ch, unsub := e.hub.Subscribe()
	defer unsub()
	if r := e.do(t, "POST", "/api/v1/executions/"+x.ID+"/cancel", "", true, c); r.Code != 200 {
		t.Fatalf("cancel: %d %s", r.Code, r.Raw)
	}
	select {
	case ev := <-ch:
		t.Fatalf("unexpected event %v", ev)
	default:
	}
}

func TestRetryUploadPublishesExecutionUpdated(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	jobID := newJob(t, e, c)
	ctx := context.Background()
	x := mustEnqueue(t, e, jobID)
	if _, err := e.execs.Claim(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.execs.Finish(ctx, x.ID, domain.StatusFailed, "boom", 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := e.execs.SaveArtifact(ctx, executionsArtifact(x.ID)); err != nil {
		t.Fatal(err)
	}
	ch, unsub := e.hub.Subscribe()
	defer unsub()
	if r := e.do(t, "POST", "/api/v1/executions/"+x.ID+"/retry-upload", "", true, c); r.Code != 202 {
		t.Fatalf("retry: %d %s", r.Code, r.Raw)
	}
	d := recvExecEvent(t, ch, x.ID)
	if d["status"] != domain.StatusQueued || d["job_id"] != jobID {
		t.Fatalf("event payload: %v", d)
	}
}
