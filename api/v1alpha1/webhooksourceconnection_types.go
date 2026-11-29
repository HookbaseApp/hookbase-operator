package v1alpha1

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

// ProviderEventType is an event type in the provider's own naming: invoice.paid (Stripe),
// pull_request (GitHub), transaction.completed (Paddle), or "*" alone for every event. A named
// type so the validation lands on the array items in the generated CRD.
// +kubebuilder:validation:MaxLength=100
// +kubebuilder:validation:Pattern=`^(\*|[a-z0-9_]+(\.[a-z0-9_]+)*)$`
type ProviderEventType string

// GitHubConnectionTarget is where a GitHub connection registers its webhook: one repository
// (owner and repo), or every repository of an organization (org).
// +kubebuilder:validation:XValidation:rule="has(self.org) ? !has(self.owner) && !has(self.repo) : has(self.owner) && has(self.repo)",message="github takes owner and repo, or org"
type GitHubConnectionTarget struct {
	// Owner is the user or organization that owns the repository.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=39
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9-]+$`
	// +optional
	Owner string `json:"owner,omitempty"`

	// Repo is the repository's name.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=100
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9._-]+$`
	// +optional
	Repo string `json:"repo,omitempty"`

	// Org is an organization, for a webhook on all of its repositories.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=39
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9-]+$`
	// +optional
	Org string `json:"org,omitempty"`
}

// WebhookSourceConnectionSpec defines the desired state of a source's connection to its provider.
//
// The source, provider, events and GitHub target are fixed once the connection is made, so they
// cannot change after creation. Each rule compares with has() on both sides, since a field-level
// self == oldSelf rule doesn't run when an optional field is added or removed.
// +kubebuilder:validation:XValidation:rule="self.sourceRef == oldSelf.sourceRef",message="spec.sourceRef cannot change after creation"
// +kubebuilder:validation:XValidation:rule="self.provider == oldSelf.provider",message="spec.provider cannot change after creation"
// +kubebuilder:validation:XValidation:rule="has(self.events) == has(oldSelf.events) && (!has(self.events) || self.events == oldSelf.events)",message="spec.events cannot be added, changed or removed after creation"
// +kubebuilder:validation:XValidation:rule="has(self.github) == has(oldSelf.github) && (!has(self.github) || self.github == oldSelf.github)",message="spec.github cannot be added, changed or removed after creation"
// +kubebuilder:validation:XValidation:rule="self.provider == 'github' ? has(self.github) : !has(self.github)",message="spec.github is required for provider github, and only allowed for it"
type WebhookSourceConnectionSpec struct {
	// SourceRef names the WebhookSource in the same namespace to connect. Its provider must be
	// this provider. The connection uses the source's apiKeyRef, and is owned by the source, so
	// it is deleted with it.
	// +kubebuilder:validation:MinLength=1
	SourceRef string `json:"sourceRef"`

	// Provider is the provider to connect to.
	// +kubebuilder:validation:Enum=stripe;github;paddle
	Provider string `json:"provider"`

	// CredentialSecretRef references a K8s Secret key (default key "credential") holding a
	// least-privilege provider API key. Stripe: a restricted key (rk_live_ or rk_test_) with
	// Webhook Endpoints: Write and Events: Read. GitHub: a fine-grained personal access token
	// (github_pat_) limited to the repository or organization, with Webhooks: Read and write.
	// Paddle: an API key (pdl_live_apikey_ or pdl_sdbx_apikey_) with notification_setting.write
	// and notification.write. The key is sent to Hookbase on connect, and again whenever the
	// Secret changes; the operator never writes to the Secret.
	CredentialSecretRef SecretKeyRef `json:"credentialSecretRef"`

	// Events are the event types to subscribe the provider's webhook to. Omit for every event.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=300
	// +kubebuilder:validation:XValidation:rule="!self.exists(e, e == '*') || self.size() == 1",message="\"*\" means every event; give it alone"
	// +optional
	Events []ProviderEventType `json:"events,omitempty"`

	// GitHub is where the GitHub webhook goes. Required for provider github, and only allowed
	// for it.
	// +optional
	GitHub *GitHubConnectionTarget `json:"github,omitempty"`

	// ReconcileEnabled turns recovery of events the provider failed to deliver on or off. Unset
	// leaves the connection's current setting; a new connection has recovery on. Recovery runs
	// only on Pro and Business plans.
	// +optional
	ReconcileEnabled *bool `json:"reconcileEnabled,omitempty"`
}

// WebhookSourceConnectionStatus defines the observed state of a source's connection.
//
// The provider key itself is never stored here; CredentialHint identifies it.
type WebhookSourceConnectionStatus struct {
	// SourceID is the Hookbase ID of the source named by spec.sourceRef.
	// +optional
	SourceID string `json:"sourceId,omitempty"`

	// Status is the connection's state in Hookbase: pending (a connect is in progress), active,
	// error (the last recovery run failed) or credential_invalid (the provider refused the key).
	// +optional
	Status string `json:"status,omitempty"`

	// Environment comes from the key: live or test (Stripe), live (GitHub), live or sandbox
	// (Paddle).
	// +optional
	Environment string `json:"environment,omitempty"`

	// AccountLabel names the provider account: "Stripe (live mode)", the GitHub "owner/repo" or
	// organization, "Paddle (sandbox)".
	// +optional
	AccountLabel string `json:"accountLabel,omitempty"`

	// RemoteID is the provider's ID for the webhook Hookbase registered.
	// +optional
	RemoteID string `json:"remoteId,omitempty"`

	// CredentialHint is the stored key's prefix and last 4 characters, e.g. "rk_live_…a1b2".
	// +optional
	CredentialHint string `json:"credentialHint,omitempty"`

	// CredentialRefVersion is the resourceVersion of the credentialSecretRef Secret whose key
	// the connection holds, used to send the key again only when the Secret changes.
	// +optional
	CredentialRefVersion string `json:"credentialRefVersion,omitempty"`

	// ObservedGeneration is the last generation reconciled.
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// LastSyncTime is the last time the resource was synced.
	LastSyncTime *metav1.Time `json:"lastSyncTime,omitempty"`

	// Conditions represent the latest available observations.
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=wsconn
// +kubebuilder:printcolumn:name="Source",type=string,JSONPath=`.spec.sourceRef`
// +kubebuilder:printcolumn:name="Provider",type=string,JSONPath=`.spec.provider`
// +kubebuilder:printcolumn:name="Status",type=string,JSONPath=`.status.status`
// +kubebuilder:printcolumn:name="Account",type=string,JSONPath=`.status.accountLabel`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// WebhookSourceConnection is the Schema for the webhooksourceconnections API: a WebhookSource's
// connection to its provider (Stripe, GitHub or Paddle). Hookbase registers the provider's
// webhook with the given API key, takes its signing secret, and recovers events the provider
// failed to deliver.
type WebhookSourceConnection struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +required
	Spec   WebhookSourceConnectionSpec   `json:"spec"`
	Status WebhookSourceConnectionStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// WebhookSourceConnectionList contains a list of WebhookSourceConnection.
type WebhookSourceConnectionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []WebhookSourceConnection `json:"items"`
}

func init() {
	SchemeBuilder.Register(&WebhookSourceConnection{}, &WebhookSourceConnectionList{})
}
