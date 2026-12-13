# The provider's CRDs

The `Agent` and `Environment` CustomResourceDefinitions of
[provider-claude-managed-agents](https://github.com/agentkourier/provider-claude-managed-agents), the Crossplane provider
whose objects a `ClaudeManagedAgent` may reference (`spec.agentRef`, `spec.environmentRef`). The CMA tier
(`hack/kind/cma/run.sh`) installs them, without the provider: it writes the objects, their external names and their
`Ready` conditions itself.

They are copies, not edited here:

- Release: [v0.1.0](https://github.com/agentkourier/provider-claude-managed-agents/releases/tag/v0.1.0), commit
  `03bb55aa56aece694c0f88fb54ef9f62b783da3f`. The release has no files attached, so they come from the repository at
  that tag, directory `package/crds`.
- License: Apache-2.0, as the provider's `LICENSE` at that tag says. This repository's [LICENSE](../../../../LICENSE) is
  the same license.

| File | Git blob |
|---|---|
| `managedagents.anthropic.m.agentkourier.dev_agents.yaml` | `93e67f47c1288ece5eb3935d9ffecfc9f68e605b` |
| `managedagents.anthropic.m.agentkourier.dev_environments.yaml` | `60eec89ea91d07b0b1184e57d37d3ac65003a849` |

`git hash-object hack/kind/cma/provider-crds/*.yaml` prints the same two when the copies are the originals. To move to
another release, copy both files from its tag and update this page.
