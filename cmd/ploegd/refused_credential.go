package main

import (
	"net/http"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/connection"
)

const vendorTimeout = 30 * time.Second

// refusalWatch reports a request the vendor answered 401, so a connection
// whose credential was revoked is probed at once instead of at the next
// hourly pass.
type refusalWatch struct {
	base    http.RoundTripper
	refused func(*http.Request)
}

func (w refusalWatch) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := w.base.RoundTrip(req)
	if err == nil && resp.StatusCode == http.StatusUnauthorized {
		w.refused(req)
	}
	return resp, err
}

func watchRefusals(c *http.Client, refused func(*http.Request)) *http.Client {
	base := c.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	watched := *c
	watched.Transport = refusalWatch{base: base, refused: refused}
	return &watched
}

// watchConnection is c for calls made with the credential of connection id:
// a refused one has the connection probed.
func watchConnection(c *http.Client, conns *connection.Service, id string) *http.Client {
	return watchRefusals(c, func(req *http.Request) { conns.RefusedInUse(req.Context(), id) })
}
