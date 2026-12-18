package accounts

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/oauth2"

	"vaultory/internal/storage"
)

// --- I1 ---

func TestOAuthStatesPerAccountCap(t *testing.T) {
	o := NewOAuthStates()
	s1, _ := o.New("a")
	s2, _ := o.New("a")
	if _, _, ok := o.Consume(s1); ok {
		t.Fatal("previous pending state for same account must be dropped")
	}
	if id, _, ok := o.Consume(s2); !ok || id != "a" {
		t.Fatal("latest state must remain valid")
	}
}

func TestOAuthStatesFloodDoesNotEvictOthers(t *testing.T) {
	o := NewOAuthStates()
	b, _ := o.New("b")
	for i := 0; i < oauthMaxStates*2; i++ {
		o.New("a")
	}
	if n := o.len(); n != 2 {
		t.Fatalf("len = %d, want 2", n)
	}
	if id, _, ok := o.Consume(b); !ok || id != "b" {
		t.Fatal("flooding by A evicted B's state")
	}
}

func TestOAuthStatesConcurrent(t *testing.T) {
	o := NewOAuthStates()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			id := string(rune('a' + g%4))
			for i := 0; i < 200; i++ {
				st, _ := o.New(id)
				o.Consume(st)
			}
		}(g)
	}
	wg.Wait()
	if n := o.len(); n > 4 {
		t.Fatalf("len = %d", n)
	}
}

// --- I2 ---

func newGDriveService(t *testing.T) (*Service, Account) {
	t.Helper()
	svc := newService(t, &fakeFactory{prov: fakeProv{}})
	a, err := svc.Create(context.Background(), gdriveInput("g", ""))
	if err != nil {
		t.Fatal(err)
	}
	return svc, a
}

func stateOf(t *testing.T, u string) string {
	t.Helper()
	i := strings.Index(u, "state=")
	if i < 0 {
		t.Fatal(u)
	}
	s := u[i+6:]
	if j := strings.IndexByte(s, '&'); j >= 0 {
		s = s[:j]
	}
	return s
}

