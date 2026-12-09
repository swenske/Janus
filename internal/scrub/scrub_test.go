package scrub

import (
	"strings"
	"testing"

	"github.com/swenske/Janus/internal/pairing"
)

func TestCodeSymbolsIsPairings(t *testing.T) {
	if CodeSymbols != pairing.Symbols {
		t.Fatalf("CodeSymbols = %d, pairing.Symbols = %d", CodeSymbols, pairing.Symbols)
	}
}

func TestPrivateKeys(t *testing.T) {
	in := "a\n-----BEGIN EC PRIVATE KEY-----\nMHcC\n-----END EC PRIVATE KEY-----\nb\n-----BEGIN PRIVATE KEY-----\nx\n-----END PRIVATE KEY-----\n-----BEGIN CERTIFICATE-----\nc\n-----END CERTIFICATE-----"
	got := string(PrivateKeys([]byte(in), "[key]"))
	want := "a\n[key]\nb\n[key]\n-----BEGIN CERTIFICATE-----\nc\n-----END CERTIFICATE-----"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if !HasPrivateKey([]byte(in)) || HasPrivateKey([]byte(want)) {
		t.Fatal("HasPrivateKey")
	}
}

func TestCodes(t *testing.T) {
	code := "7K2M-QX4P-9RTV-B3HW-NZ8D"
	for in, want := range map[string]string{
		"code: " + code:                          "code: [c]",
		"\x1b[1m" + code + "\x1b[0m":             "\x1b[1m[c]\x1b[0m",
		code + ".":                               "[c].",
		"8400-e29b-41d4-a716-446655440000":       "8400-e29b-41d4-a716-446655440000",
		"x" + code:                               "x" + code,
		code + "-AAAA":                           code + "-AAAA",
		"no code here":                           "no code here",
		strings.Repeat("ABCD-", 3) + "ABCD-ABCD": "[c]",
	} {
		if got := string(Codes([]byte(in), "[c]")); got != want {
			t.Errorf("Codes(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestURLCredentials(t *testing.T) {
	for in, want := range map[string]string{
		"https://user:pass@example.com/x": "https://example.com/x",
		"https://example.com/x":           "https://example.com/x",
		"example.com:443":                 "example.com:443",
		"10.0.0.1":                        "10.0.0.1",
	} {
		if got := URLCredentials(in); got != want {
			t.Errorf("URLCredentials(%q) = %q, want %q", in, got, want)
		}
	}
}
