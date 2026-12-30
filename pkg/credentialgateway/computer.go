package credentialgateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/gatewaycontract"
	"github.com/ploeg-hq/ploeg/pkg/kubeauth"
)

// computerCacheFor is how long the gateway serves a pod on a person's own
// computer after ploegd last knew its session, as podCacheFor is for a pod of
// the cluster.
const computerCacheFor = podCacheFor

// computerRemembered is how long a ticket ploegd vouched for keeps a limit of
// its own for asking again.
const computerRemembered = time.Hour

var errTicketRefused = errors.New("ploegd knows no live session for the ticket")

var ticketForm = regexp.MustCompile(`^[0-9a-f]{64}$`)

type computerSourceKey struct{}

// computerSource is the pod of a session on a person's own computer. ploegd
// vouches for it, as the cluster does for a pod at an address.
func computerSource(ctx context.Context) (kubeauth.Pod, bool) {
	pod, ok := ctx.Value(computerSourceKey{}).(kubeauth.Pod)
	return pod, ok
}

func podOfComputer(c gatewaycontract.Computer) kubeauth.Pod {
	name := gatewaycontract.OwnComputerPod(c.SessionID)
	return kubeauth.Pod{Name: name, UID: c.SessionID, IP: name, Phase: "Running", OwnerKind: "Job",
		Labels: map[string]string{teamLabel: c.Team, roleLabel: c.Role}}
}

// runningPod is the pod a request comes from and whether it runs.
func (g *Gateway) runningPod(r *http.Request) (kubeauth.Pod, bool, error) {
	if pod, ok := computerSource(r.Context()); ok {
		return pod, true, nil
	}
	return g.pods.runningAt(r.Context(), sourceIP(r))
}

func (g *Gateway) claimingPod(r *http.Request) (kubeauth.Pod, bool) {
	if pod, ok := computerSource(r.Context()); ok {
		return pod, true
	}
	return g.pods.claimant(r.Context(), sourceIP(r))
}

type computerCache struct {
	ploegd ploegdClient
	now    func() time.Time

	mu      sync.Mutex
	entries map[string]cachedComputer
}

type cachedComputer struct {
	pod   kubeauth.Pod
	until time.Time
}

func (c *computerCache) remembered(ticket string) (pod kubeauth.Pod, fresh, known bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, known := c.entries[ticket]
	return entry.pod, known && c.now().Before(entry.until), known
}

func (c *computerCache) forget(ticket string) {
	c.mu.Lock()
	delete(c.entries, ticket)
	c.mu.Unlock()
}

func (c *computerCache) ask(ctx context.Context, ticket string) (kubeauth.Pod, error) {
	var computer gatewaycontract.Computer
	status, err := c.ploegd.post(ctx, gatewaycontract.ComputersPath, gatewaycontract.ComputerRequest{Ticket: ticket}, &computer)
	switch {
	case err != nil:
		return kubeauth.Pod{}, fmt.Errorf("%w: %v", errGatewayUnavailable, err)
	case status == http.StatusForbidden:
		c.forget(ticket)
		return kubeauth.Pod{}, errTicketRefused
	case status != http.StatusOK || computer.SessionID == "" || computer.Team == "":
		return kubeauth.Pod{}, fmt.Errorf("%w: ploegd answered %d", errGatewayUnavailable, status)
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, v := range c.entries {
		if now.After(v.until.Add(computerRemembered)) {
			delete(c.entries, k)
		}
	}
	entry := cachedComputer{pod: podOfComputer(computer), until: now.Add(computerCacheFor)}
	c.entries[ticket] = entry
	return entry.pod, nil
}

// newTickets is the key all tickets the gateway has not seen yet share their
// limit under, so that guessing one never floods ploegd.
const newTickets = "own-computer"

var errTooManyTickets = errors.New("too many new tickets")

func (g *Gateway) computerPod(r *http.Request, ticket string) (kubeauth.Pod, error) {
	if !ticketForm.MatchString(ticket) {
		return kubeauth.Pod{}, errTicketRefused
	}
	pod, fresh, known := g.computers.remembered(ticket)
	if fresh {
		return pod, nil
	}
	limit := newTickets
	if known {
		limit = pod.IP + "/ticket"
	}
	if !g.limits.bucketsFor(limit, FamilyPloegd).requests.AllowN(g.cfg.Now(), 1) {
		return kubeauth.Pod{}, errTooManyTickets
	}
	return g.computers.ask(r.Context(), ticket)
}

// ComputerHandler serves the Run pods on people's own computers (ADR-0232).
// Each family sits under its own name in the path, because one tunnel carries
// them all. The ticket takes the place of the pod's address: it says which pod
// is calling, and everything after that is what a pod of the cluster meets.
func (g *Gateway) ComputerHandler() http.Handler {
	families := map[string]http.Handler{FamilyPloegd: g.ControlHandler(), FamilyForge: g.Handler(FamilyForge), FamilyModel: g.Handler(FamilyModel), FamilyMCP: g.Handler(FamilyMCP)}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ticket := r.Header.Get(gatewaycontract.TicketHeader)
		r.Header.Del(gatewaycontract.TicketHeader)
		pod, err := g.computerPod(r, ticket)
		switch {
		case errors.Is(err, errTicketRefused):
			refuse(w, http.StatusForbidden, gatewaycontract.RefusedTicket, "credential gateway: the ticket opens no Run")
			return
		case errors.Is(err, errTooManyTickets):
			refuse(w, http.StatusTooManyRequests, gatewaycontract.RefusedRateLimit, "credential gateway: too many new tickets")
			return
		case err != nil:
			g.cfg.Log.Error("credential gateway cannot ask ploegd which computer is calling", "err", err)
			refuse(w, http.StatusServiceUnavailable, gatewaycontract.RefusedUnavailable, "credential gateway: unavailable")
			return
		}
		family, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		handler := families[family]
		if handler == nil {
			refuse(w, http.StatusForbidden, gatewaycontract.RefusedRoute, "credential gateway: no such route family")
			return
		}
		http.StripPrefix("/"+family, handler).ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), computerSourceKey{}, pod)))
	})
}
