{{- define "ploeg.fullname" -}}
{{- .Values.fullnameOverride | default .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "ploeg.instance" -}}
{{- .Values.instanceOverride | default .Release.Name -}}
{{- end -}}

{{- define "ploeg.labels" -}}
app.kubernetes.io/name: ploeg
app.kubernetes.io/instance: {{ include "ploeg.instance" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- define "ploeg.selectorLabels" -}}
app.kubernetes.io/name: ploeg
app.kubernetes.io/instance: {{ include "ploeg.instance" . }}
{{- end -}}

{{/*
ploeg.imageRef renders one image reference from a {repository, tag, digest}
block. The digest belongs to the appVersion build, so it is appended only
while the tag is the appVersion; a tag a cluster sets wins, and a tag that
carries its own @sha256 is used as written.
*/}}
{{- define "ploeg.imageRef" -}}
{{- $image := .image | default dict -}}
{{- $tag := $image.tag | default .appVersion -}}
{{- if and $image.digest (eq $tag .appVersion) -}}
{{ $image.repository }}:{{ $tag }}@{{ $image.digest }}
{{- else -}}
{{ $image.repository }}:{{ $tag }}
{{- end -}}
{{- end -}}

{{- define "ploeg.image" -}}
{{ include "ploeg.imageRef" (dict "image" .Values.image "appVersion" .Chart.AppVersion) }}
{{- end -}}

{{- define "ploeg.claudeRunnerImage" -}}
{{ include "ploeg.imageRef" (dict "image" .Values.claudeRunner.image "appVersion" .Chart.AppVersion) }}
{{- end -}}

{{- define "ploeg.mcpName" -}}
{{- .Values.mcp.name | default (printf "%s-mcp" (include "ploeg.fullname" .)) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "ploeg.claudeRunnerName" -}}
{{- .Values.claudeRunner.name | default (printf "%s-claude-runner" (include "ploeg.fullname" .)) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "ploeg.componentLabels" -}}
app.kubernetes.io/part-of: ploeg
app.kubernetes.io/instance: {{ include "ploeg.instance" .root }}
app.kubernetes.io/version: {{ .root.Chart.AppVersion | quote }}
helm.sh/chart: {{ printf "%s-%s" .root.Chart.Name .root.Chart.Version }}
app.kubernetes.io/managed-by: {{ .root.Release.Service }}
{{- end -}}

{{/*
ploeg.requireIntegrations fails the render when an external service that
ploegd or its workers need is unset.
*/}}
{{- define "ploeg.requireIntegrations" -}}
{{- $e := .Values.executor -}}
{{- $litellm := $e.litellm | default dict -}}
{{- if and (ne $e.workerAuth.mode "legacy") (not $litellm.adminUrl) -}}
{{- fail "executor.litellm.adminUrl is required while executor.workerAuth.mode is managed: ploegd refuses to start without the LiteLLM management URL, e.g. http://litellm.<namespace>.svc.cluster.local:4000" -}}
{{- end -}}
{{- if $e.enabled -}}
{{- if not $litellm.baseUrl -}}
{{- fail "executor.litellm.baseUrl is required when executor.enabled is true: the model gateway URL workers call, e.g. http://litellm.<namespace>.svc.cluster.local:4000/v1" -}}
{{- end -}}
{{- $forge := include "ploeg.forge" . | fromJson -}}
{{- if and (not $forge.url) (not (include "ploeg.runtimeForgesOnly" .)) -}}
{{- fail (printf "executor.%s.url is required when executor.enabled is true: the forge URL workers clone from and push to. A release without a static forge needs a runtime forge connection instead: config.targetRegistration.enabled and a config.connections.allow entry with port forge (ADR-0193)" $forge.kind) -}}
{{- end -}}
{{- include "ploeg.requireServedPlans" . -}}
{{- end -}}
{{- include "ploeg.requireMintingForges" . -}}
{{- end -}}

{{/*
ploeg.requireServedPlans fails the render when a Team of executor.teams would
get Runs none of its workloads claim. The chart renders one workload per Role
of executor.teams[].plan, while ploegd reads config.teams.<name>.plan and, once
the file holds any plan, no other.
*/}}
{{- define "ploeg.requireServedPlans" -}}
{{- $filePlans := dict -}}
{{- range $name, $team := (dig "teams" dict (.Values.config | default dict)) -}}
{{- with ($team | default dict).plan -}}
{{- $_ := set $filePlans $name . -}}
{{- end -}}
{{- end -}}
{{- if $filePlans -}}
{{- range $team := .Values.executor.teams -}}
{{- $served := list -}}
{{- range $role := (include "ploeg.teamRoles" $team | fromJsonArray) -}}
{{- $served = append $served ($role.name | default "") -}}
{{- end -}}
{{- $filePlan := get $filePlans $team.name -}}
{{- if and $team.plan (not $filePlan) -}}
{{- fail (printf "executor.teams[%s].plan is never read: ploegd takes every plan from config.teams once one stands there (%s). Keep all plans in executor.teams[].plan, which ploegd reads too, and remove config.teams.<name>.plan" $team.name (keys $filePlans | sortAlpha | join ", ")) -}}
{{- end -}}
{{- if $filePlan -}}
{{- range $round := ($filePlan.rounds | default list) -}}
{{- range $role := ($round.roles | default list) -}}
{{- if not (has $role.name $served) -}}
{{- fail (printf "config.teams.%s.plan has Role %s, but executor.teams[%s].plan does not, so no worker would ever claim its Runs. Put the plan in executor.teams[].plan, which ploegd reads too, and remove config.teams.%s.plan" $team.name $role.name $team.name $team.name) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
ploeg.runtimeForgeAllowed is true when the configuration file lets an
operator register Work Targets at runtime on a forge connection: its
targetRegistration is enabled and connections.allow names the forge port
(ADR-0193, ADR-0195).
*/}}
{{- define "ploeg.runtimeForgeAllowed" -}}
{{- $cfg := .Values.config | default dict -}}
{{- if ($cfg.targetRegistration | default dict).enabled -}}
{{- range (($cfg.connections | default dict).allow | default list) -}}
{{- if eq (toString .port) "forge" -}}true{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
ploeg.runtimeForgesOnly is true when no forge block sets a url and runtime
forge connections are allowed: every forge of the release is a runtime
connection, so a worker holds no forge URL and no forge credential, and each
claim carries the Run's forge and a credential minted through its target's
connection.
*/}}
{{- define "ploeg.runtimeForgesOnly" -}}
{{- if and (not (include "ploeg.activeForges" . | fromJsonArray)) (include "ploeg.runtimeForgeAllowed" .) -}}true{{- end -}}
{{- end -}}

{{/*
ploeg.activeForges lists the forge blocks that set a url, as a JSON array:
each is a forge ploegd serves (ADR-0192). More than one makes the release
multi-forge.
*/}}
{{- define "ploeg.activeForges" -}}
{{- $ex := .Values.executor -}}
{{- $out := list -}}
{{- range $name := list "forgejo" "gitlab" "github" -}}
{{- if (get $ex $name | default dict).url -}}
{{- $out = append $out $name -}}
{{- end -}}
{{- end -}}
{{- $out | toJson -}}
{{- end -}}

{{- define "ploeg.multiForge" -}}
{{- if gt (len (include "ploeg.activeForges" . | fromJsonArray)) 1 }}true{{ end -}}
{{- end -}}

{{/*
ploeg.forgesWithoutMinting lists, as a JSON array of {forge, needs}, the
active forges ploegd cannot mint a per-Run credential on.
*/}}
{{- define "ploeg.forgesWithoutMinting" -}}
{{- $active := include "ploeg.activeForges" . | fromJsonArray -}}
{{- $ex := .Values.executor -}}
{{- $out := list -}}
{{- if and (has "gitlab" $active) (not $ex.gitlab.mintPerRun) -}}
{{- $out = append $out (dict "forge" "gitlab" "lacks" "sets no mintPerRun" "needs" "GitLab mints a project access token per Run only with a group service account's token in tokenSecret (ADR-0203). Set executor.gitlab.mintPerRun") -}}
{{- end -}}
{{- if and (has "forgejo" $active) (not ($ex.forgejo.botPasswordSecret | default dict).name) -}}
{{- $out = append $out (dict "forge" "forgejo" "lacks" "sets no botPasswordSecret" "needs" "Forgejo mints only with the bot's password on Forgejo 15 or later. Set executor.forgejo.botPasswordSecret") -}}
{{- end -}}
{{- if and (has "github" $active) (not ((.Values.tracker | default dict).github | default dict).appId) -}}
{{- $out = append $out (dict "forge" "github" "lacks" "tracker.github.appId is unset" "needs" "GitHub mints only through a GitHub App. Set tracker.github.appId and tracker.github.appPrivateKeySecret") -}}
{{- end -}}
{{- toJson $out -}}
{{- end -}}

{{/*
ploeg.requireMintingForges fails the render of a release in which a forge
cannot mint per-Run credentials. With more than one forge the worker pods hold
no forge credential, so ploegd mints every Run's (ADR-0192), and ploegd refuses
the same release at start. With one forge ploegd ends every writing Run stuck
unless executor.sharedForgeToken lets it push with the token all workers share.
*/}}
{{- define "ploeg.requireMintingForges" -}}
{{- $active := include "ploeg.activeForges" . | fromJsonArray -}}
{{- $names := join ", " $active -}}
{{- range $f := (include "ploeg.forgesWithoutMinting" . | fromJsonArray) -}}
{{- if gt (len $active) 1 -}}
{{- fail (printf "executor.%s is active beside another forge (%s) but %s: in a release with more than one forge ploegd mints every Run's forge credential (ADR-0192), and %s, or unset executor.%s.url" $f.forge $names $f.lacks $f.needs $f.forge) -}}
{{- end -}}
{{- if and $.Values.executor.enabled (not $.Values.executor.sharedForgeToken) -}}
{{- fail (printf "executor.%s is active but %s, so ploegd mints no push credential and ends every writing Run stuck: %s. To let writing Runs push with the one token every worker shares, set supportProfile: unsupported and executor.sharedForgeToken: true (threat model, finding F-30)" $f.forge $f.lacks $f.needs) -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- define "ploeg.apiUrl" -}}
{{ .Values.executor.apiUrl | default (printf "http://%s:%v" (include "ploeg.fullname" .) .Values.service.port) }}
{{- end -}}

