package accounts

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"vaultory/internal/storage"
)

func raw(s string) json.RawMessage { return json.RawMessage(s) }

func TestFactoryBuildsLocal(t *testing.T) {
	f := NewFactory()
	base := strings.ReplaceAll(t.TempDir(), `\`, `/`)
	p, err := f.Build(context.Background(), Account{Provider: ProviderLocal, Config: raw(`{"base_path":"` + base + `"}`)})
	if err != nil || p == nil {
		t.Fatalf("build: %v", err)
	}
}

func TestFactoryRejectsUnknownFieldsAndProviders(t *testing.T) {
	f := NewFactory()
	if _, err := f.Build(context.Background(), Account{Provider: ProviderLocal, Config: raw(`{"base_path":"/x","bogus":1}`)}); err == nil {
		t.Error("unknown config field must be rejected")
	}
	if _, err := f.Build(context.Background(), Account{Provider: ProviderLocal, Config: raw(`not json`)}); err == nil {
		t.Error("invalid json must be rejected")
	}
	if _, err := f.Build(context.Background(), Account{Provider: "dropbox", Config: raw(`{}`)}); err == nil {
		t.Error("unknown provider must be rejected")
	}
}

func TestFactoryRejectsTrailingDataAndNilOnError(t *testing.T) {
	f := NewFactory()
	base := strings.ReplaceAll(t.TempDir(), `\`, `/`)
	if _, err := f.Build(context.Background(), Account{Provider: ProviderLocal, Config: raw(`{"base_path":"` + base + `"} {"x":1}`)}); err == nil {
		t.Error("trailing data must be rejected")
	}
	p, err := f.Build(context.Background(), Account{Provider: ProviderLocal, Config: raw(`{"base_path":"relative/path"}`)})
	if err == nil {
		t.Fatal("relative base_path must be rejected")
	}
	if p != nil {
		t.Error("provider must be a nil interface on error")
	}
}

func TestProviderValid(t *testing.T) {
	for _, p := range []Provider{ProviderLocal, ProviderFTP, ProviderSFTP, ProviderGDrive, ProviderS3, ProviderR2} {
		if !p.Valid() {
			t.Errorf("%s must be valid", p)
		}
	}
	if Provider("x").Valid() {
		t.Error("x must be invalid")
	}
}

func TestPublicHidesSecrets(t *testing.T) {
	a := Account{ID: "1", Name: "n", Provider: ProviderS3, Config: raw(`{}`), Secrets: storage.Secrets{AccessKey: "AK", SecretKey: "SK"}}
	b, _ := json.Marshal(a.Public())
	if strings.Contains(string(b), `"AK"`) || strings.Contains(string(b), `"SK"`) {
		t.Fatalf("secret leaked: %s", b)
	}
	if !strings.Contains(string(b), `"access_key":true`) {
		t.Fatalf("secrets_set flags missing: %s", b)
	}
}

func TestFactoryBuildsS3AndR2(t *testing.T) {
	f := NewFactory()
	sec := storage.Secrets{AccessKey: "a", SecretKey: "b"}
	if _, err := f.Build(context.Background(), Account{Provider: ProviderS3, Config: raw(`{"region":"us-east-1","bucket":"b"}`), Secrets: sec}); err != nil {
		t.Fatalf("s3: %v", err)
	}
	if _, err := f.Build(context.Background(), Account{Provider: ProviderR2, Config: raw(`{"account_id":"abc","bucket":"b"}`), Secrets: sec}); err != nil {
		t.Fatalf("r2: %v", err)
	}
	if _, err := f.Build(context.Background(), Account{Provider: ProviderS3, Config: raw(`{"region":"us-east-1","bucket":"b"}`)}); err == nil {
		t.Fatal("s3 without keys must fail")
	}
}

func TestFactoryBuildsSFTP(t *testing.T) {
	f := NewFactory()
	cfg := `{"host":"h","port":22,"username":"u","remote_dir":"/b","auth":"password","host_key_fingerprint":"SHA256:x"}`
	p, err := f.Build(context.Background(), Account{Provider: ProviderSFTP, Config: raw(cfg), Secrets: storage.Secrets{Password: "pw"}})
	if err != nil || p == nil {
		t.Fatalf("sftp: %v", err)
	}
	p, err = f.Build(context.Background(), Account{Provider: ProviderSFTP, Config: raw(cfg)})
	if err == nil || p != nil {
		t.Fatal("sftp without password must fail with nil provider")
	}
	if _, err := f.Build(context.Background(), Account{Provider: ProviderSFTP, Config: raw(`{"host":"h","bogus":1}`), Secrets: storage.Secrets{Password: "pw"}}); err == nil {
		t.Fatal("unknown field must be rejected")
	}
}

func TestFactoryBuildsFTP(t *testing.T) {
	f := NewFactory()
	acc := Account{Provider: ProviderFTP, Config: raw(`{"host":"ftp.example.com","port":21,"username":"u","remote_dir":"/b","tls_mode":"explicit"}`), Secrets: storage.Secrets{Password: "x"}}
	p, err := f.Build(context.Background(), acc)
	if err != nil || p == nil {
		t.Fatalf("build: %v", err)
	}
	acc.Config = raw(`{"host":"ftp.example.com","port":21,"username":"u","remote_dir":"/b","tls_mode":"explicit","tls_skip_verify":true}`)
	if _, err := f.Build(context.Background(), acc); err == nil {
		t.Error("unknown field must be rejected")
	}
	acc.Config = raw(`{"host":"ftp.example.com","port":21,"username":"u","remote_dir":"/b","tls_mode":"starttls"}`)
	p, err = f.Build(context.Background(), acc)
	if err == nil || p != nil {
		t.Error("invalid config must return nil interface and error")
	}
}

func TestFactoryBuildsGDrive(t *testing.T) {
	f := NewFactory()
	acc := Account{Provider: ProviderGDrive, Config: raw(`{"client_id":"cid"}`), Secrets: storage.Secrets{ClientSecret: "cs"}}
	if p, err := f.Build(context.Background(), acc); err != nil || p == nil {
		t.Fatalf("gdrive without refresh token must build (no I/O): %v", err)
	}
	acc.Secrets = storage.Secrets{}
	if p, err := f.Build(context.Background(), acc); err == nil || p != nil {
		t.Fatal("gdrive without client_secret must fail with nil provider")
	}
	acc.Secrets = storage.Secrets{ClientSecret: "cs"}
	acc.Config = raw(`{"client_id":"cid","folder_id":"x"}`)
	if _, err := f.Build(context.Background(), acc); err == nil {
		t.Fatal("unknown field must fail")
	}
}
