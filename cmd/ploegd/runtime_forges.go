package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"

	"github.com/ploeg-hq/ploeg/pkg/apilimit"
	"github.com/ploeg-hq/ploeg/pkg/connection"
	"github.com/ploeg-hq/ploeg/pkg/forgeidentity"
	"github.com/ploeg-hq/ploeg/pkg/httpapi"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/provider/gitlab"
	"github.com/ploeg-hq/ploeg/pkg/worktarget"
)

// runtimeForgeDialects are the forge kinds a runtime forge connection may
// be made on (ADR-0195).
var runtimeForgeDialects = []string{"forgejo", "gitlab", "github"}

// runtimeForges serves the forges a release reaches only through runtime
// forge connections: every instance connections.allow names on the forge
// port, of a dialect no static forge of the release serves. Each resolves
// a claim on its instance id to the instance's URL, so a worker without a
// forge of its own learns the Run's forge from the claim. A GitLab instance
// also becomes the forge provider of its instance id, acting on each
// project with the credential of the connection its runtime Work Target
// was granted through: it posts the Run's card, reads the merge request,
// its CI and its notes, and takes the project webhooks Ploeg registered.
// With exactly one such GitLab instance it also serves
// /webhooks/forge/gitlab. A release with a static forge of a dialect keeps
// serving that dialect's runtime targets through it. A static GitLab whose id
// is also a connection's instance acts on each project such a connection was
// granted as that connection, since its own account need not see the project.
func runtimeForges(log *slog.Logger, conns *connection.Service, forges map[string]provider.ForgeProvider, targets *worktarget.Service) map[string]httpapi.ClaimForge {
	if conns == nil || conns.Config == nil {
		return nil
	}
	static := map[string]bool{}
	for _, fp := range forges {
		static[fp.Name()] = true
	}
	out := map[string]httpapi.ClaimForge{}
	var gitlabs []string
	for _, a := range conns.Config.Allow {
		inst, ok := conns.Instances[a.Instance]
		if own, isGitLab := forges[a.Instance].(*gitlab.Provider); isGitLab && targets != nil && ok && a.Port == connection.PortForge && inst.Kind == own.Name() && inst.URL != "" {
			own.Connected = connectedProject(inst, targets.ActingToken)
			own.HC = watchProjects(gitlabClient(own.HC), inst.ID, conns, targets)
			log.Info("static GitLab forge also acts through the connections made on it", "forge_id", inst.ID, "url", inst.URL)
			continue
		}
		if a.Port != connection.PortForge || !ok || inst.URL == "" || !slices.Contains(runtimeForgeDialects, inst.Kind) {
			continue
		}
		if static[inst.Kind] {
			if forges[inst.ID] == nil {
				log.Warn("work on this instance gets no pull request card and no CI check: the release serves its dialect with a static forge of another id", "forge_id", inst.ID, "dialect", inst.Kind)
			}
			continue
		}
		if _, taken := forges[inst.ID]; taken {
			continue
		}
		if _, seen := out[inst.ID]; seen {
			continue
		}
		url := trimSlash(inst.URL)
		out[inst.ID] = httpapi.ClaimForge{Dialect: inst.Kind, URL: url, PloegdURL: url, Committer: runtimeCommitter(inst.Kind, url, inst.ID, targets)}
		if inst.Kind == "gitlab" && targets != nil {
			gitlabs = append(gitlabs, inst.ID)
		}
	}
	slices.Sort(gitlabs)
	for _, id := range gitlabs {
		instance := id
		forges[instance] = &gitlab.Provider{BaseURL: out[instance].URL, HookSecret: conns.WebhookSecret, Log: log,
			HC: watchProjects(gitlabClient(nil), instance, conns, targets),
			TokenFor: func(ctx context.Context, project string) (string, error) {
				return targets.ActingToken(ctx, instance, project)
			}}
		log.Info("runtime GitLab forge configured: Ploeg acts on each project through its target's connection", "forge_id", instance, "url", out[instance].URL)
	}
	_, routed := forges["gitlab"]
	switch {
	case len(gitlabs) == 1 && !routed:
		forges["gitlab"] = forges[gitlabs[0]]
	case len(gitlabs) > 1:
		log.Warn("more than one runtime GitLab instance and no static GitLab: /webhooks/forge/gitlab verifies and acknowledges their deliveries without acting on them", "instances", gitlabs)
	}
	return out
}

func gitlabClient(own *http.Client) *http.Client {
	if own != nil {
		return own
	}
	return apilimit.Client("gitlab", vendorTimeout)
}

// watchProjects is c for a GitLab that acts on each project through a
// connection: a refused token has that project's connection probed.
func watchProjects(c *http.Client, instance string, conns *connection.Service, targets *worktarget.Service) *http.Client {
	return watchRefusals(c, func(req *http.Request) {
		project, ok := gitlab.ProjectOfPath(req.URL)
		if !ok {
			return
		}
		if id := targets.ActingConnection(instance, project); id != "" {
			conns.RefusedInUse(req.Context(), id)
		}
	})
}

// connectedProject answers with the connection on inst that a project's
// runtime Work Target was granted through, and with no token for a project
// no connection acts on.
func connectedProject(inst provider.ConnectionInstance, acting func(ctx context.Context, forge, project string) (string, error)) func(context.Context, string) (string, string, error) {
	return func(ctx context.Context, project string) (string, string, error) {
		token, err := acting(ctx, inst.ID, project)
		if errors.Is(err, worktarget.ErrNoActingConnection) {
			return "", "", nil
		}
		return trimSlash(inst.URL), token, err
	}
}

// runtimeCommitter reads, once per repository, the account of the connection
// a runtime Work Target was granted through: the account its Runs push as.
func runtimeCommitter(dialect, url, instance string, targets *worktarget.Service) forgeidentity.Source {
	if targets == nil {
		return nil
	}
	return forgeidentity.Cached(forgeidentity.FromToken(dialect, url, func(ctx context.Context, owner, repo string) (string, error) {
		return targets.ActingToken(ctx, instance, owner+"/"+repo)
	}, nil), forgeidentity.PerRepository)
}