{{- define "ploeg.forge" -}}
{{- $e := .Values.executor -}}
{{- $kind := $e.forge | default "forgejo" -}}
{{- $cfg := (index $e $kind) | default dict -}}
{{- dict
      "kind" $kind
      "url" ($cfg.url | default "")
      "tokenSecret" ($cfg.tokenSecret | default dict)
      "readTokenSecret" ($cfg.readTokenSecret | default dict)
    | toJson -}}
{{- end -}}

{{/*
ploeg.teamRoles expands one team into the distinct Roles that need their own
workload, as a JSON array. Both executors range over this, so they cannot
disagree about how many workloads a team has.

A Role recurring across Rounds is ONE workload doing another stint — the
review→fix loop depends on that — so the list is deduplicated by name. Two
definitions of the same name that differ are a configuration error and fail
the render rather than silently picking one: pod shape is fixed at render
time, and a Role cannot be a small model in round 1 and a large one in
round 3.

A team with no plan yields a single empty entry: one workload, no role, and a
pod byte-identical to the pre-Shift shape.
*/}}
{{- define "ploeg.teamRoles" -}}
{{- $roles := list }}
{{- $seen := dict }}
{{- $team := . }}
{{- range $round := ($team.plan | default list) }}
{{- range $role := ($round.roles | default list) }}
{{- $prev := get $seen $role.name }}
{{- if $prev }}
{{- if ne (toJson $prev) (toJson $role) }}
{{- fail (printf "team %s: role %q is defined twice with different settings; one role is one workload, so its shape must not change between rounds" $team.name $role.name) }}
{{- end }}
{{- else }}
{{- $_ := set $seen $role.name $role }}
{{- $roles = append $roles $role }}
{{- end }}
{{- end }}
{{- end }}
{{- if not $roles }}
{{- $roles = list dict }}
{{- end }}
{{- toJson $roles }}
{{- end -}}

{{/*
ploeg.teamMaxRunning is a team's concurrency cap, 0 when unlimited. It
resolves the way ploegd does: config.teams.<name>.maxRunning wins over
executor.teams[].maxRunning.
Context: (dict "root" $ "team" <team>).
*/}}
{{- define "ploeg.teamMaxRunning" -}}
{{- $fromConfig := dig "teams" .team.name "maxRunning" 0 (.root.Values.config | default dict) | int }}
{{- $fromConfig | default (.team.maxRunning | default 0) | int }}
{{- end -}}

{{/*
ploeg.teamSpendCap is a team's spend cap as JSON {usd, period}. It resolves
the way ploegd does: config.teams.<name>.spendCap wins over
executor.teams[].spendCap, which wins over executor.spendCap.
Context: (dict "root" $ "team" <team>).
*/}}
{{- define "ploeg.teamSpendCap" -}}
{{- $fromConfig := dig "teams" .team.name "spendCap" dict (.root.Values.config | default dict) -}}
{{- $cap := .root.Values.executor.spendCap | default dict -}}
{{- if hasKey .team "spendCap" }}{{- $cap = .team.spendCap | default dict -}}{{- end -}}
{{- if $fromConfig }}{{- $cap = $fromConfig -}}{{- end -}}
{{- toJson (dict "usd" ($cap.usd | default 0 | float64) "period" ($cap.period | default "")) -}}
{{- end -}}

{{/*
ploeg.maxReplicaCount is a workload's KEDA ceiling: the role's or team's
maxReplicaCount (default 1), never above the team's concurrency cap.
Context: (dict "root" $ "team" <team> "role" <role>).
*/}}
{{- define "ploeg.maxReplicaCount" -}}
{{- $replicas := .role.maxReplicaCount | default .team.maxReplicaCount | default 1 | int }}
{{- $cap := include "ploeg.teamMaxRunning" . | int }}
{{- if and (gt $cap 0) (gt $replicas $cap) }}{{ $cap }}{{ else }}{{ $replicas }}{{ end }}
{{- end -}}

{{/*
ploeg.workloadName is the workload's name: <fullname>-worker-<team> for a
plan-less team (unchanged), <fullname>-worker-<team>-<role> for a Role.
Context: (dict "root" $ "team" <team> "role" <role>).
*/}}
{{- define "ploeg.workloadName" -}}
{{- $name := printf "%s-worker-%s" (include "ploeg.fullname" .root) .team.name }}
{{- if .role.name }}{{- $name = printf "%s-%s" $name .role.name }}{{- end }}
{{- with .suffix }}{{- $name = printf "%s-%s" $name . }}{{- end }}
{{- if gt (len $name) 63 }}
{{- fail (printf "workload name %q exceeds 63 characters; shorten the team or role name" $name) }}
{{- end }}
{{- $name }}
{{- end -}}

{{- define "ploeg.isolationQualifiedHarnesses" -}}
{{- list "openhands" "openhands-agent-server" "acp/openhands" "acp/opencode" "acp/qwen-code" "acp/goose" "acp/pi" "acp/codex" "acp/hermes" "claude-code" "exec" | toJson -}}
{{- end -}}

{{/*
ploeg.credentialModesOutsideHarness lists the per-workload credential modes
under which the harness never holds the Run's forge token or model key
(ADR-0034). The chart renders no credential gateway (ADR-0197) yet, so only
both in-worker proxies qualify; ploegd also accepts a claim its Team's
gateway admitted.
*/}}
{{- define "ploeg.credentialModesOutsideHarness" -}}
{{- list "proxy" | toJson -}}
{{- end -}}

{{/*
ploeg.requireCredentialIsolation fails the render for a Role workload whose
harness would hold its Run's forge token or model key: an unqualified
harness, DinD, or either credential proxy off. It holds under every
supportProfile (ADR-0034, amended 2026-11-18). Context: (dict "root" $
"who" <team/role> "harness" <qualification key> "dind" <bool> "isolation"
<ploeg.credentialIsolation result>).
*/}}
{{- define "ploeg.requireCredentialIsolation" -}}
{{- $modes := include "ploeg.credentialModesOutsideHarness" .root | fromJsonArray -}}
{{- $qualified := include "ploeg.isolationQualifiedHarnesses" .root | fromJsonArray -}}
{{- $missing := list -}}
{{- if not (has .harness $qualified) -}}
{{- $missing = append $missing (printf "harness %s is not qualified to run with its credentials isolated (qualified: %s)" .harness (join ", " $qualified)) -}}
{{- end -}}
{{- if .dind -}}
{{- $missing = append $missing "harness.dind is true, and a DinD harness reaches a privileged Docker daemon that is root on the node" -}}
{{- end -}}
{{- if not (has .isolation.forgeToken $modes) -}}
{{- $missing = append $missing "forge token isolation is off (executor.forgeTokenIsolation or harness.credentialIsolation is not proxy)" -}}
{{- end -}}
{{- if not (has .isolation.llmKey $modes) -}}
{{- $missing = append $missing "model key isolation is off (executor.litellm.keyIsolation or harness.credentialIsolation is not proxy)" -}}
{{- end -}}
{{- if $missing -}}
{{- fail (printf "team %s: credential_isolation_required: every Role runs with its forge token and model key isolated from its harness (ADR-0034), and %s. Run it on a qualified harness with both proxies on and no DinD; see docs/ops/managed-workers.md#credential-isolation-is-required" .who (join "; " $missing)) -}}
{{- end -}}
{{- end -}}

{{- define "ploeg.qualifiedHarnesses" -}}
{{- list "openhands" "openhands-agent-server" "acp/openhands" "acp/opencode" "acp/qwen-code" "acp/goose" "acp/pi" "acp/codex" "acp/hermes" "claude-code" "exec" | toJson -}}
{{- end -}}

