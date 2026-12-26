# Agent Kourier

`CLAUDE.md` is a symlink to this file; edit `AGENTS.md`.

Agent Kourier is a Go broker between Slack and A2A agents (kagent 1.0 or any A2A backend). It
turns Slack messages, including the alerts Alertmanager posts to Slack, into agent sessions and
renders the agent's output back into Slack threads. It has no Alertmanager webhook: alerts enter
only through `chat.triggers` (spec D39). `spec.md` is the source of truth (decisions in section 5,
architecture in section 6); the build plan is `tasks/plans/agent-courier-pilot.md`. `tasks/` (plans, todo,
lessons) and `spike/` are gitignored and live only in the maintainer's main checkout. A new worktree does
not have them; link them in from the main checkout (`ln -s <main checkout>/tasks tasks`).

## Layout

Directories appear when the work package that owns them lands; do not create empty ones.

```
cmd/agent-kourier/      entrypoint: the broker, the dry-run, init, try and ui subcommands, --version
api/v1alpha1/           resource types (Binding, AgentBackend, ChatConnection) and their validation
internal/config         the config sources' shared core: the file loader, Binding resolution (all or nothing, or one object at a time), reload and its report
internal/config/crsource   the custom resource source (AGENTKOURIER_CONFIG_SOURCE=crds): informers of the three kinds, the last good generation of each object
internal/config/k8ssecrets per-Secret informers behind the Secret resolver
internal/config/sourcetest conformance suite that the file source and the custom resource source both run
internal/session        session manager (turns, reply queue, controls, recovery)
internal/agent          A2A client: streaming, reconnect, typed outcomes, client pool
internal/dialect        agent-dialect adapters (kagent, generic a2a)
internal/identity       Binding token source and credentials for the agent pool
internal/secret         redacting Secret value type
internal/chat           chat-neutral model and chat.Platform; imports no session, config or store (chattest: conformance suite, fake platform, the Alertmanager trigger the tests share)
internal/chat/slack     Slack adapter (Block Kit, Socket Mode); the only code, with the broker, that may import Slack or slack-go
internal/chat/teams     Microsoft Teams adapter (http mode): Bot Framework token verifier, activities to the neutral model, conversation store, Entra token, Bot Connector posts and edits
internal/chat/lanes     the per-channel lanes in which the Slack and Teams adapters hold what they took on, and their bounds; it reports a shed, and what a shed means stays in each adapter (a leaf: imports nothing of the module)
internal/trigger        message intake: chat.triggers matched (spec 8.2), trigger threads and limits, bot mentions, Submit to the session manager, the dry run's Replay
internal/samples        the inputs built into agent-kourier try (embedded message cases and webhook bodies, and their index) and the message case format
internal/authoring      the local authoring page's editing and checking, with no HTTP: the objects of its config files and the line of a path in their YAML; the Session, which holds the set in memory with its revisions, checks it through try's engine (tryout) and gives the State the page draws, with each Binding's example events (the built-in samples) and the person's own event
internal/authoring/web  the page's server for agent-kourier ui: the handler of its private API over a Session, the guards (Host, Origin, the run's token, JSON bodies and their bound), the headers of every response, and the page's files, embedded; no logic about Bindings, and of this module it imports internal/authoring alone
internal/store          SQLite and Postgres persistence, leader fencing
internal/outbox         durable outbound posting (the versioned neutral message)
internal/queue          durable work queue worker
internal/retention      store retention loop: undelivered replies, stale tasks, expired sessions, old audit entries
internal/render         agent output to neutral messages
internal/feedback       useful / not-useful votes on investigations
internal/audit          audit log
internal/telemetry      Prometheus metrics and OpenTelemetry traces
internal/bindingcheck   per-Binding conditions and the prober that checks them
internal/broker         composition: Bindings, chat platform factory, lifecycle, health, leader election, shutdown order
internal/interact       interactions: pause intake, button presses, timeout sweep
internal/redact         shared secret redaction for display and audit text
internal/backoff        doubling retry wait shared by the retry loops (leaf package, imports nothing of the module)
internal/limitsdoc      test support that holds docs/reference/limits.md to the constants of the code
internal/testhooks      test-only hooks, compiled in under the testhooks build tag
internal/testutil       helpers only tests import: Eventually (poll until a condition holds), DiscardLogger; standard library only (a migrated SQLite store for a test: internal/store/sqlite/sqlitetest)
charts/agent-kourier    Helm chart
addons/cma              add-on: A2A server in front of a Claude Managed Agents agent, on the kit's runtime (separate module, released with the broker)
addons/ax               add-on: AX Task launcher and result wrapper, on the kit's A2A runtime (separate module)
addons/kit              the add-ons' shared Go module (each requires it through replace ../kit; released with them): limitsdoc (the guards of the add-ons' limits markers; the kit.* ones are guarded in the kit), telemetry (metrics, traces and the JSON log), store (connections, migrations, the lease and its fence; no SQLite driver), auth (the caller check), auth/oidc (its OIDC verifier, apart so that only AX links go-oidc), cluster (the leader election, a standby's forward to the leader, the leadership-lost exit), settings (the environment every add-on shares, and an add-on's own variables), runtime (Main and Run: an add-on's backend served over A2A with its optional hooks, the replay of a resent message, the check of a message before its turn, the turns' outcomes, the leader's takeover, the upkeep and the stop order), kittest (the cases every add-on runs under runtime.Run on each store; kittest/echo is its reference backend, whose marked sections docs/how-to/write-an-add-on.md includes; tests only). Add-on images build from addons/
examples/recipes        the recipes, and also a Go package of the root module that embeds each recipe's kourier/*.yaml (All, Lookup); being a Go package's tree, nothing under it, its READMEs included, lets CI skip a job (hack/ci/docs-only.sh); docs-agent/agent is a module of its own, outside the embed
docs/                   the documentation site (mkdocs; docs/brand is the brand kit and is not published)
test/{fakeslack,stubagent,e2e,fixtures,kindmanifests,chart,...}
test/crdcorpus          valid and invalid objects that the CRD schemas and the broker's Validate must treat alike (`make crd-corpus` sends them to a real API server)
hack/kind/              kind tier scripts (fast, full, ax, cma, sandbox)
hack/{docs,release,postgres,crdhashes}  doc generators, release scripts, Postgres test helpers, the CRD schema hashes
hack/{ci,github,security,clip}  CI tool installer and testhooks package selection, the add-on list's hold on the workflows and the chart (hack/ci/addonlist), PR label check, scan and workflow policy, the demo clip's recording
hack/review             the PR review agent (a Claude Managed Agent) as ant apply files; REVIEW.md says how it reviews
hack/addons.txt         the add-ons, one name per line, which hack/addons.sh reads for the Makefile, the release scripts and release.yml
hack/slack/             the live probe of a ChatConnection in Slack's HTTP mode, run against Slack itself before a release that touches the mode
```

