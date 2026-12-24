package work

import "testing"

func TestPersonNameKeepsNamesAndLeavesInternalIDsOut(t *testing.T) {
	for identity, want := range map[string]string{
		"alice":                                 "alice",
		"alice@example.com":                     "alice@example.com",
		"ed":                                    "ed",
		"deadbeef":                              "deadbeef",
		"oidc-alice":                            "oidc-alice",
		"":                                      "a person",
		"26f4b63fffd2ff0755e36948":              "a person",
		"oidc-9f86d081884c7d659a2feaa0c55ad015": "a person",
		"3f2504e0-4f89-41d3-9a0c-0305e82c3301":  "a person",
	} {
		if got := PersonName(identity); got != want {
			t.Errorf("PersonName(%q) = %q, want %q", identity, got, want)
		}
	}
	if got := APerson("alice"); got != "a person (alice)" {
		t.Errorf("APerson(alice) = %q", got)
	}
	if got := APerson("26f4b63fffd2ff0755e36948"); got != "a person" {
		t.Errorf("APerson(id) = %q", got)
	}
}
