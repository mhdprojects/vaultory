// Package process menjalankan utilitas eksternal tanpa shell.
package process

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const maxStderr = 64 * 1024

type Spec struct {
	Path   string
	Args   []string
	Env    []string // tambahan, format KEY=VALUE
	Redact []string // string rahasia yang harus disamarkan dari stderr/pesan error
}

type Result struct {
	ExitCode int
	Stderr   string // sudah di-redact
}

type limitedBuffer struct {
	buf []byte
}

// Write menyimpan hanya maxStderr byte pertama tetapi melaporkan panjang penuh agar proses tidak terblokir.
func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := maxStderr - len(l.buf); room > 0 {
		if len(p) < room {
			room = len(p)
		}
		l.buf = append(l.buf, p[:room]...)
	}
	return len(p), nil
}

func redact(s string, secrets []string) string {
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "***")
		}
	}
	return s
}

// Run menjalankan spec; stdout di-stream ke stdout (nil = dibuang). Context dibatalkan = proses dimatikan.
func Run(ctx context.Context, spec Spec, stdout io.Writer) (Result, error) {
	if stdout == nil {
		stdout = io.Discard
	}
	cmd := exec.CommandContext(ctx, spec.Path, spec.Args...)
	cmd.Env = append(os.Environ(), spec.Env...)
	cmd.Stdout = stdout
	var errBuf limitedBuffer
	cmd.Stderr = &errBuf
	cmd.WaitDelay = 5 * time.Second

	runErr := cmd.Run()
	res := Result{Stderr: strings.TrimSpace(redact(string(errBuf.buf), spec.Redact))}
	if runErr == nil {
		return res, nil
	}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	name := filepath.Base(spec.Path)
	var ee *exec.ExitError
	if errors.As(runErr, &ee) {
		res.ExitCode = ee.ExitCode()
		msg := res.Stderr
		if len(msg) > 500 {
			msg = msg[len(msg)-500:]
		}
		return res, fmt.Errorf("%s exited with code %d: %s", name, res.ExitCode, msg)
	}
	return res, fmt.Errorf("run %s: %s", name, redact(runErr.Error(), spec.Redact))
}