## Make targets

Run `make` for help. Only Go and the tools pinned in `go.mod` (`tool` directive) are needed;
golangci-lint runs as `go tool golangci-lint`, never a global install.

- `make fmt lint test build tidy`: `test` runs `go test -race ./...`, then `go test -race -tags testhooks` over the `./internal/...` packages whose test build the tag changes (`hack/ci/testhooks-packages.sh`), then the scripts' own tests (`test-scripts`: the add-on list (`hack/addons.sh`, which reads `hack/addons.txt`), kind, security policy, release gate, PR labels, the Slack HTTP-mode probe, CI tool installer, testhooks package selection, test leg split, Actions cache upkeep, docs-only classification, the re-run of checks that got no runner); `go test ./...` also runs `hack/ci/addonlist`, which holds the workflows' add-on legs and the chart's add-on names to the list and runs release.yml's add-on steps (with fakes of cosign and gh) for a list of its own; `build` writes `bin/agent-kourier`.
- `make crds` regenerates the CustomResourceDefinitions in `charts/agent-kourier/files/crds/` from the markers in `api/v1alpha1` with
  `controller-gen` (pinned as a `tool` in `go.mod`, run as `go tool controller-gen`). Run it after changing an API type or marker and commit the
  result: `TestCommittedCRDsMatchGeneration` in `make test` fails when the committed files differ from what generation produces. The
  production binary does not link controller-tools. It then runs `hack/crdhashes`, which adds to each CRD file the annotation `agentkourier.dev/schema-sha256` (the SHA-256 of the file
  without that line) and writes the same hashes into `api/v1alpha1/crd_schema_hashes.go`: the broker compares them, in CR mode, with the
  annotation of each CRD in its cluster, and `TestSchemaHashesMatchTheCommittedCRDs` fails when the files and the constants drift
  (`TestCommittedCRDsMatchGeneration` compares the files without that line).
