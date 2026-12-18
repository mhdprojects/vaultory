// Package pipeline merangkai sumber (dump/file) menjadi satu artifact ZIP tervalidasi dengan SHA-256.
package pipeline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"vaultory/internal/backup/archive"
	"vaultory/internal/backup/dump"
	"vaultory/internal/backup/files"
	"vaultory/internal/backup/process"
	"vaultory/internal/backup/tools"
	"vaultory/internal/domain"
)

// Deps memungkinkan test mengganti pencarian tool dan eksekusi proses.
type Deps struct {
	Resolve func(dir, name string) (string, error)
	Run     func(ctx context.Context, spec process.Spec, stdout io.Writer) (process.Result, error)
}

func DefaultDeps() Deps { return Deps{Resolve: tools.Resolve, Run: process.Run} }

type Result struct {
	Path       string
	FileName   string
	Size       int64  // ukuran file ZIP
	SHA256     string // checksum file ZIP
	Entries    int    // jumlah entry di ZIP
	FilesCount int64  // jumlah file/entry yang dimasukkan
	Bytes      int64  // total byte sebelum kompresi
}

type DBJob struct {
	ExecutionID string
	Name        string
	Target      domain.DBTarget
	ZipLevel    int
}

type FilesJob struct {
	ExecutionID string
	Name        string
	Config      files.Config
	ZipLevel    int
}

type Builder struct {
	deps       Deps
	stagingDir string
	TempDir    string                                             // folder file kredensial sementara ("" = default OS)
	Now        func() time.Time                                   // default time.Now
	OnStage    func(stage domain.Stage)                           // opsional
	Log        func(level string, stage domain.Stage, msg string) // opsional

	afterWalk func() // hook test: dipanggil setelah semua sumber selesai diproses
}

func NewBuilder(deps Deps, stagingDir, tempDir string) *Builder {
	return &Builder{deps: deps, stagingDir: stagingDir, TempDir: tempDir, Now: time.Now}
}

func (b *Builder) stage(s domain.Stage) {
	if b.OnStage != nil {
		b.OnStage(s)
	}
}

func (b *Builder) log(level string, s domain.Stage, msg string) {
	if b.Log != nil {
		b.Log(level, s, msg)
	}
}

var nonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

