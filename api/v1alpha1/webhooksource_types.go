package v1alpha1

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

// IngestMethod is an HTTP method a source's ingest endpoint can accept. A named type so the enum
// lands on the array items in the generated CRD rather than on the array itself.
// +kubebuilder:validation:Enum=GET;POST;PUT;PATCH;DELETE;HEAD
type IngestMethod string

// WebhookSourceSpec defines the desired state of a webhook source.
//
// Field names follow the Hookbase API's source schema (POST/PATCH /api/sources), which rejects
// unknown keys with a 400.
// +kubebuilder:validation:XValidation:rule="(has(self.catalogProvider) ? self.catalogProvider : \"\") == (has(oldSelf.catalogProvider) ? oldSelf.catalogProvider : \"\")",message="spec.catalogProvider cannot be added, changed or removed after creation"
// +kubebuilder:validation:XValidation:rule="has(self.verificationMethod) && self.verificationMethod == 'header' ? has(self.verificationHeader) : !has(self.verificationHeader)",message="spec.verificationHeader is required for verificationMethod header, and only allowed for it"
type WebhookSourceSpec struct {
	// Name of the source in Hookbase.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=100
	Name string `json:"name"`

	// Slug is the URL-friendly identifier that forms the ingest URL. Immutable after creation.
	// When omitted it is derived from name (lowercased, runs of other characters collapsed to "-").
	// +kubebuilder:validation:MaxLength=50
	// +kubebuilder:validation:Pattern=`^[a-z0-9-]+$`
	// +optional
	Slug string `json:"slug,omitempty"`

	// Provider is the webhook provider (generic, github, stripe, whatsapp, ...). It is an open
	// string: the Hookbase API validates it and reports an unknown provider as a 400, surfaced on
	// the Ready condition. Changes are sent to the API on update.
	// +kubebuilder:default=generic
	// +optional
	Provider string `json:"provider,omitempty"`

	// Description of the source.
	// +optional
	Description string `json:"description,omitempty"`

	// CatalogProvider is the provider-catalog entry the source is made from (an id from
	// GET /api/catalog/providers), for a vendor that Hookbase verifies as a custom HMAC source.
	// Recording it stops the vendor's shared IP ranges from counting as a verified sender for
	// bridge destinations. It is sent on create only and cannot change afterwards.
	// +kubebuilder:validation:MaxLength=100
	// +optional
	CatalogProvider string `json:"catalogProvider,omitempty"`

	// SigningSecretRef references a K8s Secret key (default key "signingSecret") holding the
	// signing secret. Its value is sent to the API on create, and again on update whenever the
	// Secret changes. The operator never writes to a referenced Secret. If not set, and the
	// provider has Hookbase generate a secret, the generated secret is stored in the
	// operator-owned Secret "<name>-signing-secret" under key "signingSecret".
	// +optional
	SigningSecretRef *SecretKeyRef `json:"signingSecretRef,omitempty"`

	// VerifyTokenRef references a K8s Secret key (default key "verifyToken") holding the Meta
	// verify token (whatsapp only; the API rejects it for any other provider). If not set for a
	// whatsapp source, the API-generated token is stored in the operator-owned Secret
	// "<name>-signing-secret" under key "verifyToken".
	// +optional
	VerifyTokenRef *SecretKeyRef `json:"verifyTokenRef,omitempty"`

	// RejectInvalidSignatures rejects events whose signature fails verification.
	// +optional
	RejectInvalidSignatures *bool `json:"rejectInvalidSignatures,omitempty"`

	// VerifySignature is the old name for rejectInvalidSignatures.
	// Deprecated: use rejectInvalidSignatures. Honoured only when rejectInvalidSignatures is unset.
	// +optional
	VerifySignature *bool `json:"verifySignature,omitempty"`

	// VerificationMethod is how ingest checks the source's requests: "signature" (the provider's
	// signature scheme, the API's default) or a static credential the sender puts in a header:
	// "bearer" (Authorization: Bearer <credential>), "basic" (Authorization: Basic, the credential
	// being "username:password" or its base64) or "header" (the header verificationHeader names
	// carries the credential). With bearer, basic or header, the signing secret is that credential:
	// the value of signingSecretRef, or, without one, a credential Hookbase generates and the
	// operator stores like a generated signing secret. rejectInvalidSignatures then defaults to
	// true. Sent only when set; unset leaves the source's current method. Changing it on an existing
	// source needs the new credential in the same update (except between bearer and header, which
	// share a token), so the operator sends signingSecretRef again when the method changes; without
	// signingSecretRef Hookbase refuses such a change. Providers verified with a key they publish
	// (wise, aws-sns) can't use bearer, basic or header.
	// +kubebuilder:validation:Enum=signature;bearer;basic;header
	// +optional
	VerificationMethod string `json:"verificationMethod,omitempty"`

	// VerificationHeader is the header a verificationMethod "header" source reads its credential
	// from, e.g. "X-Webhook-Token". Required with verificationMethod header and not allowed with any
	// other method. Hookbase stores it lowercase and refuses some names (headers it uses itself, for
	// example), reported on the Ready condition.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=100
	// +optional
	VerificationHeader string `json:"verificationHeader,omitempty"`

	// RateLimitPerMinute sets the per-minute rate limit for this source.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100000
	// +optional
	RateLimitPerMinute *int `json:"rateLimitPerMinute,omitempty"`

	// IPFilterMode controls IP filtering (none, allowlist, denylist, both).
	// +kubebuilder:validation:Enum=none;allowlist;denylist;both
	// +optional
	IPFilterMode string `json:"ipFilterMode,omitempty"`

	// IPAllowlist is a list of allowed CIDR ranges. Removing it clears the list in Hookbase.
	// +optional
	IPAllowlist []string `json:"ipAllowlist,omitempty"`

	// IPDenylist is a list of denied CIDR ranges. Removing it clears the list in Hookbase.
	// +optional
	IPDenylist []string `json:"ipDenylist,omitempty"`

	// DedupStrategy sets the deduplication strategy (auto, provider_id, payload_hash,
	// idempotency_key, none). The API defaults to auto.
	// +kubebuilder:validation:Enum=auto;provider_id;payload_hash;idempotency_key;none
	// +optional
	DedupStrategy string `json:"dedupStrategy,omitempty"`

	// DedupWindowHours sets the deduplication window in hours (1 to 168).
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=168
	// +optional
	DedupWindowHours *int `json:"dedupWindowHours,omitempty"`

	// TransientMode means payloads are never stored at rest (HIPAA/GDPR).
	// +optional
	TransientMode *bool `json:"transientMode,omitempty"`

	// AllowedMethods restricts which HTTP methods the ingest endpoint accepts.
	// Omit or leave empty to accept any method (removing the list clears it in Hookbase). OPTIONS
	// is excluded because CORS preflight is answered before ingest runs.
	// +optional
	AllowedMethods []IngestMethod `json:"allowedMethods,omitempty"`

	// APIKeyRef references a HookbaseAPIKey or Secret for authentication.
	// +optional
	APIKeyRef *SecretKeyRef `json:"apiKeyRef,omitempty"`
}

