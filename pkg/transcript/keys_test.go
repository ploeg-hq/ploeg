package transcript

import (
	"strings"
	"testing"
)

func TestMaskKeysTakesOutOnlyWhatIsUnmistakablyACredential(t *testing.T) {
	random := strings.Repeat("4f9a8b7c", 5)
	for name, key := range map[string]string{
		"a model key":         "sk-live-" + random,
		"a payment key":       "sk_live_" + random,
		"a tracker token":     "pk_123_" + strings.ToUpper(random),
		"a forge token":       "glpat-" + random,
		"a private key":       "-----BEGIN RSA PRIVATE KEY-----\n" + random + "\n-----END RSA PRIVATE KEY-----",
		"a password in a URL": "postgres://shop:" + random + "@db.example/shop",
	} {
		t.Run(name, func(t *testing.T) {
			got, found := MaskKeys("Connect the list. Key: " + key + " thanks")
			if !found || strings.Contains(got, random) || !strings.Contains(got, Redacted) || !strings.HasSuffix(got, " thanks") {
				t.Errorf("MaskKeys = %q, %v", got, found)
			}
		})
	}
	for _, text := range []string{
		"Password: required, at least 8 characters",
		"The token: expired message is wrong",
		"Send Authorization: Bearer authentication headers",
		"Upgrade sk-learn-compatible-estimators-everywhere",
		"See https://shop.example/a:b/c?mail=kim@shop.example",
	} {
		if got, found := MaskKeys(text); found || got != text {
			t.Errorf("MaskKeys(%q) = %q, %v", text, got, found)
		}
	}
}
