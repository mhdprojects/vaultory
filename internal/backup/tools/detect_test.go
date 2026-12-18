package tools

import (
	"context"
	"fmt"
	"os"
	"testing"
)

// TestMain lets the test binary double as a fake dump tool: when
// FAKE_TOOL_OUTPUT is set it prints that text for "--version" and exits.
func TestMain(m *testing.M) {
	if out := os.Getenv("FAKE_TOOL_OUTPUT"); out != "" || os.Getenv("FAKE_TOOL_FAIL") == "1" {
		if os.Getenv("FAKE_TOOL_FAIL") == "1" {
			fmt.Fprintln(os.Stderr, "boom")
			os.Exit(3)
		}
		fmt.Println(out)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestDetectVersion(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_TOOL_OUTPUT", "pg_dump (PostgreSQL) 16.2")
	v, err := DetectVersion(context.Background(), self)
	if err != nil {
		t.Fatal(err)
	}
	if v.Major != 16 || v.Minor != 2 || v.Flavor != FlavorPostgres {
		t.Fatalf("got %+v", v)
	}

	t.Setenv("FAKE_TOOL_OUTPUT", "no version here")
	if _, err := DetectVersion(context.Background(), self); err == nil {
		t.Fatal("expected parse error")
	}

	t.Setenv("FAKE_TOOL_OUTPUT", "")
	t.Setenv("FAKE_TOOL_FAIL", "1")
	if _, err := DetectVersion(context.Background(), self); err == nil {
		t.Fatal("expected exit error")
	}

	if _, err := DetectVersion(context.Background(), self+".missing"); err == nil {
		t.Fatal("expected error for missing binary")
	}
}