// SourceConnectionSummary is what the Hookbase API reports about a source's connection to its
// provider.
type SourceConnectionSummary struct {
	// Provider is stripe, github or paddle.
	Provider string `json:"provider,omitempty"`
	// Status is pending, active, error or credential_invalid.
	Status string `json:"status,omitempty"`
	// Environment comes from the provider key: live or test (Stripe), live (GitHub), live or
	// sandbox (Paddle).
	Environment string `json:"environment,omitempty"`
	// ReconcileEnabled reports that recovery of missed events is on.
	ReconcileEnabled bool `json:"reconcileEnabled,omitempty"`
}

// WebhookSourceStatus defines the observed state of a webhook source.
type WebhookSourceStatus struct {
	// SourceID is the Hookbase API resource ID.
	SourceID string `json:"sourceId,omitempty"`

	// IngestURL is the public URL for receiving webhooks.
	IngestURL string `json:"ingestUrl,omitempty"`

	// Provider is the provider the API last reported for the source.
	// +optional
	Provider string `json:"provider,omitempty"`

	// HasSigningSecret reports whether the source has a signing secret set.
	// +optional
	HasSigningSecret bool `json:"hasSigningSecret,omitempty"`

	// VerifiesWithoutSecret reports that the provider verifies against a key Hookbase already
	// holds (wise, wise-sandbox, aws-sns), so no signing secret is expected.
	// +optional
	VerifiesWithoutSecret bool `json:"verifiesWithoutSecret,omitempty"`

	// AwaitingSigningSecret reports that the provider issues its secret only after the ingest URL
	// is registered with it (asana, notion) and none has been set yet.
	// +optional
	AwaitingSigningSecret bool `json:"awaitingSigningSecret,omitempty"`

	// VerificationMethod is how Hookbase checks the source's requests, as it last reported:
	// signature, bearer, basic or header.
	// +optional
	VerificationMethod string `json:"verificationMethod,omitempty"`

	// VerificationHeader is the header a header-auth source reads its credential from, lowercase, as
	// Hookbase last reported; empty for every other method.
	// +optional
	VerificationHeader string `json:"verificationHeader,omitempty"`

	// SigningSecretRefVersion is the resourceVersion of the signingSecretRef Secret last sent to
	// the API, used to resend the secret only when it changes.
	// +optional
	SigningSecretRefVersion string `json:"signingSecretRefVersion,omitempty"`

	// VerifyTokenRefVersion is the resourceVersion of the verifyTokenRef Secret last sent to the
	// API, used to resend the token only when it changes.
	// +optional
	VerifyTokenRefVersion string `json:"verifyTokenRefVersion,omitempty"`

	// Connection summarises the source's connection to its provider (see
	// WebhookSourceConnection); unset when the source isn't connected.
	// +optional
	Connection *SourceConnectionSummary `json:"connection,omitempty"`

	// ObservedGeneration is the last generation reconciled.
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// LastSyncTime is the last time the resource was synced.
	LastSyncTime *metav1.Time `json:"lastSyncTime,omitempty"`

	// Conditions represent the latest available observations.
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Source ID",type=string,JSONPath=`.status.sourceId`
// +kubebuilder:printcolumn:name="Provider",type=string,JSONPath=`.spec.provider`
// +kubebuilder:printcolumn:name="Verification",type=string,JSONPath=`.status.verificationMethod`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// WebhookSource is the Schema for the webhooksources API.
type WebhookSource struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   WebhookSourceSpec   `json:"spec,omitempty"`
	Status WebhookSourceStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// WebhookSourceList contains a list of WebhookSource.
type WebhookSourceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []WebhookSource `json:"items"`
}

func init() {
	SchemeBuilder.Register(&WebhookSource{}, &WebhookSourceList{})
}
