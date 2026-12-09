// Package scrub holds the rules that recognize secrets in text shown or
// sent beyond the node or the Controller: PEM private keys (the
// diagnostic bundle), pairing and rescue codes (a machine's console),
// credentials in a URL (a probe's target). Each caller decides what to
// put in their place; the rules are written once.
package scrub

import (
	"net/url"
	"regexp"
)

// privateKey matches a whole PEM private key block, of any kind.
var privateKey = regexp.MustCompile(`(?s)-----BEGIN ([A-Z0-9 ]*)PRIVATE KEY-----.*?-----END ([A-Z0-9 ]*)PRIVATE KEY-----`)

// PrivateKeys replaces every PEM private key in b with notice.
func PrivateKeys(b []byte, notice string) []byte {
	return privateKey.ReplaceAll(b, []byte(notice))
}

// HasPrivateKey: b holds a whole PEM private key.
func HasPrivateKey(b []byte) bool { return privateKey.Match(b) }

// CodeSymbols is a pairing or rescue code's length without its dashes
// (internal/pairing.Symbols - a test keeps them equal).
const CodeSymbols = 20

// CodeLen is a code's length as shown: five groups of four symbols, a
// dash between each ("XXXX-XXXX-XXXX-XXXX-XXXX").
const CodeLen = CodeSymbols + CodeSymbols/4 - 1

// IsWordByte: b may be part of a code's word - letters, digits, dashes.
func IsWordByte(b byte) bool {
	return b == '-' || b >= '0' && b <= '9' || b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z'
}

// MayBeCode: word is the start of a code, or a whole one at CodeLen.
func MayBeCode(word []byte) bool {
	if len(word) > CodeLen {
		return false
	}
	for i, b := range word {
		if (i%5 == 4) != (b == '-') {
			return false
		}
	}
	return true
}

// IsCode: word is a whole code. A code is a whole word: one inside a
// longer word of letters, digits and dashes isn't.
func IsCode(word []byte) bool { return len(word) == CodeLen && MayBeCode(word) }

// Codes replaces every whole-word code in b with notice. An escape
// sequence ends a word: the motd prints a code in bold, and the
// sequence's final letter would otherwise stick to it.
func Codes(b []byte, notice string) []byte {
	out := make([]byte, 0, len(b))
	start, esc := -1, 0 // esc: 1 after ESC, 2 inside a CSI sequence
	flush := func(end int) {
		if w := b[start:end]; IsCode(w) {
			out = append(out, notice...)
		} else {
			out = append(out, w...)
		}
		start = -1
	}
	for i, c := range b {
		switch esc {
		case 1:
			esc = 0
			if c == '[' {
				esc = 2
			}
			out = append(out, c)
			continue
		case 2:
			if c >= 0x40 && c <= 0x7e {
				esc = 0
			}
			out = append(out, c)
			continue
		}
		if IsWordByte(c) {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			flush(i)
		}
		if c == 0x1b {
			esc = 1
		}
		out = append(out, c)
	}
	if start >= 0 {
		flush(len(b))
	}
	return out
}

// URLCredentials removes the user:pass@ part of a URL; anything else -
// not a URL, no credentials - is returned as it was.
func URLCredentials(target string) string {
	if u, err := url.Parse(target); err == nil && u.User != nil {
		u.User = nil
		return u.String()
	}
	return target
}
