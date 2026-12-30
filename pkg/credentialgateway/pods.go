package credentialgateway

import (
	"context"
	"sync"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/kubeauth"
)

const podCacheFor = 5 * time.Second

// A Run pod claims as soon as its container runs, and Kubernetes says that the
// pod runs a second or more later. The gateway asks again until it does.
const (
	podReportedWithin = 10 * time.Second
	podAskedAgain     = 500 * time.Millisecond
)

type cachedPods struct {
	pods  []kubeauth.Pod
	until time.Time
}

type podCache struct {
	lookup    PodLookup
	namespace string
	selector  string
	now       func() time.Time
	// reportedWithin is how long a claim waits for its pod to be reported as
	// running.
	reportedWithin time.Duration

	mu      sync.Mutex
	entries map[string]cachedPods
}

func (c *podCache) at(ctx context.Context, ip string, fresh bool) ([]kubeauth.Pod, error) {
	now := c.now()
	if !fresh {
		c.mu.Lock()
		entry, hit := c.entries[ip]
		c.mu.Unlock()
		if hit && now.Before(entry.until) {
			return entry.pods, nil
		}
	}
	pods, err := c.lookup.PodsAt(ctx, c.namespace, c.selector, ip)
	if err != nil {
		return nil, err
	}
	pods = notFinished(pods)
	c.mu.Lock()
	for k, v := range c.entries {
		if now.After(v.until) {
			delete(c.entries, k)
		}
	}
	c.entries[ip] = cachedPods{pods: pods, until: now.Add(podCacheFor)}
	c.mu.Unlock()
	return pods, nil
}

// notFinished leaves out the pods whose containers all ended. Kubernetes keeps
// their address in their status and gives the same address to a new pod.
func notFinished(pods []kubeauth.Pod) []kubeauth.Pod {
	left := make([]kubeauth.Pod, 0, len(pods))
	for _, p := range pods {
		if p.Phase != "Succeeded" && p.Phase != "Failed" {
			left = append(left, p)
		}
	}
	return left
}

// runningAt fails when Kubernetes gives no answer, which says nothing about
// the pod: a worker that hears its pin is refused stops its Run. It finds a pod
// that is being deleted too, which runs until its grace period ends.
func (c *podCache) runningAt(ctx context.Context, ip string) (kubeauth.Pod, bool, error) {
	pods, err := c.at(ctx, ip, false)
	if err != nil || len(pods) != 1 {
		return kubeauth.Pod{}, false, err
	}
	p := pods[0]
	return p, p.UID != "" && p.IP == ip && p.Phase == "Running", nil
}

var runPodOwners = map[string]bool{"Job": true, "Sandbox": true}

func (c *podCache) claimant(ctx context.Context, ip string) (kubeauth.Pod, bool) {
	ctx, cancel := context.WithTimeout(ctx, c.reportedWithin)
	defer cancel()
	for {
		pods, err := c.at(ctx, ip, true)
		if err != nil {
			return kubeauth.Pod{}, false
		}
		if !stillStarting(pods) {
			return runPodAt(pods, ip)
		}
		select {
		case <-ctx.Done():
			return kubeauth.Pod{}, false
		case <-time.After(podAskedAgain):
		}
	}
}

func stillStarting(pods []kubeauth.Pod) bool {
	return len(pods) == 0 || len(pods) == 1 && pods[0].Phase == "Pending" && !pods[0].Deleting
}

func runPodAt(pods []kubeauth.Pod, ip string) (kubeauth.Pod, bool) {
	if len(pods) != 1 {
		return kubeauth.Pod{}, false
	}
	p := pods[0]
	return p, p.IP == ip && p.Phase == "Running" && !p.Deleting && runPodOwners[p.OwnerKind]
}

func (c *podCache) runner(ctx context.Context, ip string) (kubeauth.Pod, bool, error) {
	pods, err := c.at(ctx, ip, false)
	if err != nil || len(pods) != 1 {
		return kubeauth.Pod{}, false, err
	}
	p := pods[0]
	return p, p.UID != "" && p.IP == ip && p.Phase == "Running" && !p.Deleting && p.OwnerKind == "Job", nil
}
