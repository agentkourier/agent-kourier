{{/*
What is the Claude Managed Agents add-on's own (addons.cma): the ClaudeManagedAgent resources it serves with managedAgents, and the
allowlist and limits they are served under; the single agent (deprecated), its environment and the vaults its sessions carry; and its
Anthropic API key. Everything else it renders is the add-ons' common templates, in templates/addons/_addon.tpl, which says what each
define here is for, and the objects of managed agents in this directory (configmap.yaml, rbac.yaml, crds.yaml).
*/}}

{{- define "agentkourier.addon.cma.spec" -}}
description: |-
  The Claude Managed Agents add-on: an A2A server in front of CMA agents, which Agent Kourier reaches through the Service of the same name.
egress:
  key: anthropic
  comment: The Anthropic API, over TLS.
  name: the Anthropic rule
{{- end -}}

{{/* True (non-empty) when the add-on serves ClaudeManagedAgents (addons.cma.managedAgents.enabled). The block may be absent: a release
     upgraded with --reuse-values from a chart before it hands the chart no such key, and that reads as off. */}}
{{- define "agentkourier.addon.cma.managed" -}}
{{- if ((.ctx.Values.addons.cma).managedAgents).enabled -}}true{{- end -}}
{{- end -}}

{{/* True (non-empty) when the add-on serves the single agent (addons.cma.agentId), which is deprecated. Without managed agents it is
     required, which agentkourier.addon.cma.validate checks. */}}
{{- define "agentkourier.addon.cma.legacy" -}}
{{- if or .ctx.Values.addons.cma.agentId .ctx.Values.addons.cma.environmentId -}}true{{- end -}}
{{- end -}}

{{/* The add-on calls the Kubernetes API with managed agents alone: it watches ClaudeManagedAgents and writes their status. */}}
{{- define "agentkourier.addon.cma.kubernetesAPI" -}}
{{- include "agentkourier.addon.cma.managed" . -}}
{{- end -}}

{{/* The add-on takes callers' tokens from auth.tokenSecret for the single agent alone: a ClaudeManagedAgent's callers are the digests
     in its spec. Without managed agents the single agent is required, so the Secret is too. */}}
{{- define "agentkourier.addon.cma.callerTokens" -}}
{{- if or (not (include "agentkourier.addon.cma.managed" .)) (include "agentkourier.addon.cma.legacy" .) -}}true{{- end -}}
{{- end -}}

{{/* The file of the allowlist (CMA_ALLOWLIST_FILE), in the directory the ConfigMap <fullname>-cma-allowlist is mounted at. */}}
{{- define "agentkourier.addon.cma.allowlistDir" -}}/etc/agent-kourier-cma/allowlist{{- end -}}
{{- define "agentkourier.addon.cma.allowlistKey" -}}allowlist.json{{- end -}}

{{- define "agentkourier.addon.cma.allowlistName" -}}
{{- printf "%s-allowlist" (include "agentkourier.addon.fullname" .) -}}
{{- end -}}

