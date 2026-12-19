package storage

import (
	"encoding/json"
	"net/url"
	"sort"
	"strings"
)

// Scrub menyensor nilai rahasia (hanya field yang benar-benar rahasia; AccessKey adalah identifier)
// dari pesan error, termasuk bentuk URL-escaped dan JSON-escaped. Nilai lebih pendek dari 4 karakter
// dilewati (terlalu banyak false positive) dan nilai terpanjang diganti lebih dulu.
func (s Secrets) Scrub(msg string) string {
	seen := map[string]bool{}
	var vals []string
	add := func(v string) {
		if v != "" && !seen[v] {
			seen[v] = true
			vals = append(vals, v)
		}
	}
	for _, v := range []string{s.Password, s.PrivateKey, s.Passphrase, s.ClientSecret, s.RefreshToken, s.SecretKey} {
		if len(v) < 4 {
			continue
		}
		add(v)
		add(url.QueryEscape(v))
		add(url.PathEscape(v))
		add(strings.ReplaceAll(url.QueryEscape(v), "+", "%20"))
		if b, err := json.Marshal(v); err == nil {
			add(string(b[1 : len(b)-1]))
		}
		add(jsonNoHTMLEscape(v))
	}
	sort.SliceStable(vals, func(i, j int) bool { return len(vals[i]) > len(vals[j]) })
	for _, v := range vals {
		msg = strings.ReplaceAll(msg, v, "[REDACTED]")
	}
	return msg
}

func jsonNoHTMLEscape(v string) string {
	var sb strings.Builder
	enc := json.NewEncoder(&sb)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return ""
	}
	out := strings.TrimSpace(sb.String())
	return out[1 : len(out)-1]
}