{{/*
ploeg.roleWorkloads expands one (team, Role) into a workload per allowed
Harness (ADR-0099), as a JSON array of {role, key, suffix, default,
qualified}. role is the Role entry the pod template renders, with the
allowlist entry as its harness block. A team without harnesses yields its one
configured Harness with an empty suffix, so its workload renders unchanged.
Context: (dict "root" $ "team" <team> "role" <Role entry or empty dict>).
*/}}
{{- define "ploeg.roleWorkloads" -}}
{{- $root := .root }}
{{- $team := .team }}
{{- $role := .role | default dict }}
{{- $qualified := include "ploeg.qualifiedHarnesses" . | fromJsonArray }}
{{- $out := list }}
{{- if not $team.harnesses }}
{{- if or $role.harnesses $role.defaultHarness }}
{{- fail (printf "team %s: role %q narrows harnesses, but the team lists none in executor.teams[].harnesses" $team.name $role.name) }}
{{- end }}
{{- $id := include "ploeg.roleHarness" (dict "root" $root "team" $team "role" $role) | fromJson }}
{{- $key := include "ploeg.qualificationHarnessName" (dict "name" $id.name "acpProfile" $id.acpProfile) }}
{{- $ce := include "ploeg.claudeEnvironment" (dict "root" $root "team" $team "role" $role) | fromJson }}
{{- $carrier := "" }}
{{- if eq $id.name "claude-environment" }}{{- $carrier = $ce.carrier }}{{- end }}
{{- if and $carrier (not $ce.environmentId) }}
{{- fail (printf "team %s: harness.claudeEnvironment.carrier %s requires harness.claudeEnvironment.environmentId" ($role.name | default $team.name) $carrier) }}
{{- end }}
{{- $out = append $out (dict "role" $role "key" $key "suffix" "" "default" true "qualified" (has $key $qualified) "carrier" $carrier "environmentId" $ce.environmentId) }}
{{- else }}
{{- if not $role.name }}
{{- fail (printf "team %s: harnesses needs a plan; a team without one runs its single harness" $team.name) }}
{{- end }}
{{- if $role.harness }}
{{- fail (printf "team %s: role %q sets harness while the team lists harnesses; narrow the list with the role's harnesses instead" $team.name $role.name) }}
{{- end }}
{{- $keys := list }}
{{- $teamDefault := "" }}
{{- $entries := list }}
{{- range $entry := $team.harnesses }}
{{- $r := omit $role "harness" "harnesses" "defaultHarness" }}
{{- $_ := set $r "harness" (omit $entry "default") }}
{{- $id := include "ploeg.roleHarness" (dict "root" $root "team" $team "role" $r) | fromJson }}
{{- $key := include "ploeg.qualificationHarnessName" (dict "name" $id.name "acpProfile" $id.acpProfile) }}
{{- if eq $id.name "claude-environment" }}
{{- fail (printf "team %s: claude-environment is paid by the team's Claude plan and cannot be in harnesses (ADR-0084, ADR-0098)" $team.name) }}
{{- end }}
{{- if has $key $keys }}
{{- fail (printf "team %s: harness %q is listed twice in harnesses" $team.name $key) }}
{{- end }}
{{- $keys = append $keys $key }}
{{- if $entry.default }}
{{- if $teamDefault }}
{{- fail (printf "team %s: more than one harnesses entry is the default" $team.name) }}
{{- end }}
{{- $teamDefault = $key }}
{{- end }}
{{- if or (not $role.harnesses) (has $key $role.harnesses) }}
{{- $entries = append $entries (dict "role" $r "key" $key "suffix" (replace "/" "-" $key) "qualified" (has $key $qualified)) }}
{{- end }}
{{- end }}
{{- range $k := ($role.harnesses | default list) }}
{{- if not (has $k $keys) }}
{{- fail (printf "team %s: role %q allows harness %q, which the team's harnesses do not list" $team.name $role.name $k) }}
{{- end }}
{{- end }}
{{- $narrowed := list }}
{{- range $e := $entries }}{{- $narrowed = append $narrowed $e.key }}{{- end }}
{{- $default := $role.defaultHarness | default "" }}
{{- if and $default (not (has $default $narrowed)) }}
{{- fail (printf "team %s: role %q has defaultHarness %q outside its allowed harnesses" $team.name $role.name $default) }}
{{- end }}
{{- if not $default }}
{{- $default = ternary $teamDefault (first $narrowed) (has $teamDefault $narrowed) }}
{{- end }}
{{- range $e := $entries }}
{{- $out = append $out (merge (dict "default" (eq $e.key $default)) $e) }}
{{- end }}
{{- end }}
{{- toJson $out }}
{{- end -}}

{{/*
ploeg.workerWorkloads is ploeg.roleWorkloads without the workloads whose
Runs the person's own Claude Code carries (ADR-0112): no worker claims such
a Run, so the chart renders no ScaledJob, CronJob or sandbox for it. Same
context as ploeg.roleWorkloads.
*/}}
{{- define "ploeg.workerWorkloads" -}}
{{- $out := list }}
{{- range $w := (include "ploeg.roleWorkloads" . | fromJsonArray) }}
{{- if not (has ($w.carrier | default "") (list "client" "routine")) }}
{{- $out = append $out $w }}
{{- end }}
{{- end }}
{{- toJson $out }}
{{- end -}}

{{/*
ploeg.claudeEnvironment resolves a (team, Role) workload's claude-environment
environmentId and carrier through the role -> team -> global chain, as JSON.
Context: (dict "root" $ "team" <team entry> "role" <Role entry or empty dict>).
*/}}
{{- define "ploeg.claudeEnvironment" -}}
{{- $gce := (.root.Values.executor.harness | default dict).claudeEnvironment | default dict }}
{{- $tce := (.team.harness | default dict).claudeEnvironment | default dict }}
{{- $rce := ((.role | default dict).harness | default dict).claudeEnvironment | default dict }}
{{- dict "environmentId" ($rce.environmentId | default ($tce.environmentId | default ($gce.environmentId | default ""))) "carrier" ($rce.carrier | default ($tce.carrier | default ($gce.carrier | default ""))) | toJson }}
{{- end -}}

{{- define "ploeg.qualificationHarnessName" -}}
{{- if eq .name "acp" -}}
{{- printf "acp/%s" (.acpProfile | default "opencode") -}}
{{- else -}}
{{- .name -}}
{{- end -}}
{{- end -}}

{{- define "ploeg.harnessContainer" -}}
{{- $value := .root.Values.executor.harnessContainer | default "separate" -}}
{{- if hasKey .override "value" -}}{{- $value = .override.value -}}{{- end -}}
{{- if not (has $value (list "separate" "shared")) -}}
{{- fail (printf "team %s: harnessContainer must be separate or shared, not %q" .who $value) -}}
{{- end -}}
{{- $legacy := "" -}}
{{- if eq .name "claude-environment" -}}
{{- $legacy = "harness claude-environment runs its claude CLI in the worker's container" -}}
{{- else if .dind -}}
{{- $legacy = "harness.dind is true" -}}
{{- else if .isolation.offReason -}}
{{- $legacy = printf "a credential proxy is off (%s)" .isolation.offReason -}}
{{- end -}}
{{- if and $legacy (eq $value "separate") -}}
{{- if hasKey .override "value" -}}
{{- fail (printf "team %s: harness.harnessContainer is separate, but %s; a separate harness container needs both credential proxies and no DinD (ADR-0138). Set harness.harnessContainer: shared for this workload" .who $legacy) -}}
{{- end -}}
{{- $value = "shared" -}}
{{- end -}}
{{- $value -}}
{{- end -}}

{{- define "ploeg.workerImage" -}}
{{ include "ploeg.imageRef" (dict "image" .Values.worker.image "appVersion" .Chart.AppVersion) }}
{{- end -}}

{{- define "ploeg.workerContainerSecurityContext" -}}
{{- $harness := .Values.executor.workerSecurityContext | default dict -}}
{{- $context := dict "runAsNonRoot" true "runAsUser" ($harness.runAsUser | default 1000) "runAsGroup" ($harness.runAsGroup | default 1000) "allowPrivilegeEscalation" false "readOnlyRootFilesystem" true "capabilities" (dict "drop" (list "ALL")) "seccompProfile" (dict "type" "RuntimeDefault") -}}
{{- toYaml (mergeOverwrite $context (.Values.executor.workerContainerSecurityContext | default dict)) -}}
{{- end -}}

{{- define "ploeg.credentialIsolation" -}}
{{- $llmKey := .root.Values.executor.litellm.keyIsolation | default "" -}}
{{- $forgeToken := .root.Values.executor.forgeTokenIsolation | default "" -}}
{{- $offReason := "" -}}
{{- if hasKey .override "value" -}}
{{- $llmKey = .override.value | default "" -}}
{{- $forgeToken = .override.value | default "" -}}
{{- else if .dind -}}
{{- $llmKey = "" -}}
{{- $forgeToken = "" -}}
{{- $offReason = "dind" -}}
{{- else if not (has .harness (include "ploeg.isolationQualifiedHarnesses" . | fromJsonArray)) -}}
{{- $llmKey = "" -}}
{{- $forgeToken = "" -}}
{{- $offReason = "unqualified" -}}
{{- end -}}
{{- if and (not $offReason) (or (not $llmKey) (not $forgeToken)) -}}
{{- $offReason = "disabled" -}}
{{- end -}}
{{- dict "llmKey" $llmKey "forgeToken" $forgeToken "offReason" $offReason | toJson -}}
{{- end -}}

{{/*
ploeg.roleHarness resolves a (team, Role) workload's Harness name and acp
profile through the role -> team -> global chain, as JSON {name, acpProfile}.
The worker pod template and ploegd's PLOEG_TEAM_HARNESSES both read it, so
what ploegd says a Role is configured with cannot drift from the worker's
PLOEG_HARNESS and PLOEG_ACP_PROFILE (ADR-0097). Context: (dict "root" $
"team" <team entry> "role" <Role entry or empty dict>).
*/}}
{{- define "ploeg.roleHarness" -}}
{{- $gh := .root.Values.executor.harness | default dict }}
{{- $th := .team.harness | default dict }}
{{- $rh := (.role | default dict).harness | default dict }}
{{- $ga := $gh.acp | default dict }}
{{- $ta := $th.acp | default dict }}
{{- $ra := $rh.acp | default dict }}
{{- dict "name" ($rh.name | default ($th.name | default ($gh.name | default "openhands"))) "acpProfile" ($ra.profile | default ($ta.profile | default $ga.profile)) | toJson }}
{{- end -}}

{{- define "ploeg.roleValuePath" -}}
{{- $role := .role | default dict }}
{{- if eq .tier "role" }}
{{- if .team.harnesses }}
{{- $identity := include "ploeg.roleHarness" (dict "root" .root "team" .team "role" $role) | fromJson }}
{{- printf "executor.teams[%s].harnesses[%s].%s" .team.name (include "ploeg.qualificationHarnessName" (dict "name" $identity.name "acpProfile" $identity.acpProfile)) .field }}
{{- else }}
{{- printf "executor.teams[%s].plan[].roles[%s].harness.%s" .team.name $role.name .field }}
{{- end }}
{{- else if eq .tier "team" }}
{{- printf "executor.teams[%s].harness.%s" .team.name .field }}
{{- else }}
{{- printf "executor.harness.%s" .field }}
{{- end }}
{{- end -}}

