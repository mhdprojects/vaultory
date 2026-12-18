package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
)

func TestCleanKey(t *testing.T) {
	good := []string{"a.zip", "dir/a.zip", "db-a/job/20260101-a.zip", "dir/file:1.zip"}
	for _, k := range good {
		if got, err := CleanKey(k); err != nil || got != k {
			t.Errorf("CleanKey(%q) = %q, %v", k, got, err)
		}
	}
	bad := []string{"", ".", "..", "../x", "a/../b", "/abs", "a//b", `a\b`, "a/\x00b", "a/",
		"./a", "a/./b", "a/..", "\x00", "a\nb", "a\r\nDELE x", "a\x7fb", "a\x1fb", "a\xffb",
		strings.Repeat("a", 1025), strings.Repeat("a", 256), strings.Repeat(strings.Repeat("a", 200)+"/", 6) + "a"}
	for _, k := range bad {
		if _, err := CleanKey(k); err == nil {
			t.Errorf("CleanKey(%q) must fail", k)
		} else if !errors.Is(err, ErrInvalidKey) {
			t.Errorf("CleanKey(%q) error must wrap ErrInvalidKey: %v", k, err)
		}
	}
}

func TestCleanPrefix(t *testing.T) {
	if p, err := CleanPrefix(""); err != nil || p != "" {
		t.Errorf("empty prefix: %q %v", p, err)
	}
	if p, err := CleanPrefix("dir/sub/"); err != nil || p != "dir/sub" {
		t.Errorf("trailing slash: %q %v", p, err)
	}
	if _, err := CleanPrefix("../x"); !errors.Is(err, ErrInvalidKey) {
		t.Error("traversal prefix must fail with ErrInvalidKey")
	}
	if _, err := CleanPrefix("a\nb/"); !errors.Is(err, ErrInvalidKey) {
		t.Error("control char prefix must fail")
	}
}

func TestJoinKey(t *testing.T) {
	cases := []struct {
		in   []string
		want string
	}{
		{[]string{"a", "b.zip"}, "a/b.zip"},
		{[]string{"", "b.zip"}, "b.zip"},
		{[]string{"/a/", "/b/", "c.zip"}, "a/b/c.zip"},
	}
	for _, c := range cases {
		if got := JoinKey(c.in...); got != c.want {
			t.Errorf("JoinKey(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestCtxReaderStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	r := CtxReader(ctx, strings.NewReader("hello world"))
	buf := make([]byte, 5)
	if _, err := r.Read(buf); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := r.Read(buf); !errors.Is(err, context.Canceled) {
		t.Fatalf("want Canceled, got %v", err)
	}
	if _, err := io.ReadAll(CtxReader(context.Background(), strings.NewReader("x"))); err != nil {
		t.Fatal(err)
	}
}

func TestSecretsMergeAndSet(t *testing.T) {
	old := Secrets{Password: "p", RefreshToken: "r"}
	merged := old.Merge(Secrets{Password: "new", AccessKey: "ak"})
	if merged.Password != "new" || merged.RefreshToken != "r" || merged.AccessKey != "ak" {
		t.Fatal("merge wrong")
	}
	set := merged.Set()
	if !set["password"] || !set["refresh_token"] || !set["access_key"] || set["secret_key"] {
		t.Fatalf("set flags wrong: %v", set)
	}
	if (Secrets{}).IsEmpty() != true || merged.IsEmpty() {
		t.Fatal("IsEmpty wrong")
	}
}

func TestHostKeyErrorMessage(t *testing.T) {
	e := &HostKeyError{Fingerprint: "SHA256:abc"}
	if !strings.Contains(e.Error(), "SHA256:abc") {
		t.Fatal(e.Error())
	}
	var target *HostKeyError
	if !errors.As(error(e), &target) {
		t.Fatal("errors.As must work")
	}
}

func TestSecretsRedacted(t *testing.T) {
	s := Secrets{Password: "pw-SECRET1", PrivateKey: "pk-SECRET2", Passphrase: "pp-SECRET3",
		ClientSecret: "cs-SECRET4", RefreshToken: "rt-SECRET5", AccessKey: "ak-SECRET6", SecretKey: "sk-SECRET7"}
	outs := []string{
		fmt.Sprintf("%v", s), fmt.Sprintf("%+v", s), fmt.Sprintf("%#v", s),
		fmt.Sprintf("%v", &s), fmt.Sprintf("%+v", &s), fmt.Sprintf("%#v", &s), s.String(), s.GoString(),
	}
	var buf bytes.Buffer
	slog.New(slog.NewTextHandler(&buf, nil)).Info("x", "s", s)
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "s", s)
	outs = append(outs, buf.String())
	for _, o := range outs {
		if strings.Contains(o, "SECRET") {
			t.Errorf("secret leaked: %s", o)
		}
	}
	if !strings.Contains(s.String(), "[REDACTED]") || !strings.Contains((Secrets{}).String(), "<empty>") {
		t.Errorf("unexpected redacted form: %s / %s", s.String(), Secrets{}.String())
	}
}
