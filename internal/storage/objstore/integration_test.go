//go:build integration

package objstore

import (
	"context"
	"os"
	"strings"
	"testing"

	"vaultory/internal/storage"
)

// Jalankan: docker run -p 9000:9000 -e MINIO_ROOT_USER=minio -e MINIO_ROOT_PASSWORD=minio12345 minio/minio server /data
// lalu buat bucket "vaultory-test" (mc mb) dan set:
//
//	VAULTORY_TEST_S3_ENDPOINT=http://127.0.0.1:9000 VAULTORY_TEST_S3_KEY=minio VAULTORY_TEST_S3_SECRET=minio12345
func TestMinIORoundTrip(t *testing.T) {
	endpoint := os.Getenv("VAULTORY_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("VAULTORY_TEST_S3_ENDPOINT not set")
	}
	p, err := NewS3(S3Config{Bucket: "vaultory-test", Endpoint: endpoint, PathStyle: true, Prefix: "it"},
		storage.Secrets{AccessKey: os.Getenv("VAULTORY_TEST_S3_KEY"), SecretKey: os.Getenv("VAULTORY_TEST_S3_SECRET")})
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
	if len(list) != 1 || list[0].Key != "job/x.zip" {
		t.Fatalf("list %+v", list)
	}
	if err := p.Delete(ctx, "job/x.zip"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Stat(ctx, "job/x.zip"); err != storage.ErrNotFound {
		t.Fatalf("after delete: %v", err)
	}
}
