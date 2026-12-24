package transcript

import "regexp"

// keyPatterns are credentials with a shape ordinary text never has. Unlike
// secretPatterns they leave "password: at least 8 characters" alone, so they
// fit text a person wrote for an agent to act on.
var keyPatterns = []secretPattern{
	{regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|\z)`), Redacted, contains("-----BEGIN ")},
	{regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{20,})`), Redacted, contains("ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "glpat-")},
	{regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), Redacted, contains("AKIA", "ASIA")},
	{regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`), Redacted, contains("xox")},
	{regexp.MustCompile(`\bsk-[A-Za-z_-]*[0-9][A-Za-z0-9_-]{15,}`), Redacted, contains("sk-")},
	{regexp.MustCompile(`\b[spr]k_(?:live|test)_[A-Za-z0-9]{10,}`), Redacted, contains("k_live_", "k_test_")},
	{regexp.MustCompile(`\bpk_[0-9]+_[A-Z0-9]{20,}\b`), Redacted, contains("pk_")},
	{regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`), Redacted, contains("AIza")},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`), Redacted, contains("eyJ")},
	{regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^/\s:@]+:[^/\s@]+@`), "${1}" + Redacted + "@", containsAll("://", "@")},
}

// MaskKeys takes the credentials out of text a person wrote and reports
// whether there were any.
func MaskKeys(text string) (string, bool) {
	masked := text
	for _, p := range keyPatterns {
		if p.present(masked, "") {
			masked = p.pattern.ReplaceAllString(masked, p.replace)
		}
	}
	return masked, masked != text
}

// WithoutKeys is MaskKeys for text whose reader needs no word about it.
func WithoutKeys(text string) string {
	masked, _ := MaskKeys(text)
	return masked
}
