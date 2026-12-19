package api

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"
)

func TestMapStoreErrorCancelledRequestIsQuiet(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest("POST", "/api/v1/jobs/x/retention-apply", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	mapStoreError(w, req, fmt.Errorf("apply: %w", context.Canceled))
	if w.Code != statusClientClosedRequest {
		t.Fatalf("want %d, got %d %s", statusClientClosedRequest, w.Code, w.Body)
	}

	// ctx error yang bukan dari request (mis. timeout internal) tetap 500
	req = httptest.NewRequest("POST", "/x", nil)
	w = httptest.NewRecorder()
	mapStoreError(w, req, context.DeadlineExceeded)
	if w.Code != 500 {
		t.Fatalf("internal deadline must stay 500, got %d", w.Code)
	}
}
