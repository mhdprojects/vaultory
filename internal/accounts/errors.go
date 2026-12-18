package accounts

import (
	"errors"
	"strings"
	"unicode/utf8"
)

const maxMessageLen = 500

// truncateUTF8 memotong s menjadi paling banyak max byte pada batas rune yang valid.
func truncateUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}

const invalidPrefix = "accounts: invalid input: "

// UserMessage mengembalikan pesan yang aman dan bersih untuk ditampilkan ke user (tanpa prefix
// internal, tanpa detail error tak terduga). Nil menghasilkan string kosong.
func UserMessage(err error) string {
	if err == nil {
		return ""
	}
	var inUse *InUseError
	switch {
	case errors.As(err, &inUse):
		return inUse.Error()
	case errors.Is(err, ErrSecretsUnreadable):
		return "stored credentials cannot be decrypted; re-enter them"
	case errors.Is(err, ErrNameTaken):
		return "a storage account with this name already exists"
	case errors.Is(err, ErrNotFound):
		return "storage account not found"
	case errors.Is(err, ErrBadState):
		return "invalid or expired authorization state"
	case errors.Is(err, ErrExchangeFailed):
		return "google token exchange failed"
	case errors.Is(err, ErrScanFailed):
		return "could not read the server's host key"
	case errors.Is(err, ErrInvalid):
		msg := err.Error()
		if i := strings.Index(msg, invalidPrefix); i >= 0 {
			return msg[i+len(invalidPrefix):]
		}
		return "invalid input"
	}
	return "internal error"
}
