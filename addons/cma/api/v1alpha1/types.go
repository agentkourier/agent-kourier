package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ClaudeManagedAgent declares one Claude Managed Agents agent for the CMA add-on to serve as an A2A agent of its own,
// at /a2a/agents/<namespace>/<name>, to the callers whose token digests it lists. The add-on serves it only when the
// operator's allowlist lets its namespace use every ID it names, and writes the outcome to its status.
//
// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Accepted",type=string,JSONPath=`.status.conditions[?(@.type=="Accepted")].status`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="URL",type=string,JSONPath=`.status.url`
type ClaudeManagedAgent struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitzero"`

	Spec ClaudeManagedAgentSpec `json:"spec"`
	// Status is the observed state of the agent, written by the add-on through the status subresource.
	// +optional
	Status ClaudeManagedAgentStatus `json:"status,omitzero"`
}

// ClaudeManagedAgentList is a list of ClaudeManagedAgent.
//
// +kubebuilder:object:root=true
type ClaudeManagedAgentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`

	Items []ClaudeManagedAgent `json:"items"`
}

// ClaudeManagedAgentSpec is the desired state of a ClaudeManagedAgent: the Managed Agents IDs each new session of the
// agent is created with, and who may call it.
type ClaudeManagedAgentSpec struct {
	// AgentID is the Managed Agents agent that each new session runs: agent_ and then letters and digits, at most 128
	// characters.
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:Pattern=`^agent_[A-Za-z0-9]+$`
	AgentID string `json:"agentId"`
	// EnvironmentID is the Managed Agents environment that each new session runs in: env_ and then letters and digits,
	// at most 128 characters.
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:Pattern=`^env_[A-Za-z0-9]+$`
	EnvironmentID string `json:"environmentId"`
	// VaultIDs are the vaults that each new session is created with, in order: each vlt_ and then letters and digits,
	// at most 128 characters, at most 16 of them, with no repeat. A session keeps the vaults it was created with. The
	// list is atomic, since its order matters: a writer replaces it whole.
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MaxLength=128
	// +kubebuilder:validation:items:Pattern=`^vlt_[A-Za-z0-9]+$`
	// +kubebuilder:validation:XValidation:rule="self.all(v, self.exists_one(w, w == v))",message="must not repeat a vault ID"
	// +listType=atomic
	// +optional
	VaultIDs []string `json:"vaultIds,omitempty"`
	// CallerTokenDigests are the SHA-256 digests of the tokens that may call the agent, each sha256: and then 64
	// lower-case hex digits: 1 to 4 of them, with no repeat. A digest can be read by anyone who can read this object,
	// so each token must be random and long (at least 32 random bytes): a short or guessable one can be found from its
	// digest.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=4
	// +kubebuilder:validation:items:Pattern=`^sha256:[0-9a-f]{64}$`
	// +listType=set
	CallerTokenDigests []string `json:"callerTokenDigests"`
}

// ClaudeManagedAgentStatus is the observed state of a ClaudeManagedAgent.
type ClaudeManagedAgentStatus struct {
	// URL is the agent's A2A URL, for the url of an a2a AgentBackend, set once the agent is accepted.
	// +optional
	URL string `json:"url,omitempty"`
	// Conditions are the agent's states, one per type: Accepted and Ready. The observedGeneration of a condition is the
	// generation of the object it describes.
	// +kubebuilder:validation:MaxItems=16
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// Default fills the fields left empty. A ClaudeManagedAgent has none to fill; the method keeps the shape that the
// root module's kinds have, Default and then Validate.
func (a *ClaudeManagedAgent) Default() {}