- `make crd-corpus` holds the CRD schemas to the broker's validation: it applies only the CRDs to a throwaway kind cluster
  (`hack/kind/crd-corpus.sh`; `CRD_CORPUS_KUBECONFIG` uses a local cluster you made instead) and `test/crdcorpus` sends each corpus entry to it
  as a server-side dry-run create. A new API field or validation rule gets a marker where the schema can copy it and an entry in
  `test/crdcorpus/testdata/invalid` with its `# schema: refuses` or `# schema: accepts` flag. The CI job `crd-corpus` runs it on the pinned node and on the chart's minimum Kubernetes (`CRD_CORPUS_NODE=min`, `NODE_IMAGE_MIN` in `hack/kind/lib.sh`). A bound in the
  schema is a cap in `Validate` too (`maxTriggers`, `maxExtract`, `maxHeaders`, `maxHeaderNameLen`), so lowering one can refuse a config that loads today.
  On the same cluster it then runs `test/chart`'s `TestLeaderLabelPolicyOnAnAPIServer` with `CHART_ADMISSION_KUBECONFIG` set to it (it needs helm): the
  chart's ValidatingAdmissionPolicy for the leader label, installed with its Role, must allow the broker's label on its own pod and deny the rest. Unset,
  that test skips; set by hand, it must name a cluster on this machine, where it makes and deletes a namespace and a cluster-wide policy and binding.
