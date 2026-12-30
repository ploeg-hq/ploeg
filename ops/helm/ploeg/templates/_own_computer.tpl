{{/*
ploeg.ownComputerPods are the Run pods a person may run on their own computer
(ADR-0232), as a JSON array of {team, role, harness, pod}: for every writing
Role of the Teams in executor.ownComputer.teams, the pod template each of its
Harnesses gets on the cluster. ploegd hands out exactly these, so a Run there
has no more than a Run here.
*/}}
{{- define "ploeg.ownComputerPods" -}}
{{- $root := . -}}
{{- $names := ((.Values.executor.ownComputer | default dict).teams | default list) -}}
{{- $out := list -}}
{{- if $names -}}
{{- if not (include "ploeg.credentialGatewayEnabled" .) -}}
{{- fail "executor.ownComputer.teams needs executor.credentialGateway.enabled: without the gateway a Run pod holds Ploeg's own credentials, and such a pod never leaves the cluster (ADR-0232)" -}}
{{- end -}}
{{- if not .Values.executor.ownComputer.ingressFrom -}}
{{- fail "executor.ownComputer.teams needs executor.ownComputer.ingressFrom: the pods that relay a person's computer to the credential gateway, as NetworkPolicy peers with a namespaceSelector (ADR-0232)" -}}
{{- end -}}
{{- $known := list -}}
{{- range .Values.executor.teams }}{{- $known = append $known .name }}{{- end -}}
{{- range $name := $names -}}
{{- if and (ne $name "*") (not (has $name $known)) -}}
{{- fail (printf "executor.ownComputer.teams names team %s, which executor.teams does not have" $name) -}}
{{- end -}}
{{- end -}}
{{- range $team := .Values.executor.teams -}}
{{- if or (has "*" $names) (has $team.name $names) -}}
{{- range $planRole := (include "ploeg.teamRoles" $team | fromJsonArray) -}}
{{- if $planRole.writes -}}
{{- range $w := (include "ploeg.workerWorkloads" (dict "root" $root "team" $team "role" $planRole) | fromJsonArray) -}}
{{- $pod := include "ploeg.runPodTemplate" (dict "root" $root "team" $team "role" $w.role) | fromYaml -}}
{{- $out = append $out (dict "team" $team.name "role" $planRole.name "harness" $w.key "pod" $pod) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if not $out -}}
{{- fail "executor.ownComputer.teams names no Team whose plan has a Role that writes; only such a Role runs on a person's own computer (ADR-0232)" -}}
{{- end -}}
{{- end -}}
{{- $out | toJson -}}
{{- end -}}
