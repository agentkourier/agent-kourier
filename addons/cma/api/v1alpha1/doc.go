// Package v1alpha1 defines the cma.agentkourier.dev/v1alpha1 resource of the Claude Managed Agents add-on:
// ClaudeManagedAgent, one Managed Agents agent that the add-on serves as an A2A agent of its own.
//
// The types carry kubebuilder markers from which `make cma-crds` generates the CustomResourceDefinition under
// charts/agent-kourier/files/addons/cma/crds. The broker never reads this resource, so its types live in the add-on's
// module and not in the root module's api/v1alpha1, which is the broker's contract. No deepcopy code is generated,
// because nothing here is handed to a client that needs runtime.Object.
//
// Default and Validate are the authority on what a ClaudeManagedAgent may say: callers run Default first, then
// Validate. Both look at one object only; the operator's allowlist and the cap on served agents are the add-on's. The
// CRD's schema copies Validate's rules, so that an apiserver refuses a bad object when it is written, and it refuses
// nothing that Validate accepts.
//
// +groupName=cma.agentkourier.dev
package v1alpha1

// The API's names: its group and version, the value of a resource's apiVersion, the kind, the resource (plural) name,
// and the name of the CustomResourceDefinition.
const (
	Group      = "cma.agentkourier.dev"
	Version    = "v1alpha1"
	APIVersion = Group + "/" + Version
	Kind       = "ClaudeManagedAgent"
	Resource   = "claudemanagedagents"
	CRDName    = Resource + "." + Group
)
