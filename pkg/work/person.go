package work

import "strings"

// minOpaqueIdentity is the length from which an identity made of hex digits
// alone reads as an internal id and not as a name.
const minOpaqueIdentity = 12

// PersonName is how a text for people names the person behind an operator
// identity: the identity when a colleague would recognise it, and "a person"
// when it is an internal id, such as the hash of an identity provider subject.
func PersonName(identity string) string {
	if identity == "" || opaqueIdentity(identity) {
		return "a person"
	}
	return identity
}

// APerson is "a person", with the name in brackets when a colleague would
// recognise it.
func APerson(identity string) string {
	if name := PersonName(identity); name != "a person" {
		return "a person (" + name + ")"
	}
	return "a person"
}

func opaqueIdentity(identity string) bool {
	id := strings.ReplaceAll(strings.TrimPrefix(identity, "oidc-"), "-", "")
	return len(id) >= minOpaqueIdentity && strings.Trim(strings.ToLower(id), "0123456789abcdef") == ""
}
