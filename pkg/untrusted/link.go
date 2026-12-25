package untrusted

import (
	"net/url"
	"strings"
)

var markdownTarget = strings.NewReplacer("(", "%28", ")", "%29", "<", "%3C", ">", "%3E")

// WebLink returns an address a person can open in a browser, on one line, or
// "" for anything else.
func WebLink(raw string) string {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || strings.ContainsAny(raw, " \t\r\n") {
		return ""
	}
	return raw
}

// MarkdownLink writes text a person or an agent wrote as a link to address,
// or as plain text when the address is none a browser opens.
func MarkdownLink(text, address string) string {
	text = PlainText(strings.Join(strings.Fields(text), " "))
	address = WebLink(address)
	if address == "" {
		return text
	}
	return "[" + text + "](" + markdownTarget.Replace(address) + ")"
}
