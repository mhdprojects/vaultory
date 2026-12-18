package accounts

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"vaultory/internal/storage"
)

type fakeProv struct{ err error }

func (f fakeProv) Test(context.Context) error                           { return f.err }
func (fakeProv) Upload(context.Context, string, io.Reader, int64) error { return nil }
func (fakeProv) Stat(context.Context, string) (storage.Object, error) {
	return storage.Object{}, storage.ErrNotFound
}
func (fakeProv) Delete(context.Context, string) error                   { return nil }
func (fakeProv) List(context.Context, string) ([]storage.Object, error) { return nil, nil }

type fakeFactory struct {
	prov  storage.Provider
	err   error
	built []Account
}

func (f *fakeFactory) Build(ctx context.Context, a Account) (storage.Provider, error) {
	f.built = append(f.built, a)
	return f.prov, f.err
}

const testRedirect = "http://x/cb"

func newService(t *testing.T, ff *fakeFactory) *Service {
	t.Helper()
	s, _ := newStore(t)
	return NewService(s, ff, testRedirect)
}

func TestCreateValidatesViaFactory(t *testing.T) {
	ff := &fakeFactory{prov: fakeProv{}}
	svc := newService(t, ff)
	ctx := context.Background()

	if _, err := svc.Create(ctx, Input{Name: " ", Provider: ProviderLocal}); !isValidation(err) {
		t.Errorf("blank name: %v", err)
	}
	if _, err := svc.Create(ctx, Input{Name: "x", Provider: "dropbox"}); !isValidation(err) {
		t.Errorf("unknown provider: %v", err)
	}
	ff.err = errors.New("bad config")
	if _, err := svc.Create(ctx, Input{Name: "x", Provider: ProviderLocal, Config: raw(`{}`)}); !isValidation(err) {
		t.Errorf("factory error must surface as validation: %v", err)
	}
	if list, _ := svc.List(ctx); len(list) != 0 {
		t.Error("rejected account must not be persisted")
	}
	ff.err = nil
	a, err := svc.Create(ctx, Input{Name: "  ok  ", Provider: ProviderLocal, Config: raw(`{}`)})
	if err != nil || a.Name != "ok" {
		t.Fatalf("create: %+v %v", a, err)
	}
	if _, err := svc.Create(ctx, Input{Name: "ok", Provider: ProviderLocal, Config: raw(`{}`)}); !errors.Is(err, ErrNameTaken) {
		t.Errorf("duplicate: %v", err)
	}
}

func TestCreateRejectsGarbageConfigWithRealFactory(t *testing.T) {
	s, _ := newStore(t)
	svc := NewService(s, NewFactory(), testRedirect)
	_, err := svc.Create(context.Background(), Input{Name: "x", Provider: ProviderSFTP, Config: raw(`{"bogus":1}`)})
	if !isValidation(err) {
		t.Fatalf("want validation error, got %v", err)
	}
}

func TestValidationErrorScrubsSecrets(t *testing.T) {
	ff := &fakeFactory{err: errors.New("bad: hunter2")}
	svc := newService(t, ff)
	_, err := svc.Create(context.Background(), Input{Name: "x", Provider: ProviderS3, Config: raw(`{}`),
		Secrets: storage.Secrets{SecretKey: "hunter2"}})
	if !isValidation(err) || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("err = %v", err)
	}
}