{{- define "ploeg.roleHarnessImage" -}}
{{- $root := .root }}
{{- $gh := $root.Values.executor.harness | default dict }}
{{- $th := .team.harness | default dict }}
{{- $rh := (.role | default dict).harness | default dict }}
{{- $name := (include "ploeg.roleHarness" . | fromJson).name }}
{{- $tier := dict "root" $root "team" .team "role" .role "field" "image" }}
{{- $resolved := dict "image" "" "path" "" }}
{{- if $rh.image }}
{{- $resolved = dict "image" $rh.image "path" (include "ploeg.roleValuePath" (merge (dict "tier" "role") $tier)) }}
{{- else if $th.image }}
{{- $resolved = dict "image" $th.image "path" (include "ploeg.roleValuePath" (merge (dict "tier" "team") $tier)) }}
{{- else if has $name (list "claude-code" "claude-environment") }}
{{- if and (eq ($gh.name | default "") $name) $gh.image }}
{{- $resolved = dict "image" $gh.image "path" "executor.harness.image" }}
{{- else }}
{{- $resolved = dict "image" (include "ploeg.claudeRunnerImage" $root) "path" "claudeRunner.image" }}
{{- end }}
{{- else if $gh.image }}
{{- $resolved = dict "image" $gh.image "path" "executor.harness.image" }}
{{- else if $root.Values.executor.runnerImage }}
{{- $resolved = dict "image" $root.Values.executor.runnerImage "path" "executor.runnerImage" }}
{{- end }}
{{- toJson $resolved }}
{{- end -}}

{{- define "ploeg.roleClaudePlugins" -}}
{{- $gcc := (.root.Values.executor.harness | default dict).claudeCode | default dict }}
{{- $tcc := (.team.harness | default dict).claudeCode | default dict }}
{{- $rcc := ((.role | default dict).harness | default dict).claudeCode | default dict }}
{{- dict "plugins" ($rcc.plugins | default ($tcc.plugins | default ($gcc.plugins | default list))) "permissionMode" ($rcc.permissionMode | default ($tcc.permissionMode | default ($gcc.permissionMode | default ""))) "permissions" ($rcc.permissions | default ($tcc.permissions | default ($gcc.permissions | default dict))) | toJson }}
{{- end -}}

{{- define "ploeg.runIdentityAudiences" -}}
{{- $root := . }}
{{- $teams := dict }}
{{- if $root.Values.executor.enabled }}
{{- range $team := $root.Values.executor.teams }}
{{- $roles := dict }}
{{- range $role := (include "ploeg.teamRoles" $team | fromJsonArray) }}
{{- $auds := list }}
{{- range $w := (include "ploeg.workerWorkloads" (dict "root" $root "team" $team "role" $role) | fromJsonArray) }}
{{- if eq (include "ploeg.roleHarness" (dict "root" $root "team" $team "role" $w.role) | fromJson).name "claude-code" }}
{{- range $p := (include "ploeg.roleClaudePlugins" (dict "root" $root "team" $team "role" $w.role) | fromJson).plugins }}
{{- with $p.runIdentity }}{{- $auds = append $auds .audience }}{{- end }}
{{- end }}
{{- end }}
{{- end }}
{{- if $auds }}
{{- $_ := set $roles ($role.name | default "") (uniq $auds) }}
{{- end }}
{{- end }}
{{- if $roles }}
{{- $_ := set $teams $team.name $roles }}
{{- end }}
{{- end }}
{{- end }}
{{- toJson $teams }}
{{- end -}}

{{- define "ploeg.roleToolchains" -}}
{{- $gh := .root.Values.executor.harness | default dict }}
{{- $th := .team.harness | default dict }}
{{- $rh := (.role | default dict).harness | default dict }}
{{- $tier := dict "root" .root "team" .team "role" .role "field" "toolchains" }}
{{- $resolved := dict "toolchains" (list) "path" "executor.harness.toolchains" }}
{{- if $rh.toolchains }}
{{- $resolved = dict "toolchains" $rh.toolchains "path" (include "ploeg.roleValuePath" (merge (dict "tier" "role") $tier)) }}
{{- else if $th.toolchains }}
{{- $resolved = dict "toolchains" $th.toolchains "path" (include "ploeg.roleValuePath" (merge (dict "tier" "team") $tier)) }}
{{- else if $gh.toolchains }}
{{- $resolved = dict "toolchains" $gh.toolchains "path" "executor.harness.toolchains" }}
{{- end }}
{{- toJson $resolved }}
{{- end -}}

{{- define "ploeg.workerImageSource" -}}
{{- if .Values.executor.workerImage }}
{{- dict "image" .Values.executor.workerImage "path" "executor.workerImage" | toJson }}
{{- else }}
{{- dict "image" (include "ploeg.workerImage" .) "path" "worker.image" | toJson }}
{{- end }}
{{- end -}}

{{- define "ploeg.ploegdWorkerImageSource" -}}
{{- if .Values.executor.workerImage }}
{{- dict "image" .Values.executor.workerImage "path" "executor.workerImage" | toJson }}
{{- else }}
{{- dict "image" (include "ploeg.image" .) "path" "image" | toJson }}
{{- end }}
{{- end -}}

{{- define "ploeg.workerBinImageSource" -}}
{{- if .separate }}
{{- include "ploeg.workerImageSource" .root }}
{{- else }}
{{- include "ploeg.ploegdWorkerImageSource" .root }}
{{- end }}
{{- end -}}

