package storage

import (
	"net/url"
	"strings"
	"testing"
)

func TestSecretsScrub(t *testing.T) {
	s := Secrets{Password: "p@ss w/rd", AccessKey: "AKIDEXAMPLE", SecretKey: "abc"}
	msg := "raw=p@ss w/rd q=" + url.QueryEscape("p@ss w/rd") + " ak=AKIDEXAMPLE sk=abc"
	got := s.Scrub(msg)
	if strings.Contains(got, "rd") || strings.Count(got, "[REDACTED]") != 2 {
		t.Fatalf("got %q", got)
	}
	// AccessKey adalah identifier dan nilai < 4 karakter dilewati
	if !strings.Contains(got, "AKIDEXAMPLE") || !strings.Contains(got, "sk=abc") {
		t.Fatalf("got %q", got)
	}
}