func TestUpdateValidatesWithMergedSecrets(t *testing.T) {
	ff := &fakeFactory{prov: fakeProv{}}
	svc := newService(t, ff)
	ctx := context.Background()
	a, err := svc.Create(ctx, gdriveInput("g", "tok"))
	if err != nil {
		t.Fatal(err)
	}
	ff.built = nil
	if _, err := svc.Update(ctx, a.ID, Input{Name: "g", Provider: ProviderGDrive, Config: raw(`{"client_id":"cid"}`)}); err != nil {
		t.Fatal(err)
	}
	if len(ff.built) != 1 || ff.built[0].Secrets.RefreshToken != "tok" {
		t.Fatalf("validation must use merged secrets: %+v", ff.built)
	}
	if _, err := svc.Update(ctx, a.ID, Input{Name: "g", Provider: ProviderLocal}); !errors.Is(err, ErrProviderChange) || !isValidation(err) {
		t.Fatalf("provider change: %v", err)
	}
	if _, err := svc.Update(ctx, "missing", Input{Name: "g", Provider: ProviderGDrive}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

func TestTestRecordsResult(t *testing.T) {
	ff := &fakeFactory{prov: fakeProv{err: errors.New("boom")}}
	svc := newService(t, ff)
	ctx := context.Background()
	a, _ := svc.Create(ctx, Input{Name: "x", Provider: ProviderLocal, Config: raw(`{}`)})
	res, err := svc.Test(ctx, a.ID)
	if err != nil || res.OK || res.Message != "boom" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	got, _ := svc.Get(ctx, a.ID)
	if got.LastTestOK == nil || *got.LastTestOK || got.LastTestMessage != "boom" {
		t.Fatalf("not recorded: %+v", got)
	}
	ff.prov = fakeProv{}
	if res, _ := svc.Test(ctx, a.ID); !res.OK {
		t.Fatalf("expected OK: %+v", res)
	}
	if _, err := svc.Test(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

func TestTestScrubsSecretsAndAppliesTimeout(t *testing.T) {
	var deadline bool
	ff := &fakeFactory{prov: ctxProv{fn: func(ctx context.Context) error {
		_, deadline = ctx.Deadline()
		return errors.New("login failed for pw-secret")
	}}}
	svc := newService(t, ff)
	ctx := context.Background()
	a, _ := svc.Create(ctx, Input{Name: "x", Provider: ProviderFTP, Config: raw(`{}`), Secrets: storage.Secrets{Password: "pw-secret"}})
	res, _ := svc.Test(ctx, a.ID)
	if strings.Contains(res.Message, "pw-secret") || !deadline {
		t.Fatalf("msg=%q deadline=%v", res.Message, deadline)
	}
	got, _ := svc.Get(ctx, a.ID)
	if strings.Contains(got.LastTestMessage, "pw-secret") {
		t.Fatalf("recorded message leaks secret: %q", got.LastTestMessage)
	}
}

type ctxProv struct {
	fakeProv
	fn func(context.Context) error
}

func (c ctxProv) Test(ctx context.Context) error { return c.fn(ctx) }

func TestTestInputDoesNotPersist(t *testing.T) {
	ff := &fakeFactory{prov: fakeProv{}}
	svc := newService(t, ff)
	ctx := context.Background()
	res := svc.TestInput(ctx, "", Input{Name: "x", Provider: ProviderLocal, Config: raw(`{}`)})
	if !res.OK {
		t.Fatalf("%+v", res)
	}
	if list, _ := svc.List(ctx); len(list) != 0 {
		t.Fatal("TestInput must not persist")
	}
	ff.err = errors.New("nope")
	if res := svc.TestInput(ctx, "", Input{Provider: ProviderLocal}); res.OK || res.Message != "nope" {
		t.Fatalf("%+v", res)
	}
}

func TestTestReportsHostKeyError(t *testing.T) {
	ff := &fakeFactory{prov: fakeProv{err: &storage.HostKeyError{Fingerprint: "SHA256:abc", Mismatch: true}}}
	svc := newService(t, ff)
	a, _ := svc.Create(context.Background(), Input{Name: "x", Provider: ProviderSFTP, Config: raw(`{}`)})
	res, _ := svc.Test(context.Background(), a.ID)
	if res.OK || res.HostKeyFingerprint != "SHA256:abc" || !res.HostKeyMismatch {
		t.Fatalf("%+v", res)
	}
}

func TestOAuthStatesSingleUseAndExpiry(t *testing.T) {
	o := NewOAuthStates()
	now := time.Now()
	o.now = func() time.Time { return now }
	st, v1 := o.New("acc-1")
	if len(st) < 32 || v1 == "" {
		t.Fatalf("state/verifier too weak: %q %q", st, v1)
	}
	if st2, v2 := o.New("acc-9"); st2 == st || v2 == v1 {
		t.Fatal("state and verifier must be random per call")
	}
	if id, v, ok := o.Consume(st); !ok || id != "acc-1" || v != v1 {
		t.Fatalf("consume: %q %q %v", id, v, ok)
	}
	if _, _, ok := o.Consume(st); ok {
		t.Fatal("state must be single use")
	}
	st3, _ := o.New("acc-2")
	o.now = func() time.Time { return now.Add(11 * time.Minute) }
	if _, _, ok := o.Consume(st3); ok {
		t.Fatal("expired state must fail")
	}
	if _, _, ok := o.Consume("unknown"); ok {
		t.Fatal("unknown state must fail")
	}
}

func TestOAuthStatesBoundedAndEvictsExpired(t *testing.T) {
	o := NewOAuthStates()
	now := time.Now()
	o.now = func() time.Time { return now }
	for i := 0; i < oauthMaxStates+50; i++ {
		now = now.Add(time.Millisecond)
		o.New("a")
	}
	if n := o.len(); n > oauthMaxStates {
		t.Fatalf("map unbounded: %d", n)
	}
	now = now.Add(time.Hour)
	o.New("a")
	if n := o.len(); n != 1 {
		t.Fatalf("expired entries not evicted: %d", n)
	}
}

func TestGDriveAuthURLRequiresGDriveAccount(t *testing.T) {
	svc := newService(t, &fakeFactory{prov: fakeProv{}})
	ctx := context.Background()
	a, _ := svc.Create(ctx, Input{Name: "loc", Provider: ProviderLocal, Config: raw(`{}`)})
	if _, err := svc.GDriveAuthURL(ctx, a.ID); !isValidation(err) {
		t.Fatalf("want validation error, got %v", err)
	}
	if _, err := svc.GDriveAuthURL(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	g, _ := svc.Create(ctx, gdriveInput("g", ""))
	u, err := svc.GDriveAuthURL(ctx, g.ID)
	if err != nil || !strings.Contains(u, "client_id=cid") || !strings.Contains(u, "state=") ||
		!strings.Contains(u, "code_challenge_method=S256") || !strings.Contains(u, "redirect_uri=http%3A%2F%2Fx%2Fcb") {
		t.Fatalf("url = %q err=%v", u, err)
	}
}

func TestGDriveAuthURLNeedsConfiguredRedirect(t *testing.T) {
	s, _ := newStore(t)
	svc := NewService(s, &fakeFactory{prov: fakeProv{}}, "")
	g, _ := svc.Create(context.Background(), gdriveInput("g", ""))
	if _, err := svc.GDriveAuthURL(context.Background(), g.ID); !isValidation(err) {
		t.Fatalf("got %v", err)
	}
}

func TestGDriveCallbackRejectsBadState(t *testing.T) {
	svc := newService(t, &fakeFactory{prov: fakeProv{}})
	if _, err := svc.GDriveCallback(context.Background(), "nope", "code"); !errors.Is(err, ErrBadState) {
		t.Fatalf("want ErrBadState, got %v", err)
	}
}
