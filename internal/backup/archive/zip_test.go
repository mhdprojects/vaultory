package archive

import (
	"archive/zip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readZip(t *testing.T, path string) map[string]string {
	t.Helper()
	r, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	out := map[string]string{}
	for _, f := range r.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		out[f.Name] = string(b)
	}
	return out
}

func TestWriteStreamAndFile(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "note.txt")
	os.WriteFile(src, []byte("file-content"), 0o644)
	info, _ := os.Stat(src)

	final := filepath.Join(dir, "out", "a.zip")
	w, err := Create(final, 6)
	if err != nil {
		t.Fatal(err)
	}
	ew, err := w.NewEntry("db.sql")
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(ew, "SELECT 1;")
	if ew.N() != 9 {
		t.Fatalf("N = %d", ew.N())
	}
	if err := w.AddFile("1-docs/note.txt", src, info); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(final); err == nil {
		t.Fatal("final file must not exist before Close")
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(final + ".partial"); err == nil {
		t.Fatal("partial file must be gone after Close")
	}
	got := readZip(t, final)
	if got["db.sql"] != "SELECT 1;" || got["1-docs/note.txt"] != "file-content" {
		t.Fatalf("zip content wrong: %v", got)
	}
	if w.Files() != 2 || w.Bytes() != 9+12 {
		t.Fatalf("counters files=%d bytes=%d", w.Files(), w.Bytes())
	}
}

func TestLevelZeroUsesStore(t *testing.T) {
	final := filepath.Join(t.TempDir(), "s.zip")
	w, _ := Create(final, 0)
	ew, _ := w.NewEntry("x")
	io.WriteString(ew, strings.Repeat("a", 1000))
	w.Close()
	r, _ := zip.OpenReader(final)
	defer r.Close()
	if r.File[0].Method != zip.Store {
		t.Fatalf("method = %d, want Store", r.File[0].Method)
	}
}

func TestLevelValidation(t *testing.T) {
	if _, err := Create(filepath.Join(t.TempDir(), "x.zip"), 10); err == nil {
		t.Fatal("level 10 must be rejected")
	}
}

func TestUnsafeNamesRejected(t *testing.T) {
	w, _ := Create(filepath.Join(t.TempDir(), "x.zip"), 6)
	defer w.Abort()
	for _, bad := range []string{"", "../evil", "a/../../evil", "/abs", `a\b`, "C:/x", "a//b"} {
		if _, err := w.NewEntry(bad); err == nil {
			t.Errorf("name %q must be rejected", bad)
		}
	}
	for _, good := range []string{"ok/name.txt", "dir/file:1.txt", "1-docs/a b.txt"} {
		if _, err := w.NewEntry(good); err != nil {
			t.Errorf("valid name %q rejected: %v", good, err)
		}
	}
	if _, err := w.NewEntry(".."); !errors.Is(err, ErrUnsafeName) {
		t.Errorf("want ErrUnsafeName, got %v", err)
	}
}

func TestAbortRemovesPartial(t *testing.T) {
	final := filepath.Join(t.TempDir(), "x.zip")
	w, _ := Create(final, 6)
	w.NewEntry("a")
	w.Abort()
	if _, err := os.Stat(final + ".partial"); err == nil {
		t.Fatal("partial must be removed")
	}
	if _, err := os.Stat(final); err == nil {
		t.Fatal("final must not exist")
	}
	w.Abort() // idempoten
}

func TestValidate(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.zip")
	w, _ := Create(good, 6)
	ew, _ := w.NewEntry("a.txt")
	io.WriteString(ew, "x")
	w.Close()
	n, err := Validate(good)
	if err != nil || n != 1 {
		t.Fatalf("validate good: n=%d err=%v", n, err)
	}

	empty := filepath.Join(dir, "empty.zip")
	w2, _ := Create(empty, 6)
	w2.Close()
	if _, err := Validate(empty); err == nil {
		t.Error("empty zip must be invalid")
	}

	notzip := filepath.Join(dir, "no.zip")
	os.WriteFile(notzip, []byte("not a zip"), 0o644)
	if _, err := Validate(notzip); err == nil {
		t.Error("garbage must be invalid")
	}
}