- `make e2e-fast-up` / `e2e-full-up` / `e2e-ax-up` bring up the kind tiers (`hack/kind/`); `e2e-fast-down`,
  `e2e-full-down`, `e2e-ax-down` and `e2e-down` (all) tear them down. `e2e-fast` / `e2e-full` / `e2e-ax` run the E2E tests in that tier
  as an in-cluster Job (`hack/kind/e2e-run.sh`). `make e2e-cma` brings up the CMA tier, a cluster of its own (`agent-kourier-cma`), or
  reuses it, and runs its scenario (`hack/kind/cma/run.sh`: one CMA add-on serving two teams' `ClaudeManagedAgent`s on a fake Managed
  Agents API, then the API types' validation table and corpus on the API server, then references to the `Agent`s and `Environment`s of
  Crossplane's provider-claude-managed-agents, whose v0.1.0 CRDs are copied in `hack/kind/cma/provider-crds`, with no provider); CI does not run it. `e2e-cma-down` deletes it, and
  `e2e-down` deletes it too.
- `E2E_CONFIG_SOURCE=crds make e2e-fast-up` (or `e2e-full-up`) runs the tier on custom resources: the CRDs first, then the same config as CRs and the
  release upgraded with `hack/kind/crds-values.yaml`, as the chart README says to move. The default, `files`, is the ConfigMap route, which each tier's values name (`config.source: files`) because the chart's own default is `crds`. The bring-up moves a tier
  between the two in place; `e2e-run.sh` reads the source from the Deployment, and the `CR_` tests skip on files. On custom resources the fast tier also serves the four webhook recipes of `examples/recipes` in their namespace (`hack/kind/webhook-values.yaml`), which the `WH_` tests drive through the fake vendors (`test/fakevendors`); they skip on files and with `E2E_TWO_APPS=1` or `E2E_TEAMS=1`. Run `make e2e-fast` on each source before
  a change to `internal/config`, the chart or `hack/kind`.
- `E2E_TWO_APPS=1` (with `E2E_CONFIG_SOURCE=crds`) adds a team's Slack app to the fast tier, which the `MC_` tests drive. `make e2e-fast` does not run them (their failover cases would take its Job near its time limit); `make e2e-two-apps` (`hack/kind/two-apps.sh`) runs them as a Job of their own (`E2E_RUN=^TestMC_`), then the steps that change the admission with Helm: the list, a namespace label selector (a label added and removed with no restart), every namespace, and `{}`.
- `E2E_TEAMS=1` (with `E2E_CONFIG_SOURCE=crds`, not with `E2E_TWO_APPS=1`) adds Microsoft Teams to the fast tier: the fake Teams service (`test/faketeams`, `hack/kind/fast/teams/faketeams.yaml`) with a certificate made at bring-up, the broker on the test hooks `AGENTKOURIER_TEAMS_URL` and `AGENTKOURIER_TEAMS_CA` (`hack/kind/teams-values.yaml`, which also turns the chat listener on and admits `teams-e2e`), and a team's two Teams connections in http mode, one with Graph notifications and one that polls (`hack/kind/fast/teams/teams.yaml`). A Teams connection of the test image calls the fake's host alone; the production image has neither hook (`make image-check`). `make e2e-fast` does not run the `TEAMS_` tests; `make e2e-teams` runs them as a Job of their own (`E2E_RUN=^TestTEAMS_`), and their failover case runs on `E2E_STORE=postgres E2E_REPLICAS=2`. Socket mode is not on the tier.
- `make e2e-crs-scenarios` runs what the Job cannot, because its image has no kubectl or Helm (`hack/kind/crs-scenarios.sh`; the fast tier up on
  `E2E_CONFIG_SOURCE=crds`): what each client does with an unknown field, what `kubectl get` shows, a
  Binding stored before a tightening of the schema, and `kubectl wait`. `make e2e-crs-migration` (`hack/kind/crs-migration.sh`) moves a release between the ConfigMap
  and the custom resources and back with Helm while a session is in flight, on a fresh Postgres tier with two replicas, and puts the tier back on the ConfigMap route after (the CRDs stay under the release, so a second run needs a fresh tier).
- AX fixtures use the separate `addons/ax` module and unmodified pinned AX/Substrate APIs; see
  `hack/kind/ax/README.md` for the deterministic runner, Gateway and TLS fixture, and release compatibility gate.
- `make image` builds `agent-kourier:dev`, the production image, from the `Dockerfile` (pinned Go and distroless
  images, in `hack/kind/lib.sh`); `make image-testhooks` builds `agent-kourier-e2e/agent-kourier-testhooks:dev`, the
  labelled test image the kind tiers run and nothing pushes; `make image-check` proves the production
  binary lacks the test hooks. All three need Docker.
- `make docs-ref` regenerates `docs/reference/` from the API types and the chart values; `make docs-build` builds the site (strict) and runs `docs-check`.
- `make docs-site` builds the versioned site that production serves into `bin/versioned-site` (`hack/docs/sitebuild`): this tree as
  `dev/`, and every final tag of the release lines in `hack/docs/versions.yaml` (newest first) as `X.Y.Z/`, each in a
  temporary worktree with that tag's own pinned requirements, the newest as `latest`. It writes `versions.json` (Material's
  version selector), `_redirects` (the root and the old unversioned paths to `/latest/`, each line's `/X.Y/` to its newest
  tag) and `_headers` at the root. It needs the tags.
