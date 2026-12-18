package process

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// TestHelperProcess dipanggil sebagai proses anak oleh test lain; bukan test sungguhan.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER") != "1" {
		return
	}
	switch os.Getenv("HELPER_MODE") {
	case "stdout":
		fmt.Fprint(os.Stdout, "hello-dump")
	case "fail":
		fmt.Fprint(os.Stderr, "boom password=hunter2 end")
		os.Exit(3)
	case "sleep":
		time.Sleep(30 * time.Second)
	case "env":
		fmt.Fprint(os.Stdout, os.Getenv("MY_SETTING"))
	case "args":
		for i, a := range os.Args {
			if a == "--" {
				fmt.Fprint(os.Stdout, strings.Join(os.Args[i+1:], "|"))
			}
		}
	}
	os.Exit(0)
}

func helper(mode string, env ...string) Spec {
	return Spec{
		Path: os.Args[0],
		Args: []string{"-test.run=TestHelperProcess"},
		Env:  append([]string{"GO_WANT_HELPER=1", "HELPER_MODE=" + mode}, env...),
	}
}

func TestRunCapturesStdout(t *testing.T) {
	var out bytes.Buffer
	res, err := Run(context.Background(), helper("stdout"), &out)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if out.String() != "hello-dump" {
		t.Fatalf("stdout = %q", out.String())
	}
}

func TestRunNonZeroExitRedactsStderr(t *testing.T) {
	spec := helper("fail")
	spec.Redact = []string{"hunter2"}
	res, err := Run(context.Background(), spec, nil)
	if err == nil || res.ExitCode != 3 {
		t.Fatalf("want exit 3 error, got res=%+v err=%v", res, err)
	}
	if strings.Contains(res.Stderr, "hunter2") || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("secret leaked: stderr=%q err=%v", res.Stderr, err)
	}
	if !strings.Contains(res.Stderr, "boom") {
		t.Fatalf("stderr lost: %q", res.Stderr)
	}
}

func TestRunCancelKillsProcess(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := Run(ctx, helper("sleep"), nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want deadline exceeded, got %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("process not killed promptly: %v", time.Since(start))
	}
}

func TestRunPassesEnv(t *testing.T) {
	var out bytes.Buffer
	if _, err := Run(context.Background(), helper("env", "MY_SETTING=abc"), &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "abc" {
		t.Fatalf("env = %q", out.String())
	}
}

func TestRunDoesNotInvokeShell(t *testing.T) {
	spec := helper("args")
	spec.Args = append(spec.Args, "--", "a; echo pwned", "$HOME", "`id`")
	var out bytes.Buffer
	if _, err := Run(context.Background(), spec, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "a; echo pwned|$HOME|`id`" {
		t.Fatalf("args mangled: %q", out.String())
	}
}

func TestRunMissingBinary(t *testing.T) {
	_, err := Run(context.Background(), Spec{Path: "definitely-not-a-real-binary-xyz"}, nil)
	if err == nil {
		t.Fatal("expected error")
	}
}