{{/*
ploeg.workerPodTemplate renders the worker pod template for one team —
shared by every executor (ScaledJob, CronJob). Context: (dict "root" $
"team" <team entry>). The team's optional `harness` block overrides the
global executor.harness defaults field-by-field (explicit hasKey checks, so
`dind: false` overrides correctly — sprig merge would drop it).
*/}}
{{- define "ploeg.workerPodTemplate" -}}
{{- $root := .root }}
{{- $team := .team }}
{{/* role is the (team, role) workload's Role entry; empty dict = a plan-less
     team, whose single workload is byte-identical to the pre-Shift shape. The
     override chain gains a tier: role -> team -> global. */}}
{{- $role := .role | default dict }}
{{- $gh := $root.Values.executor.harness | default dict }}
{{- $th := $team.harness | default dict }}
{{- $rh := $role.harness | default dict }}
{{- $identity := include "ploeg.roleHarness" (dict "root" $root "team" $team "role" $role) | fromJson }}
{{- $hName := $identity.name }}
{{- $hImage := (include "ploeg.roleHarnessImage" (dict "root" $root "team" $team "role" $role) | fromJson).image }}
{{- if not $hImage }}
{{- fail (printf "team %s: no agent image; set executor.harness.image, or harness.image on the team or Role, for example to ghcr.io/ploeg-hq/agent-runner by digest. The chart names no default agent image" $team.name) }}
{{- end }}
{{- $hEntrypoint := $rh.entrypoint | default ($th.entrypoint | default $gh.entrypoint) }}
{{- $hArgs := $rh.args | default ($th.args | default $gh.args) }}
{{- $hOutcomeFile := $rh.outcomeFile | default ($th.outcomeFile | default $gh.outcomeFile) }}
{{- $hTimeout := $rh.timeout | default ($th.timeout | default $gh.timeout) }}
{{- $hIdleTimeout := $rh.idleTimeout | default ($th.idleTimeout | default $gh.idleTimeout) }}
{{- $hToolchains := (include "ploeg.roleToolchains" (dict "root" $root "team" $team "role" $role) | fromJson).toolchains }}
{{- $hVerify := $rh.verify | default ($th.verify | default $gh.verify) }}
{{- $hVerifyTimeout := $rh.verifyTimeout | default ($th.verifyTimeout | default $gh.verifyTimeout) }}
{{- $hTelemetry := $rh.telemetry | default ($th.telemetry | default $gh.telemetry) }}
{{- /* claude-code Team plugins (ADR-0139): the most specific list wins whole,
     rendered only into a claude-code pod. A Secret-backed variable becomes a
     PLOEG_CLAUDE_PLUGIN_ENV_<plugin>_<var> secretKeyRef, the only variables
     the worker lets a plugin declaration read. */}}
{{- $ccSettings := include "ploeg.roleClaudePlugins" (dict "root" $root "team" $team "role" $role) | fromJson }}
{{- $ccPlugins := $ccSettings.plugins }}
{{- $ccPluginJson := list }}
{{- $ccPluginSecrets := list }}
{{- if eq $hName "claude-code" }}
{{- $ploegSecrets := list $root.Values.executor.litellm.masterKeySecret.name }}
{{- with $root.Values.executor.workerAuth.bootstrapSecret }}{{- $ploegSecrets = append $ploegSecrets .name }}{{- end }}
{{- with $root.Values.executor.workerAuth.staticInferenceSecret }}{{- $ploegSecrets = append $ploegSecrets .name }}{{- end }}
{{- $credentialForges := include "ploeg.activeForges" $root | fromJsonArray }}
{{- $credentialForges = append $credentialForges ($root.Values.executor.forge | default "forgejo") | uniq }}
{{- range $forgeName := $credentialForges }}
{{- $forgeBlock := get $root.Values.executor $forgeName | default dict }}
{{- range $secretField := list "tokenSecret" "readTokenSecret" "botPasswordSecret" }}
{{- with (get $forgeBlock $secretField | default dict).name }}{{- $ploegSecrets = append $ploegSecrets . }}{{- end }}
{{- end }}
{{- end }}
{{- with ((($root.Values.tracker | default dict).github | default dict).appPrivateKeySecret | default dict).name }}{{- $ploegSecrets = append $ploegSecrets . }}{{- end }}
{{- with $root.Values.runIdentity }}{{- with .signingKeySecret }}{{- $ploegSecrets = append $ploegSecrets .name }}{{- end }}{{- end }}
{{- with $root.Values.transactionToken }}{{- with .signingKeySecret }}{{- $ploegSecrets = append $ploegSecrets .name }}{{- end }}{{- end }}
{{- range $i, $p := $ccPlugins }}
{{- $envJson := list }}
{{- range $j, $e := ($p.env | default list) }}
{{- if $e.secret }}
{{- if has $e.secret.name $ploegSecrets }}
{{- fail (printf "team %s: Claude Code plugin %s reads %s from Secret %s, which holds a Ploeg credential; a plugin never receives one (ADR-0139)" $team.name $p.name $e.name $e.secret.name) }}
{{- end }}
{{- $var := printf "PLOEG_CLAUDE_PLUGIN_ENV_%d_%d" $i $j }}
{{- $ccPluginSecrets = append $ccPluginSecrets (dict "var" $var "secret" $e.secret) }}
{{- $envJson = append $envJson (dict "name" $e.name "fromEnv" $var) }}
{{- else }}
{{- $envJson = append $envJson (dict "name" $e.name "value" ($e.value | default "")) }}
{{- end }}
{{- end }}
{{- $entry := dict "name" $p.name "marketplace" $p.marketplace }}
{{- if $envJson }}{{- $_ := set $entry "env" $envJson }}{{- end }}
{{- if $p.hookTimeout }}{{- $_ := set $entry "hookTimeout" $p.hookTimeout }}{{- end }}
{{- with $p.runIdentity }}{{- $_ := set $entry "runIdentity" (dict "audience" .audience) }}{{- end }}
{{- $ccPluginJson = append $ccPluginJson $entry }}
{{- end }}
{{- end }}
{{- /* Each toolchain is an image volume the kubelet pulls, mounted read-only
     at /opt/ploeg/toolchains/<name>. The worker learns the mounted PATH
     directories from PLOEG_TOOLCHAINS, so the Run's sandbox needs no
     registry egress (Ploeg ADR-0035). */}}
{{- $toolchainEnv := list }}
{{- range $tc := $hToolchains }}
{{- $mount := printf "/opt/ploeg/toolchains/%s" $tc.name }}
{{- $paths := list }}
{{- range $p := ($tc.path | default (list "/bin")) }}
{{- $paths = append $paths (printf "%s/%s" $mount (trimPrefix "/" $p)) }}
{{- end }}
{{- $toolchainEnv = append $toolchainEnv (dict "name" $tc.name "path" $paths "env" ($tc.env | default dict)) }}
{{- end }}
{{- $hDind := eq (include "ploeg.roleUsesDind" (dict "root" $root "team" $team "role" $role)) "true" }}
{{- if and (eq (include "ploeg.workerAdmissionSetting" $root) "true") $hDind }}
{{- fail (printf "team %s: security.workerAdmission forbids privileged DinD; set harness.dind=false at every applicable override" $team.name) }}
{{- end }}
{{- $dt := $root.Values.executor.defaultTarget | default dict }}
{{/* acp harness: same field-by-field override, one level deeper. */}}
{{- $ga := $gh.acp | default dict }}
{{- $ta := $th.acp | default dict }}
{{- $ra := $rh.acp | default dict }}
{{- $acpProfile := $identity.acpProfile }}
{{- $acpArgv := $ra.argv | default ($ta.argv | default $ga.argv) }}
{{- $acpPerm := $ra.permissionMode | default ($ta.permissionMode | default $ga.permissionMode) }}
{{- $acpPrompt := $ra.promptTimeout | default ($ta.promptTimeout | default $ga.promptTimeout) }}
{{- $acpIdle := $ra.idleTimeout | default ($ta.idleTimeout | default $ga.idleTimeout) }}
{{- $acpConfig := $ra.configJson | default ($ta.configJson | default $ga.configJson) }}
{{- $hWebFetch := false }}
{{- if hasKey $rh "webFetch" }}{{- $hWebFetch = $rh.webFetch }}{{- else if hasKey $th "webFetch" }}{{- $hWebFetch = $th.webFetch }}{{- else if hasKey $gh "webFetch" }}{{- $hWebFetch = $gh.webFetch }}{{- end }}
{{- $earlierReasoning := ($rh.agentServer | default dict).earlierReasoning | default (($th.agentServer | default dict).earlierReasoning | default ($gh.agentServer | default dict).earlierReasoning) }}
{{- $who := $team.name }}{{- if $role.name }}{{- $who = printf "%s/%s" $team.name $role.name }}{{- end }}
{{- $isolationOverride := dict }}
{{- if hasKey $rh "credentialIsolation" }}{{- $isolationOverride = dict "value" $rh.credentialIsolation }}{{- else if hasKey $th "credentialIsolation" }}{{- $isolationOverride = dict "value" $th.credentialIsolation }}{{- else if hasKey $gh "credentialIsolation" }}{{- $isolationOverride = dict "value" $gh.credentialIsolation }}{{- end }}
{{- $isolation := include "ploeg.credentialIsolation" (dict "root" $root "harness" (include "ploeg.qualificationHarnessName" (dict "name" $hName "acpProfile" $acpProfile)) "dind" $hDind "override" $isolationOverride) | fromJson }}
{{- $layoutOverride := dict }}
{{- if hasKey $rh "harnessContainer" }}{{- $layoutOverride = dict "value" $rh.harnessContainer }}{{- else if hasKey $th "harnessContainer" }}{{- $layoutOverride = dict "value" $th.harnessContainer }}{{- end }}
{{- $separate := eq (include "ploeg.harnessContainer" (dict "root" $root "name" $hName "dind" $hDind "isolation" $isolation "override" $layoutOverride "who" $who)) "separate" }}
{{- $workerImage := (include "ploeg.workerImageSource" $root | fromJson).image }}
{{- $gateway := include "ploeg.credentialGatewayEnabled" $root }}
{{- $gatewayUrls := dict }}
{{- if $gateway }}
{{- include "ploeg.requireCredentialGatewayValues" $root }}
{{- $gatewayUrls = include "ploeg.credentialGatewayUrls" $root | fromJson }}
{{- end }}
{{- /* claude-environment harness (ADR-0084): same override chain. */}}
{{- $gce := $gh.claudeEnvironment | default dict }}
{{- $tce := $th.claudeEnvironment | default dict }}
{{- $rce := $rh.claudeEnvironment | default dict }}
{{- $ceEnvironment := $rce.environmentId | default ($tce.environmentId | default $gce.environmentId) }}
{{- $ceLoginSecret := $rce.loginSecret | default ($tce.loginSecret | default $gce.loginSecret) }}
{{- $cePoll := $rce.pollInterval | default ($tce.pollInterval | default $gce.pollInterval) }}
{{- $ceLoginVolume := $rce.loginVolume | default ($tce.loginVolume | default $gce.loginVolume) }}
{{- if and (eq $hName "claude-environment") (or (not $ceEnvironment) (and (not $ceLoginSecret) (not $ceLoginVolume))) }}
{{- fail (printf "team %s: harness claude-environment requires harness.claudeEnvironment.environmentId and loginSecret or loginVolume" $who) }}
{{- end }}
{{- if and (eq $hName "acp") (eq ($acpProfile | default "opencode") "custom") (not $acpArgv) }}
{{- fail (printf "team %s: harness.acp.profile=custom requires harness.acp.argv" $who) }}
{{- end -}}
{{- include "ploeg.requireCredentialIsolation" (dict "root" $root "who" $who "harness" (include "ploeg.qualificationHarnessName" (dict "name" $hName "acpProfile" $acpProfile)) "dind" $hDind "isolation" $isolation) -}}
metadata:
  labels:
    app.kubernetes.io/name: ploeg-worker
    ploeg.webgrip.dev/team: {{ $team.name }}
    {{- if $role.name }}
    ploeg.webgrip.dev/role: {{ $role.name }}
    {{- end }}
    {{- if $hDind }}
    # Names the HAZARD, not the workload: this pod carries a privileged
    # docker:dind sidecar, and the ploeg-worker PolicyException is keyed on
    # exactly this label. A pod without dind never carries it and is held to
    # the full baseline — so adding a Role costs no security-repo change, and
    # readers are not waived for a privilege they do not take.
    ploeg.webgrip.dev/privileged-dind: "true"
    {{- end }}
    {{- if and $gateway $root.Values.executor.credentialGateway.acknowledgeSingleNode }}
    ploeg.webgrip.dev/credential-gateway-shared-node: "true"
    {{- end }}
