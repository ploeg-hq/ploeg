// Package computertunnel is the only way out of a Run pod on a person's own
// computer (ADR-0232). It stands where the credential gateway stands in a
// cluster, listens on the gateway's four ports, and sends each request with
// the session's ticket to the relay in front of the gateway. The Run pod never
// holds the ticket, and the tunnel holds nothing the pod could want.
package computertunnel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/gatewaycontract"
	"github.com/ploeg-hq/ploeg/pkg/worker"
)

// Port is one of the credential gateway's listeners and the name its requests
// carry in the relay's path.
type Port struct {
	Addr   string
	Family string
}

// GatewayPorts are the credential gateway's listeners a Run pod knows.
var GatewayPorts = []Port{{":8080", "ploegd"}, {":8081", "forge"}, {":8082", "model"}, {":8083", "mcp"}}

type Config struct {
	Relay  *url.URL
	Ticket string
	Ports  []Port
	Log    *slog.Logger
}

var ticketForm = regexp.MustCompile(`^[0-9a-f]{64}$`)

// localHosts are the relays a ticket may travel to without TLS: this computer
// itself, where nothing in between can read it.
var localHosts = map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true, "host.docker.internal": true}

// ParseConfig reads the relay's address and the session's ticket.
func ParseConfig(relay, ticket string) (Config, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(relay), "/"))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return Config{}, errors.New("PLOEG_TUNNEL_RELAY_URL must be the relay's address, with nothing after its path")
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !localHosts[u.Hostname()]) {
		return Config{}, errors.New("PLOEG_TUNNEL_RELAY_URL must be https: the ticket travels with every request")
	}
	ticket = strings.TrimSpace(ticket)
	if !ticketForm.MatchString(ticket) {
		return Config{}, errors.New("PLOEG_TUNNEL_TICKET is not the ticket of a session")
	}
	return Config{Relay: u, Ticket: ticket, Ports: GatewayPorts}, nil
}

// Handler sends the requests of one route family to the relay. It adds the
// ticket and changes nothing else: the gateway decides what a Run may do.
func Handler(cfg Config, family string, transport http.RoundTripper) http.Handler {
	return worker.FullDuplex(&httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme, r.Out.URL.Host = cfg.Relay.Scheme, cfg.Relay.Host
			r.Out.URL.Path = cfg.Relay.Path + "/" + family + r.In.URL.Path
			r.Out.URL.RawPath = cfg.Relay.EscapedPath() + "/" + family + r.In.URL.EscapedPath()
			r.Out.URL.RawQuery = r.In.URL.RawQuery
			r.Out.Host = cfg.Relay.Host
			r.Out.Header.Set(gatewaycontract.TicketHeader, cfg.Ticket)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if !errors.Is(err, context.Canceled) {
				cfg.log().Warn("the relay cannot be reached", "family", family, "err", err)
			}
			w.Header().Set(gatewaycontract.RefusalHeader, gatewaycontract.RefusedUnavailable)
			http.Error(w, "computer tunnel: the relay cannot be reached", http.StatusBadGateway)
		},
	})
}

func (c Config) log() *slog.Logger {
	if c.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return c.Log
}

// Transport talks to the relay. A model may think for minutes before its
// answer starts, so nothing here limits how long an answer takes.
func Transport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.DisableCompression = true
	t.MaxIdleConnsPerHost = 16
	return t
}

// Serve listens on every port before it serves the first, until ctx ends.
func Serve(ctx context.Context, cfg Config) error {
	transport := Transport()
	servers := make([]*http.Server, 0, len(cfg.Ports))
	listeners := make([]net.Listener, 0, len(cfg.Ports))
	closeAll := func() {
		for _, l := range listeners {
			_ = l.Close()
		}
	}
	for _, p := range cfg.Ports {
		l, err := net.Listen("tcp", p.Addr)
		if err != nil {
			closeAll()
			return fmt.Errorf("listen on %s: %w", p.Addr, err)
		}
		listeners = append(listeners, l)
		servers = append(servers, &http.Server{Handler: Handler(cfg, p.Family, transport), ReadHeaderTimeout: 30 * time.Second})
	}
	cfg.log().Info("computer tunnel serving", "relay", cfg.Relay.Host)
	errs := make(chan error, len(servers))
	var wg sync.WaitGroup
	for i, srv := range servers {
		wg.Go(func() {
			if err := srv.Serve(listeners[i]); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errs <- err
			}
		})
	}
	var failed error
	select {
	case <-ctx.Done():
	case failed = <-errs:
	}
	for _, srv := range servers {
		_ = srv.Close()
	}
	wg.Wait()
	return failed
}
