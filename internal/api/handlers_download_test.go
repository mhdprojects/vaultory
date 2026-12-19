package api

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vaultory/internal/executions"
)

func TestExecutionDownload(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	ctx := context.Background()

	base := t.TempDir()
	body := fmt.Sprintf(`{"name":"dl-local","provider":"local","config":{"base_path":%q},"secrets":{}}`, strings.ReplaceAll(base, `\`, `/`))
	acc := decodeID(t, e.do(t, "POST", "/api/v1/storage-accounts", body, true, c))
	x := mustEnqueue(t, e, newJob(t, e, c))
	if _, err := e.execs.SaveArtifact(ctx, executionsArtifact(x.ID)); err != nil {
		t.Fatal(err)
	}
	if err := e.execs.CreateDestinations(ctx, x.ID, []executions.DestSpec{{AccountID: acc, ObjectKey: "pg/x.zip"}}); err != nil {
		t.Fatal(err)
	}
	dests, err := e.execs.Destinations(ctx, x.ID)
	if err != nil || len(dests) != 1 {
		t.Fatalf("destinations: %v %v", dests, err)
	}
	dest := dests[0].ID
	url := "/api/v1/executions/" + x.ID + "/destinations/" + dest + "/download"

	// belum sukses → 409
	if r := e.do(t, "GET", url, "", false, c); r.Code != 409 {
		t.Fatalf("pending dest: %d %s", r.Code, r.Raw)
	}
	if err := e.execs.MarkDestUploading(ctx, dest); err != nil {
		t.Fatal(err)
	}
	if err := e.execs.MarkDestSucceeded(ctx, dest, 5); err != nil {
		t.Fatal(err)
	}
	// sukses tapi berkas tidak ada → 404
	if r := e.do(t, "GET", url, "", false, c); r.Code != 404 {
		t.Fatalf("missing file: %d %s", r.Code, r.Raw)
	}
	if err := os.MkdirAll(filepath.Join(base, "pg"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "pg", "x.zip"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := e.do(t, "GET", url, "", false, c)
	if r.Code != 200 || r.Raw != "hello" {
		t.Fatalf("download: %d %q", r.Code, r.Raw)
	}
	// daftar eksekusi membawa id destinasi yang bisa diunduh
	if l := e.do(t, "GET", "/api/v1/executions", "", false, c); !strings.Contains(l.Raw, `"download_dest_id":"`+dest+`"`) {
		t.Fatalf("list lacks download_dest_id: %s", l.Raw)
	}
	// tanpa sesi → 401; id tak dikenal / destinasi eksekusi lain → 404
	if r := e.do(t, "GET", url, "", false); r.Code != 401 {
		t.Fatalf("no auth: %d", r.Code)
	}
	if r := e.do(t, "GET", "/api/v1/executions/"+x.ID+"/destinations/nope/download", "", false, c); r.Code != 404 {
		t.Fatalf("unknown dest: %d", r.Code)
	}
	if r := e.do(t, "GET", "/api/v1/executions/nope/destinations/"+dest+"/download", "", false, c); r.Code != 404 {
		t.Fatalf("unknown exec: %d", r.Code)
	}
	// destinasi dihapus (retention) → 409 dan hilang dari daftar
	if err := e.execs.MarkDestDeleted(ctx, dest); err != nil {
		t.Fatal(err)
	}
	if r := e.do(t, "GET", url, "", false, c); r.Code != 409 {
		t.Fatalf("deleted dest: %d", r.Code)
	}
	if l := e.do(t, "GET", "/api/v1/executions", "", false, c); strings.Contains(l.Raw, "download_dest_id") {
		t.Fatalf("deleted dest still listed: %s", l.Raw)
	}
}