func TestValidateDetectsCorruptedData(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.zip")
	w, _ := Create(p, 0)
	ew, _ := w.NewEntry("a.txt")
	io.WriteString(ew, strings.Repeat("hello world ", 50))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Validate(p); err != nil {
		t.Fatalf("intact zip must validate: %v", err)
	}
	b, _ := os.ReadFile(p)
	i := strings.Index(string(b), "hello world")
	if i < 0 {
		t.Fatal("data not found")
	}
	b[i+3] ^= 0xFF
	os.WriteFile(p, b, 0o600)
	if _, err := Validate(p); err == nil {
		t.Fatal("corrupted entry data must fail Validate")
	}
}

func TestCloseAfterAbortReturnsError(t *testing.T) {
	final := filepath.Join(t.TempDir(), "x.zip")
	w, _ := Create(final, 6)
	w.Abort()
	if err := w.Close(); err == nil {
		t.Fatal("Close after Abort must fail")
	}
	if _, err := os.Stat(final); err == nil {
		t.Fatal("final must not exist")
	}
}

func TestCloseIsStickyAndAbortAfterCloseKeepsFile(t *testing.T) {
	final := filepath.Join(t.TempDir(), "x.zip")
	w, _ := Create(final, 6)
	ew, _ := w.NewEntry("a")
	io.WriteString(ew, "x")
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	w.Abort()
	if _, err := os.Stat(final); err != nil {
		t.Fatalf("final must survive Abort after Close: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("second Close must repeat first result (nil): %v", err)
	}
}

func TestRenameFailureRemovesPartial(t *testing.T) {
	dir := t.TempDir()
	final := filepath.Join(dir, "x.zip")
	w, _ := Create(final, 6)
	ew, _ := w.NewEntry("a")
	io.WriteString(ew, "x")
	// final is a non-empty directory, so rename must fail
	os.MkdirAll(filepath.Join(final, "sub"), 0o700)
	os.WriteFile(filepath.Join(final, "sub", "f"), []byte("x"), 0o600)
	err := w.Close()
	if err == nil {
		t.Fatal("Close must fail when rename fails")
	}
	if _, serr := os.Stat(final + ".partial"); serr == nil {
		t.Fatal("partial must be removed after rename failure")
	}
	if err2 := w.Close(); err2 == nil {
		t.Fatal("repeated Close must return the first error")
	}
}

func TestAddFileRejectsNonRegular(t *testing.T) {
	dir := t.TempDir()
	info, _ := os.Stat(dir)
	w, _ := Create(filepath.Join(dir, "x.zip"), 6)
	defer w.Abort()
	if err := w.AddFile("d", dir, info); err == nil {
		t.Fatal("directory must be rejected")
	}
}

func TestSHA256File(t *testing.T) {
	p := filepath.Join(t.TempDir(), "abc")
	os.WriteFile(p, []byte("abc"), 0o644)
	sum, size, err := SHA256File(p)
	if err != nil || size != 3 {
		t.Fatalf("size=%d err=%v", size, err)
	}
	if sum != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("sum = %s", sum)
	}
}

func TestAddFileOpenFailureIsTypedAndLeavesWriterUsable(t *testing.T) {
	dir := t.TempDir()
	present := filepath.Join(dir, "ok.txt")
	os.WriteFile(present, []byte("ok"), 0o644)
	info, _ := os.Stat(present)
	missing := filepath.Join(dir, "gone.txt")

	w, err := Create(filepath.Join(dir, "out.zip"), 6)
	if err != nil {
		t.Fatal(err)
	}
	err = w.AddFile("gone.txt", missing, info)
	if !errors.Is(err, ErrSourceOpen) {
		t.Fatalf("want ErrSourceOpen, got %v", err)
	}
	if w.Files() != 0 {
		t.Fatalf("failed open must not count as a file, got %d", w.Files())
	}
	if err := w.AddFile("ok.txt", present, info); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if got := readZip(t, filepath.Join(dir, "out.zip")); len(got) != 1 || got["ok.txt"] != "ok" {
		t.Fatalf("zip = %v", got)
	}
}

func TestAddFileContextCancelStopsCopy(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "big.bin")
	os.WriteFile(src, make([]byte, 1<<20), 0o644)
	info, _ := os.Stat(src)
	w, err := Create(filepath.Join(dir, "out.zip"), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Abort()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = w.AddFileContext(ctx, "big.bin", src, info)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrSourceOpen) {
		t.Fatalf("want plain context.Canceled, got %v", err)
	}
	if w.Bytes() != 0 {
		t.Fatalf("no bytes should be copied after cancel, got %d", w.Bytes())
	}
}