func Slug(s string) string {
	s = strings.Trim(nonAlnum.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if s == "" {
		return "backup"
	}
	return s
}

func ArtifactFileName(jobName string, t time.Time) string {
	return Slug(jobName) + "-" + t.UTC().Format("20060102-150405") + ".zip"
}

// validateExecutionID memastikan id aman dipakai sebagai satu komponen path.
func validateExecutionID(id string) error {
	if id == "" || id == "." || id == ".." || filepath.Base(id) != id || strings.ContainsAny(id, `/\:`) {
		return fmt.Errorf("invalid execution id %q", id)
	}
	return nil
}

func (b *Builder) newWriter(execID, jobName string, level int) (*archive.Writer, string, error) {
	if err := validateExecutionID(execID); err != nil {
		return nil, "", err
	}
	final := filepath.Join(b.stagingDir, execID, ArtifactFileName(jobName, b.Now()))
	w, err := archive.Create(final, level)
	return w, final, err
}

// Database melakukan dump (streaming) ke dalam satu entry ZIP.
func (b *Builder) Database(ctx context.Context, job DBJob) (Result, error) {
	if err := validateExecutionID(job.ExecutionID); err != nil {
		return Result{}, err
	}
	b.stage(domain.StageDumping)
	b.log("info", domain.StageDumping, fmt.Sprintf("starting %s dump of database %q", job.Target.Type, job.Target.Database))

	toolPath, err := b.deps.Resolve(job.Target.ToolDir, tools.DumpTool(job.Target.Type))
	if err != nil {
		return Result{}, err
	}
	plan, err := dump.Build(job.Target, toolPath, b.TempDir)
	if err != nil {
		return Result{}, err
	}
	defer plan.Cleanup()

	w, final, err := b.newWriter(job.ExecutionID, job.Name, job.ZipLevel)
	if err != nil {
		return Result{}, err
	}
	ew, err := w.NewEntry(plan.EntryName)
	if err != nil {
		w.Abort()
		return Result{}, err
	}
	res, err := b.deps.Run(ctx, plan.Spec, ew)
	plan.Cleanup() // kredensial tidak lagi dibutuhkan; defer di atas tetap sebagai jaring pengaman
	if err != nil {
		w.Abort()
		return Result{}, err
	}
	if res.Stderr != "" {
		b.log("warn", domain.StageDumping, "dump tool reported: "+res.Stderr)
	}
	if ew.N() == 0 {
		w.Abort()
		return Result{}, errors.New("dump produced no output")
	}
	return b.finish(w, final)
}

func safeRootName(root string) string {
	base := filepath.Base(root)
	if base == string(filepath.Separator) || base == "." || strings.HasSuffix(base, ":") || strings.HasSuffix(base, `:\`) {
		base = "root"
	}
	return Slug(base)
}

// Files memasukkan semua sumber ke ZIP dengan prefix "<n>-<nama-folder>/".
func (b *Builder) Files(ctx context.Context, job FilesJob) (Result, error) {
	if err := validateExecutionID(job.ExecutionID); err != nil {
		return Result{}, err
	}
	b.stage(domain.StageArchiving)
	w, final, err := b.newWriter(job.ExecutionID, job.Name, job.ZipLevel)
	if err != nil {
		return Result{}, err
	}
	rules := job.Config.Rules()
	for i, root := range job.Config.Paths {
		prefix := fmt.Sprintf("%d-%s", i+1, safeRootName(root))
		b.log("info", domain.StageArchiving, fmt.Sprintf("archiving %s", root))
		skipped, err := files.Walk(root, job.Config, rules, func(e files.Entry) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			err := w.AddFileContext(ctx, prefix+"/"+e.Rel, e.Abs, e.Info)
			if errors.Is(err, archive.ErrUnsafeName) {
				b.log("warn", domain.StageArchiving, fmt.Sprintf("skipped %s: file name cannot be stored safely in a zip", e.Abs))
				return nil
			}
			if errors.Is(err, archive.ErrSourceOpen) && !job.Config.FailOnReadError {
				b.log("warn", domain.StageArchiving, fmt.Sprintf("skipped %s: %v", e.Abs, err))
				return nil
			}
			return err
		})
		for _, s := range skipped {
			b.log("warn", domain.StageArchiving, fmt.Sprintf("skipped %s: %s", s.Path, s.Reason))
		}
		if err != nil {
			w.Abort()
			return Result{}, err
		}
	}
	if b.afterWalk != nil {
		b.afterWalk()
	}
	if err := ctx.Err(); err != nil {
		w.Abort()
		return Result{}, err
	}
	if w.Files() == 0 {
		w.Abort()
		return Result{}, errors.New("no files matched the configured sources and rules")
	}
	return b.finish(w, final)
}

func (b *Builder) finish(w *archive.Writer, final string) (Result, error) {
	b.stage(domain.StageValidating)
	nFiles, nBytes := w.Files(), w.Bytes()
	if err := w.Close(); err != nil {
		return Result{}, err
	}
	entries, err := archive.Validate(final)
	if err != nil {
		os.Remove(final)
		return Result{}, err
	}
	sum, size, err := archive.SHA256File(final)
	if err != nil {
		os.Remove(final)
		return Result{}, err
	}
	b.log("info", domain.StageValidating, fmt.Sprintf("artifact ready: %s (%d bytes, sha256 %s)", filepath.Base(final), size, sum))
	return Result{Path: final, FileName: filepath.Base(final), Size: size, SHA256: sum,
		Entries: entries, FilesCount: nFiles, Bytes: nBytes}, nil
}