spec:
  restartPolicy: Never
  # The shutdown budget for ploeg-worker's SIGTERM path: abort the harness,
  # revoke the per-run credential, settle its spend, report the outcome. The
  # 30s default SIGKILLed the pod mid-report, which is the silence that made a
  # killed run indistinguishable from a hung one and cost the Round an attempt.
  terminationGracePeriodSeconds: {{ $root.Values.executor.terminationGracePeriodSeconds }}
  # An identity of the workers' own. Naming none left them on `default`, which
  # both trips require-non-default-serviceaccount and makes every workload in
  # the namespace indistinguishable in an audit log. The token stays unmounted
  # either way — a worker needs no Kubernetes API authority at all.
  serviceAccountName: {{ include "ploeg.workerServiceAccountName" $root }}
  automountServiceAccountToken: false
  {{- with $root.Values.imagePullSecrets }}
  imagePullSecrets: {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with $root.Values.executor.nodeSelector }}
  nodeSelector: {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with include "ploeg.runtimeClassName" (dict "root" $root "team" $team "role" $role) }}
  runtimeClassName: {{ . | quote }}
  {{- end }}
  securityContext:
    fsGroup: 1000
    seccompProfile:
      type: RuntimeDefault
  initContainers:
    # Extracts ploeg-worker from the distroless ploegd image via
    # self-copy (no shell in distroless).
    - name: worker-bin
      image: {{ (include "ploeg.workerBinImageSource" (dict "root" $root "separate" $separate) | fromJson).image }}
      command: ["/usr/local/bin/ploeg-worker", "install", "/mnt/bin/ploeg-worker"]
      securityContext:
        runAsNonRoot: true
        runAsUser: 65532
        allowPrivilegeEscalation: false
        capabilities:
          drop: [ALL]
        seccompProfile:
          type: RuntimeDefault
      volumeMounts:
        - name: worker-bin
          mountPath: /mnt/bin
      resources: {{- toYaml $root.Values.executor.workerBinResources | nindent 8 }}
    {{- if $hDind }}
    # DinD sidecar: the harness sandbox and the repo quality gates need a
    # Docker daemon. Requires the ploeg-worker PolicyException. Teams whose
    # harness needs no Docker set harness.dind: false.
    - name: dind
      image: {{ $root.Values.executor.dindImage }}
      restartPolicy: Always
      securityContext:
        privileged: true
      env:
        - name: DOCKER_TLS_CERTDIR
          value: /certs
      startupProbe:
        tcpSocket:
          port: 2376
        periodSeconds: 2
        failureThreshold: 60
        timeoutSeconds: 5
      volumeMounts:
        - name: docker-certs
          mountPath: /certs
        - name: docker-storage
          mountPath: /var/lib/docker
        - name: ci-shared
          mountPath: /mnt/ci-shared
      resources: {{- toYaml (default $root.Values.executor.dindResources $role.dindResources) | nindent 8 }}
    {{- end }}
    {{- if $separate }}
    - name: harness
      image: {{ $hImage }}
      restartPolicy: Always
      command: ["/mnt/bin/ploeg-worker", "harness-serve", "/run/ploeg/launcher/launcher.json"]
      volumeMounts:
        - name: worker-bin
          mountPath: /mnt/bin
          readOnly: true
        - name: harness-launcher
          mountPath: /run/ploeg/launcher
          readOnly: true
        - name: ci-shared
          mountPath: /mnt/ci-shared
        {{- range $tc := $hToolchains }}
        - name: toolchain-{{ $tc.name }}
          mountPath: /opt/ploeg/toolchains/{{ $tc.name }}
          readOnly: true
        {{- end }}
      {{- with $root.Values.executor.workerSecurityContext }}
      securityContext: {{- toYaml . | nindent 8 }}
      {{- end }}
      resources: {{- toYaml (default $root.Values.executor.workerResources $role.workerResources) | nindent 8 }}
    {{- end }}
  containers:
    - name: worker
      {{- if $separate }}
      image: {{ $workerImage }}
      command: ["/usr/local/bin/ploeg-worker"]
      {{- else }}
      image: {{ $hImage }}
      command: ["/mnt/bin/ploeg-worker"]
      {{- end }}
      env:
        {{- if $gateway }}
        - name: PLOEG_API_URL
          value: {{ $gatewayUrls.control | quote }}
        - name: PLOEG_CREDENTIAL_GATEWAY
          value: "on"
        - name: PLOEG_CREDENTIAL_GATEWAY_FORGE_URL
          value: {{ $gatewayUrls.forge | quote }}
        - name: PLOEG_CREDENTIAL_GATEWAY_MCP_URL
          value: {{ $gatewayUrls.mcp | quote }}
        {{- else }}
        - name: PLOEG_API_URL
          value: {{ include "ploeg.workerApiUrl" $root | quote }}
        {{- end }}
        {{- with .pool }}
        - name: PLOEG_POOL
          value: {{ printf "%s/%s" .tenant .harness | quote }}
        {{- else }}
        - name: PLOEG_TEAM
          value: {{ $team.name | quote }}
        {{- end }}
        {{- if $role.name }}
        - name: PLOEG_ROLE
          value: {{ $role.name | quote }}
        {{- end }}
        - name: PLOEG_HARNESS
          value: {{ $hName | quote }}
        {{- if $hEntrypoint }}
        - name: PLOEG_HARNESS_ENTRYPOINT
          value: {{ $hEntrypoint | quote }}
        {{- end }}
        {{- if $hWebFetch }}
        - name: PLOEG_HARNESS_WEB_FETCH
          value: "true"
        {{- end }}
        {{- if $hArgs }}
        - name: PLOEG_HARNESS_ARGS
          value: {{ toJson $hArgs | quote }}
        {{- end }}
        {{- if $hOutcomeFile }}
        - name: PLOEG_OUTCOME_FILE
          value: {{ $hOutcomeFile | quote }}
        {{- end }}
        {{- if $hTimeout }}
        - name: PLOEG_HARNESS_TIMEOUT
          value: {{ $hTimeout | quote }}
        {{- end }}
        {{- if $hIdleTimeout }}
        - name: PLOEG_HARNESS_IDLE_TIMEOUT
          value: {{ $hIdleTimeout | quote }}
        {{- end }}
        {{- if $toolchainEnv }}
        - name: PLOEG_TOOLCHAINS
          value: {{ toJson $toolchainEnv | replace "$(" "$$(" | quote }}
        {{- end }}
        {{- if $hVerify }}
        {{- /* $$ keeps Kubernetes from expanding $(VAR) inside a command line. */}}
        - name: PLOEG_VERIFY_COMMANDS
          value: {{ toJson $hVerify | replace "$(" "$$(" | quote }}
        {{- end }}
        {{- if $hVerifyTimeout }}
        - name: PLOEG_VERIFY_TIMEOUT
          value: {{ $hVerifyTimeout | quote }}
        {{- end }}
        {{- if $hTelemetry }}
        - name: PLOEG_TELEMETRY
          value: {{ toJson $hTelemetry | replace "$(" "$$(" | quote }}
        {{- end }}
        {{- if $ccPluginJson }}
        - name: PLOEG_CLAUDE_PLUGINS
          value: {{ toJson $ccPluginJson | replace "$(" "$$(" | quote }}
        {{- range $ccPluginSecrets }}
        - name: {{ .var }}
          valueFrom:
            secretKeyRef: {name: {{ .secret.name | quote }}, key: {{ .secret.key | quote }}}
        {{- end }}
        {{- end }}
        {{- if eq $hName "claude-code" }}
        {{- with $ccSettings.permissionMode }}
        - name: PLOEG_CLAUDE_PERMISSION_MODE
          value: {{ . | quote }}
        {{- end }}
        {{- with $ccSettings.permissions }}
        - name: PLOEG_CLAUDE_PERMISSIONS
          value: {{ toJson . | replace "$(" "$$(" | quote }}
        {{- end }}
        {{- end }}
        {{- if and (eq $hName "openhands-agent-server") $earlierReasoning }}
        - name: PLOEG_AGENT_SERVER_EARLIER_REASONING
          value: {{ $earlierReasoning | quote }}
        {{- end }}
        {{- if eq $hName "acp" }}
        {{- if $acpProfile }}
        - name: PLOEG_ACP_PROFILE
          value: {{ $acpProfile | quote }}
        {{- end }}
        {{- if $acpArgv }}
        - name: PLOEG_ACP_ARGV
          value: {{ toJson $acpArgv | quote }}
        {{- end }}
        {{- if $acpPerm }}
        - name: PLOEG_ACP_PERMISSION_MODE
          value: {{ $acpPerm | quote }}
        {{- end }}
        {{- if $acpPrompt }}
        - name: PLOEG_ACP_PROMPT_TIMEOUT
          value: {{ $acpPrompt | quote }}
        {{- end }}
        {{- if $acpIdle }}
        - name: PLOEG_ACP_IDLE_TIMEOUT
          value: {{ $acpIdle | quote }}
        {{- end }}
        {{- if $acpConfig }}
        - name: PLOEG_ACP_CONFIG_JSON
          value: {{ $acpConfig | quote }}
        {{- end }}
        {{- end }}
        {{- if eq $hName "claude-environment" }}
        - name: PLOEG_CLAUDE_ENVIRONMENT_ID
          value: {{ $ceEnvironment | quote }}
        {{- if $cePoll }}
        - name: PLOEG_CLAUDE_POLL_INTERVAL
          value: {{ $cePoll | quote }}
        {{- end }}
        {{- if $ceLoginVolume }}
        - name: PLOEG_CLAUDE_CONFIG_DIR
          value: /var/lib/ploeg/claude-login
        {{- else }}
        - name: CLAUDE_CODE_OAUTH_REFRESH_TOKEN
          valueFrom:
            secretKeyRef: {name: {{ $ceLoginSecret | quote }}, key: refreshToken}
        - name: CLAUDE_CODE_OAUTH_SCOPES
          valueFrom:
            secretKeyRef: {name: {{ $ceLoginSecret | quote }}, key: scopes}
        {{- end }}
        {{- end }}
        - name: LLM_MODEL
          value: {{ $role.model | default $team.model | quote }}
        {{- /* For a Role, the team's `budget` is the SHIFT POOL, not a per-run
             ceiling — rendering it here would hand one Run the whole pool if
             this fallback ever applied. A planned Run is always minted at the
             claim's authorization instead (ADR-0012); this value stands only
             for a plan-less team, and for a Role it degrades to its own cap.

             `perRunBudget` exists because `budget` alone meant two different
             things depending on whether a team had a plan: the Shift pool for
             bronze, and the per-run key ceiling for silver and copper, which
             have none. One word, two ceilings, and the HelmRelease comments
             drifted from the values in both directions. Set it to say the
             per-run number out loud; `budget` remains the fallback so no
             existing values file changes meaning. */}}
        - name: LITELLM_KEY_BUDGET
          value: {{ $role.cap | default $team.perRunBudget | default $team.budget | quote }}
        - name: LITELLM_KEY_DURATION
          value: {{ $root.Values.executor.litellm.keyDuration | quote }}
        - name: LLM_BASE_URL
          value: {{ ternary $gatewayUrls.model $root.Values.executor.litellm.baseUrl (eq $gateway "true") | quote }}
        {{- if not $gateway }}
        {{- with $isolation.llmKey }}
        - name: PLOEG_LLM_KEY_ISOLATION
          value: {{ . | quote }}
        {{- end }}
        {{- with $isolation.forgeToken }}
        - name: PLOEG_FORGE_TOKEN_ISOLATION
          value: {{ . | quote }}
        {{- end }}
        {{- with $isolation.offReason }}
        - name: PLOEG_CREDENTIAL_ISOLATION_OFF_REASON
          value: {{ . | quote }}
        {{- end }}
        {{- end }}
        {{- if $root.Values.executor.harnessOutputInLog }}
        - name: PLOEG_HARNESS_OUTPUT_IN_LOG
          value: "on"
        {{- end }}
        - name: PLOEG_LLM_CREDENTIAL_MODE
          value: {{ ternary "static-compatibility" "managed" (eq $root.Values.executor.workerAuth.mode "legacy") | quote }}
        {{- if $gateway }}
        {{- else if eq $root.Values.executor.workerAuth.mode "managed" }}
        - name: PLOEG_WORKER_BOOTSTRAP_TOKEN
          valueFrom:
            secretKeyRef:
              name: {{ $root.Values.executor.workerAuth.bootstrapSecret.name }}
              {{- if .pool }}
              key: {{ include "ploeg.poolBootstrapKey" .pool | quote }}
              {{- else }}
              key: {{ printf "%s--%s" $team.name ($role.name | default "default") | quote }}
              {{- end }}
        {{- else if $root.Values.executor.workerAuth.staticInferenceSecret }}
        - name: LLM_API_KEY
          valueFrom:
            secretKeyRef:
              name: {{ $root.Values.executor.workerAuth.staticInferenceSecret.name }}
              key: {{ $root.Values.executor.workerAuth.staticInferenceSecret.key }}
        {{- end }}
        {{- $forge := include "ploeg.forge" $root | fromJson }}
        {{- $multiForge := include "ploeg.multiForge" $root }}
        {{- $runtimeOnly := include "ploeg.runtimeForgesOnly" $root }}
        - name: PLOEG_TARGET_FORGE
          value: {{ $forge.kind | quote }}
        {{- /* ADR-0192: a worker of a multi-forge release holds no forge URL
             and no forge credential. Each claim carries the Run's forge and
             a credential ploegd minted for that Run alone. So does a worker
             of a release whose forges are all runtime connections. */}}
        {{- if not (or $multiForge $gateway $runtimeOnly) }}
        - name: FORGE_URL
          value: {{ $forge.url | quote }}
        {{- end }}
        {{- /* ADR-0013 tier 1: a READING Run gets a read-only forge credential,
             so the writer/reader split is enforced by the forge and not only
             by Ploeg's scheduling. The repos are private, so "no credential at
             all" cannot clone — a read-only token is the honest tier 1. A
             reader never falls back to the read-write builder token: a team
             with a reading Role and no readTokenSecret fails the render, and
             PLOEG_FORGE_TOKEN_ACCESS lets the worker refuse a reading claim
             when the pod was built some other way. */}}
        {{- $isReader := and (ne ($role.name | default "") "") (not $role.writes) }}
        {{- $readSecret := $forge.readTokenSecret }}
        {{- if and $isReader (not $multiForge) (not $runtimeOnly) (not (and $readSecret.name $readSecret.key)) }}
        {{- fail (printf "team %s: role %q reads but executor.%s.readTokenSecret is not set; a reading Role must not receive the read-write forge token (ADR-0013 tier 1). Set readTokenSecret.name and readTokenSecret.key to a read-only token" $team.name $role.name $forge.kind) }}
        {{- end }}
        {{- if $role.name }}
        - name: PLOEG_FORGE_TOKEN_ACCESS
          value: {{ ternary "read-only" "read-write" $isReader | quote }}
        {{- end }}
        {{- if not (or $multiForge $gateway $runtimeOnly) }}
        - name: AGENT_BUILDER_TOKEN
          valueFrom:
            secretKeyRef:
              {{- if $isReader }}
              name: {{ $readSecret.name }}
              key: {{ $readSecret.key }}
              {{- else }}
              name: {{ $forge.tokenSecret.name }}
              key: {{ $forge.tokenSecret.key }}
              {{- end }}
        {{- end }}
        # FALLBACK target only. The repository belongs to the work item,
        # resolved at ingest from its tracker scope and delivered on the claim
        # (R11, ADR-0001); these render only while a team still pins a repo,
        # and a team that declares none renders no repo env at all.
        {{- $repoOwner := $team.repoOwner | default $dt.owner }}
        {{- $repoName := $team.repoName | default $dt.name }}
        {{- $baseBranch := $team.baseBranch | default $dt.baseBranch }}
        {{- if $repoOwner }}
        - name: REPO_OWNER
          value: {{ $repoOwner | quote }}
        {{- end }}
        {{- if $repoName }}
        - name: REPO_NAME
          value: {{ $repoName | quote }}
        {{- end }}
        {{- if $baseBranch }}
        # Base branch for clone/branch/PR (VIK-589). Unset = the repo's
        # default branch on clone and the worker's historical "main".
        - name: PLOEG_BASE_BRANCH
          value: {{ $baseBranch | quote }}
        {{- end }}
        {{- if and $multiForge (eq ($team.targetSource | default "") "env") }}
        {{- fail (printf "team %s: targetSource env pins a worker to its env forge, and a worker of a release with more than one forge (%s) holds no forge URL and no forge credential of its own (ADR-0192). Unset targetSource, or serve one forge" $team.name (join ", " (include "ploeg.activeForges" $root | fromJsonArray))) }}
        {{- end }}
        {{- if and $runtimeOnly (eq ($team.targetSource | default "") "env") }}
        {{- fail (printf "team %s: targetSource env pins a worker to its env forge, and a worker of a release whose forges are all runtime connections holds no forge URL and no forge credential of its own (ADR-0193). Unset targetSource, or set a static forge url" $team.name) }}
        {{- end }}
        {{- if $team.targetSource }}
        # env = ignore the claim's target and use this team's pinned repo.
        # The per-team lever for rolling the decoupling forward or back.
        - name: PLOEG_TARGET_SOURCE
          value: {{ $team.targetSource | quote }}
        {{- end }}
        # Downward API: node+pod identity survives pod/job cleanup for
        # run forensics (VIK-597). Logged at worker start and embedded in
        # every checkpoint.
        - name: NODE_NAME
          valueFrom:
            fieldRef:
              fieldPath: spec.nodeName
        - name: POD_UID
          valueFrom:
            fieldRef:
              fieldPath: metadata.uid
        - name: WORK_DIR
          value: /mnt/ci-shared
        {{- if $separate }}
        - name: PLOEG_HARNESS_LAUNCHER
          value: /run/ploeg/launcher/launcher.json
        {{- with include "ploeg.goMemLimitEnv" (dict "goMemLimit" "" "resources" $root.Values.executor.workerContainerResources) | trim }}{{ . | nindent 8 }}{{- end }}
        {{- end }}
        {{- if $hDind }}
        - name: DOCKER_HOST
          value: tcp://localhost:2376
        - name: DOCKER_CERT_PATH
          value: /certs/client
        - name: DOCKER_TLS_VERIFY
          value: "1"
        {{- end }}
      volumeMounts:
        {{- if $separate }}
        - name: ci-shared
          mountPath: /mnt/ci-shared
        - name: harness-launcher
          mountPath: /run/ploeg/launcher
        - name: worker-tmp
          mountPath: /tmp
      securityContext: {{- include "ploeg.workerContainerSecurityContext" $root | nindent 8 }}
      resources: {{- toYaml $root.Values.executor.workerContainerResources | nindent 8 }}
        {{- else }}
        - name: worker-bin
          mountPath: /mnt/bin
          readOnly: true
        {{- if $hDind }}
        - name: docker-certs
          mountPath: /certs
          readOnly: true
        {{- end }}
        - name: ci-shared
          mountPath: /mnt/ci-shared
        {{- if and (eq $hName "claude-environment") $ceLoginVolume }}
        - name: claude-login
          mountPath: /var/lib/ploeg/claude-login
        {{- end }}
        {{- range $tc := $hToolchains }}
        - name: toolchain-{{ $tc.name }}
          mountPath: /opt/ploeg/toolchains/{{ $tc.name }}
          readOnly: true
        {{- end }}
      {{- /* Per-Role sizing, falling back to the executor-wide default. A
           Round that fans out three readers asks the scheduler for three
           whole writer-sized pods at once, which on a one-node worker pool
           simply does not fit — and the readers do not build anything, so
           they never needed a builder's CPU. Same field-by-field override
           shape as harness above. */}}
      {{- with $root.Values.executor.workerSecurityContext }}
      securityContext: {{- toYaml . | nindent 8 }}
      {{- end }}
      resources: {{- toYaml (default $root.Values.executor.workerResources $role.workerResources) | nindent 8 }}
        {{- end }}
  volumes:
    - name: worker-bin
      emptyDir: {}
    {{- if $separate }}
    - name: harness-launcher
      emptyDir:
        medium: Memory
        sizeLimit: 1Mi
    - name: worker-tmp
      emptyDir:
        sizeLimit: 1Gi
    {{- end }}
    {{- if $hDind }}
    - name: docker-certs
      emptyDir: {}
    - name: docker-storage
      emptyDir: {}
    {{- end }}
    # Disk-backed (not tmpfs): repo checkout + gate builds are large.
    # Same absolute path in worker AND dind so `docker run -v`
    # bind-mounts resolve on the daemon's filesystem.
    - name: ci-shared
      emptyDir:
        sizeLimit: 8Gi
    {{- if and (eq $hName "claude-environment") $ceLoginVolume }}
    - name: claude-login
      persistentVolumeClaim:
        claimName: {{ $ceLoginVolume | quote }}
    {{- end }}
    {{- range $tc := $hToolchains }}
    - name: toolchain-{{ $tc.name }}
      image:
        reference: {{ $tc.image }}
        pullPolicy: IfNotPresent
    {{- end }}
{{- end -}}