- `make docs-check` fails on a misspelt product name (`hack/docs/namecheck` reads `mkdocs.yml`, the theme
  overrides, `docs/` except `brand` and `spikes` (of an SVG, the text and not the markup), and the files that pages of `docs/` include with `--8<--`, found under the
  snippets `base_path` in `mkdocs.yml`; an include it cannot find fails too, and `kourier/` as a path segment is not a misspelling) and, in the public sources (`README.md`, the chart
  README, all of `charts/agent-kourier/values.yaml`, the generated CRDs under `charts/agent-kourier/files/crds`, every text file under `docs/` except `brand` and `spikes`, the theme
  overrides, every `README.md` and YAML file under `examples/recipes`, every text file under `examples/helm`, and every `README.md` under `addons/`, the kit's and
  nested modules' included), on internal plan, decision and risk IDs and `tasks/` paths, removed field and page names, API fields the types do
  not have yet (a field stops being flagged once `api/v1alpha1` has it), a release version other than `charts/agent-kourier/Chart.yaml`'s, wording that says there is no release,
  a `helm` install of `./charts/agent-kourier` (the release gate refuses a tag that is not the chart's version, so a
  release starts with a pull request that bumps both), owner or workspace identifiers (from the private
  pattern in `CONTENTCHECK_WORKSPACE`, which CI sets from a secret; unset, that rule does not run and the check says so), and relative links or
  anchors in the two READMEs, the recipe READMEs and the add-on READMEs that do not resolve (`hack/docs/contentcheck`; a deliberate exception goes in its `allowlist.txt`
  with a reason, and a stale entry fails too).
- `make release-image VERSION=vX.Y.Z` builds the release images (Agent Kourier and the recipes' prompt and echo agents) and the chart locally; see `RELEASING.md`.
- Add tools with `go get -tool <module>/cmd/<tool>@<version>`.

## Work-package workflow

1. The orchestrator dispatches a WP to `agent-kourier-implementer` on branch `wp/<id>-<slug>` in
   its own worktree when it runs beside other WPs or is big enough to repay the implementer's
   start-up reading. A small WP the orchestrator may implement itself, on the same kind of branch
   and worktree; steps 2 to 4 apply unchanged.
2. Implementer works test-first, runs `make fmt lint` and the tests of the packages it touched
   (plus `make e2e-fast` when the WP says so), commits, and reports. CI runs the full suite.
3. `agent-kourier-reviewer` gates the diff. Fixes go back to the same implementer, at most two rounds.
4. The orchestrator squash-merges approved branches onto `main`.

No line cap (owner, 2026-10-01): one concern per WP is the only size rule. Split only when
a WP mixes concerns. At most four agents (implementers and reviewers together) run at once.

## Go conventions

- Standard library `testing`, table-driven where it fits; e2e tests use the `e2e` build tag.
- Accept interfaces, return structs. Wrap errors with `%w` and context.
- `context.Context` is the first parameter of anything that does I/O.
- No global mutable state (the ldflags-set `version` is the sole exception). No `panic`
  outside `main` and test helpers. Exported identifiers have doc comments.
- No new module dependency unless the WP names it.
- Nothing but the Slack adapter, the broker and cmd (and tests) imports `internal/chat/slack` or slack-go: depguard denies it to every other package, new ones included.
- Never log, print, or commit tokens or Secret contents; test tokens are fake constants.

## Documentation

- Every statement of behaviour in `README.md`, `docs/` (except `docs/brand` and `docs/spikes`), the chart README
  and Helm values comments is checked against the code, the chart or the manifests when it is written or changed.
  A sentence copied from another doc, from `spec.md` or from an agent's summary is not a check: open the code path
  and read it.
- Words carry behaviour: say what the code does (denies, drops, queues, retries, cancels), not a near synonym.
  "Refuses" and "denies" are different outcomes.
- Say where a claim came from when it cannot be read in this repository (an upstream project's behaviour, a
  date, a version); mark it in the PR or commit body as unverified rather than stating it as fact.
- A reviewer, human or agent, verifies against the code and names the file and line; agreement between docs is
  not evidence.
- A change that adds or moves a limit (a bound, a cap, a default timeout, a version) updates `docs/reference/limits.md` in the same change:
  the value, what happens past it, and whether a setting changes it. A value that is a constant or a default of the code is written in a code
  span followed at once by a marker (copy a row of the page), and a test in the package that holds it calls `limitsdoc.Count`, `Bytes`,
  `Duration` or `Text` with the marker's ID, so that the constant cannot change without the page; `internal/limitsdoc` fails a marker that no
  test calls, and a guard given a literal. The guard passes the value that production runs with: the constant production reads, or the
  default read where the constructor fills it in (not a parallel default of the test's own, and not a number typed again). A default that the
  binary fills in from its environment is read from the binary (`cmd/agent-kourier`). A chart value is read from the chart's files
  (`internal/limitsdoc`). Check a new guard by changing the production value and seeing the test fail. A test file with a build tag is not
  counted as a guard.
- No work-package, decision or risk IDs, `tasks/` paths, personal or workspace identifiers in public pages.
- Run `make docs-ref docs-check docs-build` before pushing a docs change. Pushing to `main` deploys the site.

## Commits

Conventional Commits (`feat(session): ...`, `test(e2e): ...`). Never add `Co-Authored-By`
or any AI attribution trailer to commits or PR descriptions.