func TestGDriveCallbackSuccessKeepsConcurrentRename(t *testing.T) {
	svc, a := newGDriveService(t)
	ctx := context.Background()
	var gotCode, gotVerifier string
	svc.exchange = func(ctx context.Context, cfg *oauth2.Config, code, verifier string) (string, error) {
		gotCode, gotVerifier = code, verifier
		// rename while the exchange is "in flight"
		if _, err := svc.Update(ctx, a.ID, Input{Name: "renamed", Provider: ProviderGDrive, Config: raw(`{"client_id":"cid2"}`)}); err != nil {
			t.Error(err)
		}
		return "new-refresh", nil
	}
	u, err := svc.GDriveAuthURL(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	id, err := svc.GDriveCallback(ctx, stateOf(t, u), "the-code")
	if err != nil || id != a.ID {
		t.Fatalf("id=%q err=%v", id, err)
	}
	if gotCode != "the-code" || gotVerifier == "" {
		t.Fatalf("code=%q verifier=%q", gotCode, gotVerifier)
	}
	got, _ := svc.Get(ctx, a.ID)
	if got.Name != "renamed" || string(got.Config) != `{"client_id":"cid2"}` {
		t.Fatalf("rename lost: %q %s", got.Name, got.Config)
	}
	if got.Secrets.RefreshToken != "new-refresh" || got.Secrets.ClientSecret != "cs-g" {
		t.Fatalf("secrets: %+v", got.Secrets)
	}
}

func TestGDriveCallbackExchangeFailure(t *testing.T) {
	svc, a := newGDriveService(t)
	ctx := context.Background()
	svc.exchange = func(context.Context, *oauth2.Config, string, string) (string, error) {
		return "", errors.New("denied")
	}
	u, _ := svc.GDriveAuthURL(ctx, a.ID)
	st := stateOf(t, u)
	if _, err := svc.GDriveCallback(ctx, st, "c"); !errors.Is(err, ErrExchangeFailed) {
		t.Fatalf("got %v", err)
	}
	got, _ := svc.Get(ctx, a.ID)
	if got.Secrets.RefreshToken != "" {
		t.Fatal("token must not be stored on failure")
	}
	if _, err := svc.GDriveCallback(ctx, st, "c"); !errors.Is(err, ErrBadState) {
		t.Fatalf("state must be consumed: %v", err)
	}
	u, _ = svc.GDriveAuthURL(ctx, a.ID)
	if _, err := svc.GDriveCallback(ctx, stateOf(t, u), ""); !isValidation(err) {
		t.Fatalf("missing code: %v", err)
	}
}

func TestGDriveCallbackAccountDeleted(t *testing.T) {
	svc, a := newGDriveService(t)
	ctx := context.Background()
	svc.exchange = func(ctx context.Context, _ *oauth2.Config, _, _ string) (string, error) {
		if err := svc.Delete(ctx, a.ID); err != nil {
			t.Error(err)
		}
		return "r", nil
	}
	u, _ := svc.GDriveAuthURL(ctx, a.ID)
	if _, err := svc.GDriveCallback(ctx, stateOf(t, u), "c"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestStoreMergeSecrets(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	a, _ := s.Create(ctx, gdriveInput("g", "old"))
	s.now = func() time.Time { return time.Now().Add(2 * time.Second) }
	if err := s.MergeSecrets(ctx, a.ID, storage.Secrets{RefreshToken: "new"}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, a.ID)
	if got.Secrets.RefreshToken != "new" || got.Secrets.ClientSecret != "cs-g" || got.Name != "g" || string(got.Config) != string(a.Config) {
		t.Fatalf("%+v", got)
	}
	if !got.UpdatedAt.After(a.UpdatedAt) {
		t.Fatal("updated_at not bumped")
	}
	if err := s.MergeSecrets(ctx, "missing", storage.Secrets{RefreshToken: "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

// --- I3 ---

func TestScanSFTPHostKeyErrors(t *testing.T) {
	svc := newService(t, &fakeFactory{})
	ctx := context.Background()
	for _, c := range []struct {
		host string
		port int
	}{{"", 22}, {"h", 0}, {"h", 70000}} {
		if _, err := svc.ScanSFTPHostKey(ctx, c.host, c.port); !errors.Is(err, ErrInvalid) {
			t.Errorf("%v: want ErrInvalid, got %v", c, err)
		}
	}
	_, err := svc.ScanSFTPHostKey(ctx, "127.0.0.1", 1)
	if !errors.Is(err, ErrScanFailed) || errors.Is(err, ErrInvalid) {
		t.Fatalf("blocked address must be ErrScanFailed, got %v", err)
	}
}

// --- I4 ---

func breakSecrets(t *testing.T, s *Store, id string) {
	t.Helper()
	if _, err := s.db.Exec(`UPDATE storage_accounts SET secrets_enc='garbage' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
}

func TestSecretsUnreadable(t *testing.T) {
	ff := &fakeFactory{prov: fakeProv{}}
	svc := newService(t, ff)
	ctx := context.Background()
	a, _ := svc.Create(ctx, gdriveInput("g", "tok"))
	breakSecrets(t, svc.Store(), a.ID)

	if _, err := svc.Store().Get(ctx, a.ID); !errors.Is(err, ErrSecretsUnreadable) {
		t.Errorf("store.Get: %v", err)
	}
	if _, err := svc.Get(ctx, a.ID); !errors.Is(err, ErrSecretsUnreadable) {
		t.Errorf("Get: %v", err)
	}
	if _, err := svc.GDriveAuthURL(ctx, a.ID); !errors.Is(err, ErrSecretsUnreadable) {
		t.Errorf("AuthURL: %v", err)
	}
	st, _ := svc.oauth.New(a.ID)
	if _, err := svc.GDriveCallback(ctx, st, "c"); !errors.Is(err, ErrSecretsUnreadable) {
		t.Errorf("Callback: %v", err)
	}
	res, err := svc.Test(ctx, a.ID)
	if err != nil || res.OK || res.Message != "stored credentials cannot be decrypted; re-enter them" {
		t.Errorf("Test: %+v %v", res, err)
	}
	if l, err := svc.List(ctx); err != nil || len(l) != 1 || !l[0].SecretsUnreadable {
		t.Errorf("List: %+v %v", l, err)
	}

	// repair via Update: secrets replaced with input
	if _, err := svc.Update(ctx, a.ID, gdriveInput("g", "fresh")); err != nil {
		t.Fatalf("repair: %v", err)
	}
	got, err := svc.Get(ctx, a.ID)
	if err != nil || got.Secrets.RefreshToken != "fresh" || got.Secrets.ClientSecret != "cs-g" || got.SecretsUnreadable {
		t.Fatalf("after repair: %+v %v", got, err)
	}
}

// --- I5 ---

func TestTestInputWithAccountID(t *testing.T) {
	ff := &fakeFactory{prov: fakeProv{}}
	svc := newService(t, ff)
	ctx := context.Background()
	a, _ := svc.Create(ctx, gdriveInput("g", "tok"))
	ff.built = nil
	res := svc.TestInput(ctx, a.ID, Input{Provider: ProviderGDrive, Config: raw(`{"client_id":"cid"}`),
		Secrets: storage.Secrets{ClientSecret: "new-cs"}})
	if !res.OK {
		t.Fatalf("%+v", res)
	}
	if s := ff.built[0].Secrets; s.RefreshToken != "tok" || s.ClientSecret != "new-cs" {
		t.Fatalf("merge: %+v", s)
	}
	if got, _ := svc.Get(ctx, a.ID); got.Secrets.ClientSecret != "cs-g" {
		t.Fatal("TestInput must not persist")
	}
	if res := svc.TestInput(ctx, "missing", Input{Provider: ProviderGDrive}); res.OK || res.Message == "" {
		t.Fatalf("missing: %+v", res)
	}
	ff.built = nil
	svc.TestInput(ctx, "", Input{Provider: ProviderGDrive, Secrets: storage.Secrets{ClientSecret: "x"}})
	if s := ff.built[0].Secrets; s.RefreshToken != "" || s.ClientSecret != "x" {
		t.Fatalf("empty id must not merge: %+v", s)
	}
}

// --- M3 ---

func TestScrub(t *testing.T) {
	sec := storage.Secrets{Password: "abcd1234", SecretKey: "abcd", AccessKey: "AKIDEXAMPLE", ClientSecret: "xy"}
	got := scrub("pw abcd1234 key abcd ak AKIDEXAMPLE cs xy", sec)
	if got != "pw [REDACTED] key [REDACTED] ak AKIDEXAMPLE cs xy" {
		t.Fatalf("got %q", got)
	}
	// longest first: a shorter secret contained in a longer one must not leave a tail
	sec = storage.Secrets{Password: "secret", RefreshToken: "secret-long-token"}
	if got := scrub("x secret-long-token y", sec); got != "x [REDACTED] y" {
		t.Fatalf("got %q", got)
	}
	// escaped forms
	sec = storage.Secrets{Password: `p@ss w/"rd&`}
	for _, m := range []string{
		"url=p%40ss+w%2F%22rd%26", "url=p%40ss%20w%2F%22rd%26", `json="p@ss w/\"rd&"`, `raw=p@ss w/"rd&`,
	} {
		if g := scrub(m, sec); !strings.Contains(g, "[REDACTED]") || strings.Contains(g, "rd") {
			t.Errorf("not scrubbed: %q -> %q", m, g)
		}
	}
}

// --- M5 ---

func TestTruncateUTF8(t *testing.T) {
	s := strings.Repeat("é", 400) // 800 bytes
	g := truncateUTF8(s, 501)     // 501 would split a rune
	if len(g) > 501 || !utf8.ValidString(g) || len(g) < 500 {
		t.Fatalf("len=%d valid=%v", len(g), utf8.ValidString(g))
	}
	if truncateUTF8("short", 500) != "short" {
		t.Fatal("short strings unchanged")
	}
}

func TestTestMessageTruncated(t *testing.T) {
	ff := &fakeFactory{prov: fakeProv{err: errors.New(strings.Repeat("x", 2000))}}
	svc := newService(t, ff)
	ctx := context.Background()
	a, _ := svc.Create(ctx, Input{Name: "x", Provider: ProviderLocal, Config: raw(`{}`)})
	res, _ := svc.Test(ctx, a.ID)
	got, _ := svc.Get(ctx, a.ID)
	if len(res.Message) > 500 || len(got.LastTestMessage) > 500 {
		t.Fatalf("%d %d", len(res.Message), len(got.LastTestMessage))
	}
}

func TestNameLengthLimit(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	if _, err := s.Create(ctx, Input{Name: strings.Repeat("é", 64), Provider: ProviderLocal}); err != nil {
		t.Fatalf("64 chars must pass: %v", err)
	}
	if _, err := s.Create(ctx, Input{Name: " " + strings.Repeat("a", 65) + " ", Provider: ProviderLocal}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("65 chars: %v", err)
	}
}

func TestUserMessage(t *testing.T) {
	_, _, verr := validate(Input{Provider: ProviderLocal})
	cases := []struct {
		err  error
		want string
	}{
		{nil, ""},
		{verr, "name is required"},
		{ErrProviderChange, "provider cannot be changed"},
		{ErrNameTaken, "a storage account with this name already exists"},
		{ErrNotFound, "storage account not found"},
		{&InUseError{Jobs: []string{"j1"}}, "storage account is used by: j1"},
		{ErrBadState, "invalid or expired authorization state"},
		{ErrSecretsUnreadable, "stored credentials cannot be decrypted; re-enter them"},
		{ErrExchangeFailed, "google token exchange failed"},
		{errors.New("sql: boom /secret/path"), "internal error"},
	}
	for _, c := range cases {
		if got := UserMessage(c.err); got != c.want {
			t.Errorf("%v: got %q want %q", c.err, got, c.want)
		}
	}
	if m := UserMessage(errors.Join(errors.New("w"), ErrNameTaken)); m != "a storage account with this name already exists" {
		t.Errorf("wrapped: %q", m)
	}
}
