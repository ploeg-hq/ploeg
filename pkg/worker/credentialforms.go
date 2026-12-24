package worker

import (
	"encoding/base64"
	"encoding/hex"
	"net/url"
	"slices"
	"strings"
)

// credentialForms lists the texts that give a credential away: the value
// itself and its URL, hexadecimal and base64 encodings. The base64 forms are
// found wherever the value stands in the encoded text.
func credentialForms(value string) [][]byte {
	hexadecimal := hex.EncodeToString([]byte(value))
	forms := []string{value, url.QueryEscape(value), url.PathEscape(value), hexadecimal, strings.ToUpper(hexadecimal)}
	for _, encoding := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		for offset := range 3 {
			forms = append(forms, base64Within(encoding, value, offset))
		}
	}
	slices.Sort(forms)
	var out [][]byte
	for _, form := range slices.Compact(forms) {
		out = append(out, []byte(form))
	}
	return out
}

// base64Within returns the characters that stand for value alone when it
// follows offset other bytes in a base64 group, leaving out the characters it
// shares with the bytes around it.
func base64Within(encoding *base64.Encoding, value string, offset int) string {
	sharedBefore := []int{0, 2, 3}[offset]
	encoded := encoding.EncodeToString([]byte(strings.Repeat("\x00", offset) + value))
	if (offset+len(value))%3 != 0 {
		encoded = encoded[:len(encoded)-1]
	}
	return encoded[sharedBefore:]
}