{{/*
ploeg.workerServiceAccountName is the identity the worker pods run as.

One helper so the object and the reference cannot disagree. They did: the
create guard used to be `not .Values.executor.serviceAccountName`, reading a
name as "an external account exists", so naming the chart's own default
suppressed the account the pods then referenced and every Job died at
admission with `serviceaccount "ploeg-worker" not found`. create and name are
separate questions and are now separate keys.
*/}}
{{- define "ploeg.workerServiceAccountName" -}}
{{- .Values.executor.serviceAccount.name | default (printf "%s-worker" (include "ploeg.fullname" .)) -}}
{{- end -}}

{{/*
ploeg.roleUsesDind resolves the dind flag for one (team, role) through the
role -> team -> global override chain. Context: (dict "root" $ "team" <team>
"role" <role>).

Extracted so the ScaledJob and the pod template cannot disagree. They did, and
it broke production: the hazard label was stamped only on the pod TEMPLATE,
but Kyverno autogens a Job rule for pod-security-baseline-enforce and a Job
selector matches the JOB's own labels — so every DinD team was denied at
admission while the PolicyException looked correct.
*/}}
{{- define "ploeg.roleUsesDind" -}}
{{- $gh := .root.Values.executor.harness | default dict }}
{{- $th := .team.harness | default dict }}
{{- $rh := (.role | default dict).harness | default dict }}
{{- $d := false }}
{{- if hasKey $rh "dind" }}{{- $d = $rh.dind }}{{- else if hasKey $th "dind" }}{{- $d = $th.dind }}{{- else if hasKey $gh "dind" }}{{- $d = $gh.dind }}{{- end }}
{{- if $d }}
{{- $acknowledged := false }}
{{- if hasKey $rh "acknowledgePrivilegedDind" }}{{- $acknowledged = $rh.acknowledgePrivilegedDind }}{{- else if hasKey $th "acknowledgePrivilegedDind" }}{{- $acknowledged = $th.acknowledgePrivilegedDind }}{{- else if hasKey $gh "acknowledgePrivilegedDind" }}{{- $acknowledged = $gh.acknowledgePrivilegedDind }}{{- end }}
{{- if not $acknowledged }}
{{- $who := .team.name }}{{- with (.role | default dict).name }}{{- $who = printf "%s/%s" $who . }}{{- end }}
{{- fail (printf "team %s: harness.dind is true without harness.acknowledgePrivilegedDind: true. With DinD the harness container receives the client certificates of a privileged Docker daemon (DOCKER_HOST, DOCKER_CERT_PATH, /certs), which is root on the node, and the chart turns both credential proxies off for it (PLOEG_CREDENTIAL_ISOLATION_OFF_REASON=dind) unless harness.credentialIsolation is proxy, so the harness also receives the real per-Run model key in LLM_API_KEY and, when it writes, the real forge token in AGENT_BUILDER_TOKEN. Set harness.acknowledgePrivilegedDind: true in the same block to accept this, or keep harness.dind: false (the default) for the strict profile" $who) }}
{{- end -}}
true
{{- end }}
{{- end -}}