{{- define "agentkourier.addon.cma.validate" -}}
{{- $cma := .ctx.Values.addons.cma -}}
{{- if include "agentkourier.addon.cma.managed" . -}}
{{- if and (include "agentkourier.addon.cma.legacy" .) (not (and $cma.agentId $cma.environmentId)) -}}
{{- fail "addons.cma.agentId and addons.cma.environmentId name the single agent together: set both to serve it beside the managed agents, or neither" -}}
{{- end -}}
{{- if not $cma.managedAgents.allowlist -}}
{{- fail "addons.cma.managedAgents.enabled needs addons.cma.managedAgents.allowlist: the namespaces whose ClaudeManagedAgents the add-on may serve, each with the CMA agent, environment and vault IDs they may name. With none, it would serve no ClaudeManagedAgent" -}}
{{- end -}}
{{- /* The add-on refuses an environmentRefs entry in the entry's own namespace, which the values schema cannot state. */ -}}
{{- range $ns, $entry := $cma.managedAgents.allowlist -}}
{{- range $i, $ref := ($entry | default dict).environmentRefs -}}
{{- if eq (toString $ref.namespace) $ns -}}
{{- fail (printf "addons.cma.managedAgents.allowlist.%s.environmentRefs entry %d names %s, the entry's own namespace: a namespace writes the external names of its own Environments, so the add-on refuses to grant one by name. Remove the entry, and set ownEnvironmentRefs: true to let the namespace reference its own Environments" $ns (add1 $i) $ns) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if not (include "agentkourier.addon.cma.legacy" .) -}}
{{- if $cma.auth.tokenSecret.name -}}
{{- fail "addons.cma.auth.tokenSecret is for the single agent (addons.cma.agentId), and managed agents serve none here: a ClaudeManagedAgent's callers are the token digests in its spec, so the add-on would never read the Secret. Remove addons.cma.auth.tokenSecret.name, or set the single agent" -}}
{{- end -}}
{{- if $cma.vaultIds -}}
{{- fail "addons.cma.vaultIds is for the single agent (addons.cma.agentId), and managed agents serve none here: a ClaudeManagedAgent names its own vaults in its spec.vaultIds. Remove addons.cma.vaultIds, or set the single agent" -}}
{{- end -}}
{{- end -}}
{{- else -}}
{{- if not $cma.agentId -}}
{{- fail "addons.cma.enabled needs addons.cma.agentId: the ID of the CMA agent the add-on serves (CMA_AGENT_ID), or addons.cma.managedAgents.enabled to serve ClaudeManagedAgents instead" -}}
{{- end -}}
{{- if not $cma.environmentId -}}
{{- fail "addons.cma.enabled needs addons.cma.environmentId: the ID of the CMA environment its sessions run in (CMA_ENVIRONMENT_ID)" -}}
{{- end -}}
{{- end -}}
{{- if not (and $cma.anthropicApiKeySecret.name $cma.anthropicApiKeySecret.key) -}}
{{- fail "addons.cma.enabled needs addons.cma.anthropicApiKeySecret.name and addons.cma.anthropicApiKeySecret.key: the Secret, in the release namespace, that holds the Anthropic API key" -}}
{{- end -}}
{{- end -}}

{{- define "agentkourier.addon.cma.env" -}}
{{- $cma := .ctx.Values.addons.cma -}}
{{- if include "agentkourier.addon.cma.legacy" . -}}
- {name: CMA_AGENT_ID, value: {{ $cma.agentId | quote }}}
- {name: CMA_ENVIRONMENT_ID, value: {{ $cma.environmentId | quote }}}
{{ end -}}
- name: ANTHROPIC_API_KEY
  valueFrom: {secretKeyRef: {name: {{ $cma.anthropicApiKeySecret.name | quote }}, key: {{ $cma.anthropicApiKeySecret.key | quote }}}}
{{- end -}}

{{- define "agentkourier.addon.cma.settingsEnv" -}}
{{- $cma := .ctx.Values.addons.cma -}}
{{- $env := list -}}
{{- with $cma.toolResultTimeout -}}
{{- $env = append $env (printf "- {name: TOOL_RESULT_TIMEOUT, value: %s}" (quote .)) -}}
{{- end -}}
{{- with $cma.vaultIds -}}
{{- $env = append $env (printf "- {name: CMA_VAULT_IDS, value: %s}" (join "," . | quote)) -}}
{{- end -}}
{{- if include "agentkourier.addon.cma.managed" . -}}
{{- $env = append $env (printf "- {name: CMA_ALLOWLIST_FILE, value: %s}" (printf "%s/%s" (include "agentkourier.addon.cma.allowlistDir" .) (include "agentkourier.addon.cma.allowlistKey" .) | quote)) -}}
{{- with $cma.managedAgents.maxAgents -}}
{{- $env = append $env (printf "- {name: CMA_MAX_AGENTS, value: %s}" (quote .)) -}}
{{- end -}}
{{- with $cma.managedAgents.maxRunningTurnsPerAgent -}}
{{- $env = append $env (printf "- {name: CMA_MAX_RUNNING_TURNS_PER_AGENT, value: %s}" (quote .)) -}}
{{- end -}}
{{- end -}}
{{- join "\n" $env -}}
{{- end -}}
