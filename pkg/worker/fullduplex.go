package worker

import "net/http"

// FullDuplex lets a proxy send the start of an answer while it still sends
// the question on. Without it, net/http closes the question's body as soon as
// the answer starts. When the upstream answers fast, the proxy is then still
// at the end of that body, takes the closed body for a failed request, drops
// its connection and cuts the answer off.
func FullDuplex(proxy http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).EnableFullDuplex()
		proxy.ServeHTTP(w, r)
	})
}