{{- define "ploeg.goMemLimitEnv" -}}
{{- $set := toString (.goMemLimit | default "") -}}
{{- if and (ne $set "off") (not (hasKey (.env | default dict) "GOMEMLIMIT")) -}}
{{- if $set }}
- name: GOMEMLIMIT
  value: {{ $set | quote }}
{{- else -}}
{{- with ((.resources | default dict).limits | default dict).memory }}
- name: GOMEMLIMIT
  value: {{ include "ploeg.ninetyPercentMiB" . | quote }}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- define "ploeg.ninetyPercentMiB" -}}
{{- $quantity := toString . -}}
{{- $units := dict "" 1.0 "k" 1000.0 "M" 1000000.0 "G" 1000000000.0 "T" 1000000000000.0 "Ki" 1024.0 "Mi" 1048576.0 "Gi" 1073741824.0 "Ti" 1099511627776.0 -}}
{{- $number := regexFind "^[0-9]+(\\.[0-9]+)?" $quantity -}}
{{- $suffix := trimPrefix $number $quantity -}}
{{- if or (not $number) (not (hasKey $units $suffix)) -}}
{{- fail (printf "cannot derive GOMEMLIMIT from the memory limit %q: set the goMemLimit value next to it" $quantity) -}}
{{- end -}}
{{- printf "%dMiB" (int64 (floor (divf (mulf (float64 $number) (get $units $suffix) 0.9) 1048576.0))) -}}
{{- end -}}

{{/*
The dedicated namespace of the Kubernetes connection secret store
(ADR-0184). The release namespace holds the database URL, the gateway key
and the forge credentials, and RBAC cannot limit a Role to the Secrets
Ploeg created, so the chart refuses it and an empty value.
*/}}
{{- define "ploeg.secretStoreNamespace" -}}
{{- $namespace := .Values.secretStore.kubernetes.namespace | default "" | trim -}}
{{- if not $namespace -}}
{{- fail "secretStore.kubernetes.namespace is required when secretStore.type is kubernetes: name a dedicated namespace that holds nothing but Ploeg's connection Secrets" -}}
{{- end -}}
{{- if eq $namespace .Release.Namespace -}}
{{- fail (printf "secretStore.kubernetes.namespace must not be the release namespace %s: the Role it grants could read every Secret there, including the database URL and the forge credentials" .Release.Namespace) -}}
{{- end -}}
{{- $namespace -}}
{{- end -}}

{{/*
ploeg.runtimePools validates executor.runtimeTeams (ADR-0198 section 7) and
returns its pools as JSON [{tenant, harness, maxReplicaCount, isolation}]:
the generic worker pools that run runtime Teams' Runs, one per Tenant and
Harness. A pool runs only an isolation-qualified Harness with both
credential proxies on and no DinD; isolation is "proxy" today and
"gateway" once the credential gateway serves the pool.
*/}}
{{- define "ploeg.runtimePools" -}}
{{- $rt := .Values.executor.runtimeTeams | default dict }}
{{- $creation := ((.Values.config | default dict).teamCreation | default dict).enabled | default false }}
{{- if ne ($rt.enabled | default false) $creation }}
{{- fail "executor.runtimeTeams.enabled and config.teamCreation.enabled must agree: runtime Teams need both the pools that run them and the opt-in that lets a person create them (ADR-0198)" }}
{{- end }}
{{- $out := list }}
{{- if $rt.enabled }}
{{- $qualified := include "ploeg.isolationQualifiedHarnesses" . | fromJsonArray }}
{{- $seen := list }}
{{- range $p := ($rt.pools | default list) }}
{{- $id := printf "%s/%s" $p.tenant $p.harness }}
{{- if has $id $seen }}
{{- fail (printf "executor.runtimeTeams.pools: a second pool for tenant %s and harness %s" $p.tenant $p.harness) }}
{{- end }}
{{- $seen = append $seen $id }}
{{- if not (has $p.harness $qualified) }}
{{- fail (printf "executor.runtimeTeams.pools: harness %s is not qualified for credential isolation, so no runtime Team may run on it (ADR-0034, ADR-0198)" $p.harness) }}
{{- end }}
{{- $isolation := $p.isolation | default "proxy" }}
{{- if eq $isolation "gateway" }}
{{- fail "executor.runtimeTeams.pools: isolation gateway qualifies a pool only once the credential gateway outside the Run pod ships (ADR-0197); use proxy" }}
{{- end }}
{{- if ne $isolation "proxy" }}
{{- fail (printf "executor.runtimeTeams.pools: isolation is proxy, not %q" $isolation) }}
{{- end }}
{{- if or (not $.Values.executor.litellm.keyIsolation) (not $.Values.executor.forgeTokenIsolation) }}
{{- fail "executor.runtimeTeams.pools: a pool needs executor.litellm.keyIsolation and executor.forgeTokenIsolation on" }}
{{- end }}
{{- if (($.Values.executor.harness | default dict).dind) }}
{{- fail "executor.runtimeTeams.pools: a pool never runs DinD, and executor.harness.dind is on" }}
{{- end }}
{{- $out = append $out (dict "tenant" $p.tenant "harness" $p.harness "maxReplicaCount" ($p.maxReplicaCount | default 1 | int) "isolation" $isolation) }}
{{- end }}
{{- end }}
{{- toJson $out }}
{{- end -}}

{{- define "ploeg.poolBootstrapKey" -}}
{{- printf "pool--%s--%s" .tenant (replace "/" "-" .harness) -}}
{{- end -}}

{{- define "ploeg.poolTeam" -}}
{{- $harness := dict "name" .harness }}
{{- if hasPrefix "acp/" .harness }}
{{- $harness = dict "name" "acp" "acp" (dict "profile" (trimPrefix "acp/" .harness)) }}
{{- end }}
{{- dict "name" (printf "pool-%s-%s" .tenant (replace "/" "-" .harness)) "harness" $harness | toJson }}
{{- end -}}

{{/*
ploeg.requireRoutineGateway refuses routine-carried claude-environment Runs
(ADR-0197 section 7) unless the credential gateway is enabled: their sessions
run in the claude-runner, which may hold no credential. A Role with carrier
routine also needs PLOEG_CLAUDE_ROUTINES, as ploegd refuses it otherwise.
*/}}
{{- define "ploeg.requireRoutineGateway" -}}
{{- $routines := eq (toString (.Values.env.PLOEG_CLAUDE_ROUTINES | default "")) "true" }}
{{- $gateway := ((.Values.executor | default dict).credentialGateway | default dict).enabled }}
{{- if and $routines (not $gateway) }}
{{- fail "env.PLOEG_CLAUDE_ROUTINES needs executor.credentialGateway.enabled: a routine Run's session runs in the claude-runner, which may hold no forge credential or environment secret (ADR-0197)" }}
{{- end }}
{{- $root := . }}
{{- if and (.Values.executor | default dict).enabled (not $routines) }}
{{- range $team := .Values.executor.teams }}
{{- range $role := (include "ploeg.teamRoles" $team | fromJsonArray) }}
{{- $identity := include "ploeg.roleHarness" (dict "root" $root "team" $team "role" $role) | fromJson }}
{{- $ce := include "ploeg.claudeEnvironment" (dict "root" $root "team" $team "role" $role) | fromJson }}
{{- if and (eq $identity.name "claude-environment") (eq $ce.carrier "routine") }}
{{- fail (printf "team %s: harness.claudeEnvironment.carrier routine needs env.PLOEG_CLAUDE_ROUTINES: \"true\" and the credential gateway (ADR-0197)" $team.name) }}
{{- end }}
{{- end }}
{{- end }}
{{- end }}
{{- end -}}

{{/*
How much a counter ploegd reads from its database grew within a window. The
total survives a restart, but the series does not: the new pod starts one of
its own at the old total. increase() works per series, so it misses a failure
during the restart, counts one failure twice while two pods report it, and on
VictoriaMetrics counts the whole total as new after every restart.
*/}}
{{- define "ploeg.growth" -}}
max by ({{ .by }}) (max_over_time({{ .series }}[{{ .window }}])) - min by ({{ .by }}) (min_over_time({{ .series }}[{{ .window }}]))
{{- end -}}
