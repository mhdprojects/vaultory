//go:build integration

package ftp

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"

	"vaultory/internal/storage"
)

// Jalankan server uji, mis.:
//
//	docker run -d -p 2121:21 -p 30000-30009:30000-30009 -e PUBLICHOST=127.0.0.1 -e FTP_USER_NAME=bob -e FTP_USER_PASS=pw -e FTP_USER_HOME=/home/bob stilliard/pure-ftpd
//
// Set VAULTORY_TEST_FTP_ADDR=127.0.0.1:2121
func TestFTPRoundTrip(t *testing.T) {
	addr := os.Getenv("VAULTORY_TEST_FTP_ADDR")
	if addr == "" {
		t.Skip("VAULTORY_TEST_FTP_ADDR not set")
	}
	host, portStr, _ := strings.Cut(addr, ":")
	port, _ := strconv.Atoi(portStr)
	p, err := New(Config{Host: host, Port: port, Username: "bob", RemoteDir: "/home/bob/vaultory-it", TLSMode: "none"}, storage.Secrets{Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := p.Test(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Upload(ctx, "job/x.zip", strings.NewReader("hello"), 5); err != nil {
		t.Fatal(err)
	}
	obj, err := p.Stat(ctx, "job/x.zip")
	if err != nil || obj.Size != 5 {
		t.Fatalf("stat %+v %v", obj, err)
	}
	list, _ := p.List(ctx, "job")
	if len(list) != 1 {
		t.Fatalf("list %+v", list)
	}
	if err := p.Delete(ctx, "job/x.zip"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Stat(ctx, "job/x.zip"); err != storage.ErrNotFound {
		t.Fatalf("after delete: %v", err)
	}
}
