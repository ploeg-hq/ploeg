package worker

import (
	"net/http"
	"path"
	"strings"
)

var inferenceMethods = map[string]string{
	"chat/completions":      http.MethodPost,
	"completions":           http.MethodPost,
	"embeddings":            http.MethodPost,
	"responses":             http.MethodPost,
	"messages":              http.MethodPost,
	"messages/count_tokens": http.MethodPost,
	"models":                http.MethodGet,
	"model/info":            http.MethodGet,
}

// InferenceRoute reports whether a request asks the model gateway for what a
// Run may ask: inference, the models it can use, and the gateway's MCP tools.
// root is the path the gateway is served under, without its /v1, and is empty
// for a gateway at the root of its host. A path that is not already clean is
// never an inference route, except that an MCP route may end in a slash.
func InferenceRoute(r *http.Request, root string) bool {
	raw := r.URL.EscapedPath()
	unslashed := strings.TrimSuffix(raw, "/")
	if unslashed != path.Clean(raw) || strings.Contains(raw, "%") || strings.Contains(raw, "//") {
		return false
	}
	route, underRoot := strings.CutPrefix(unslashed, root+"/")
	if !underRoot {
		return false
	}
	if route == "mcp" || strings.HasPrefix(route, "mcp/") {
		return true
	}
	return modelCall(r, root) && unslashed == raw
}

// modelCall reports whether a request is for the model itself, not for the
// gateway's MCP tools.
func modelCall(r *http.Request, root string) bool {
	route, underRoot := strings.CutPrefix(r.URL.EscapedPath(), root+"/")
	method, known := inferenceMethods[strings.TrimPrefix(route, "v1/")]
	return underRoot && known && r.Method == method
}

func gatewayRoot(basePath string) string {
	return strings.TrimSuffix(strings.TrimRight(basePath, "/"), "/v1")
}
