package accounts

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"sync"
	"time"

	"vaultory/internal/storage/gdrive"
)

const (
	oauthStateTTL = 10 * time.Minute
	// oauthMaxStates membatasi memori; bila penuh, entri yang paling dekat kedaluwarsa dibuang.
	oauthMaxStates = 1024
)

type oauthState struct {
	accountID string
	verifier  string // PKCE code verifier, dikirim kembali saat Exchange
	expires   time.Time
}

// OAuthStates menyimpan state OAuth di memori: acak (crypto/rand), sekali pakai, terikat ke satu akun,
// kedaluwarsa 10 menit, ukuran dibatasi. Kunci map adalah SHA-256 dari state sehingga lookup tidak
// membandingkan token mentah. Setiap state membawa PKCE verifier (gdrive.NewVerifier).
type OAuthStates struct {
	mu  sync.Mutex
	m   map[[32]byte]oauthState
	now func() time.Time
}

func NewOAuthStates() *OAuthStates {
	return &OAuthStates{m: map[[32]byte]oauthState{}, now: time.Now}
}

func hashState(s string) [32]byte { return sha256.Sum256([]byte(s)) }

// New mengembalikan state acak dan PKCE verifier yang terikat padanya.
func (o *OAuthStates) New(accountID string) (state, verifier string) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand tidak pernah gagal pada platform yang didukung
	}
	state = base64.RawURLEncoding.EncodeToString(b)
	verifier = gdrive.NewVerifier()
	o.mu.Lock()
	defer o.mu.Unlock()
	now := o.now()
	for k, v := range o.m { // buang yang kedaluwarsa dan state lama akun yang sama (cap 1 per akun)
		if now.After(v.expires) || v.accountID == accountID {
			delete(o.m, k)
		}
	}
	for len(o.m) >= oauthMaxStates { // masih penuh: buang yang paling dekat kedaluwarsa
		var oldest [32]byte
		var oldestT time.Time
		first := true
		for k, v := range o.m {
			if first || v.expires.Before(oldestT) {
				oldest, oldestT, first = k, v.expires, false
			}
		}
		delete(o.m, oldest)
	}
	o.m[hashState(state)] = oauthState{accountID: accountID, verifier: verifier, expires: now.Add(oauthStateTTL)}
	return state, verifier
}

// Consume sekali pakai: state dihapus baik valid maupun kedaluwarsa.
func (o *OAuthStates) Consume(state string) (accountID, verifier string, ok bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	k := hashState(state)
	v, found := o.m[k]
	if !found {
		return "", "", false
	}
	delete(o.m, k)
	if o.now().After(v.expires) {
		return "", "", false
	}
	return v.accountID, v.verifier, true
}

func (o *OAuthStates) len() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.m)
}
