package v1alpha1

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

// FieldMappingSpec defines a mapping between source and target fields for warehouse destinations.
type FieldMappingSpec struct {
	// Source is the source field path (e.g., "$.id").
	Source string `json:"source"`

	// Target is the target column name in the warehouse.
	Target string `json:"target"`

	// Type is the data type (string, number, boolean, timestamp, json).
	// +kubebuilder:validation:Enum=string;number;boolean;timestamp;json
	Type string `json:"type"`

	// Default is the default value if the source field is missing.
	// +optional
	Default string `json:"default,omitempty"`
}

// ThrottleSpec configures outbound delivery throttling for a destination.
// When Mode is "rate", RateLimit and RateUnit are required. When Mode is
// "concurrency", MaxConcurrency is required. QueueLimit is optional in both modes.
type ThrottleSpec struct {
	// Mode is the throttling strategy (off, rate, concurrency).
	// +kubebuilder:default=off
	// +kubebuilder:validation:Enum=off;rate;concurrency
	// +optional
	Mode string `json:"mode,omitempty"`

	// RateLimit is the number of deliveries allowed per RateUnit. Required when Mode is "rate".
	// +optional
	RateLimit *int `json:"rateLimit,omitempty"`

	// RateUnit is the time unit RateLimit applies to (second, minute, hour). Required when Mode is "rate".
	// +kubebuilder:validation:Enum=second;minute;hour
	// +optional
	RateUnit string `json:"rateUnit,omitempty"`

	// MaxConcurrency is the maximum number of concurrent deliveries. Required when Mode is "concurrency".
	// +optional
	MaxConcurrency *int `json:"maxConcurrency,omitempty"`

	// QueueLimit is the maximum number of deliveries to queue while throttled.
	// +optional
	QueueLimit *int `json:"queueLimit,omitempty"`
}

// BridgeSpec configures a bridge destination, which publishes each delivery as an outbound event
// to the organization's endpoints subscribed to its event type. Creating or changing one needs an
// API key with the events:send permission as well as destinations access.
type BridgeSpec struct {
	// EventTypeSource says where the event type comes from: "fixed" publishes every delivery as
	// eventType; "field" reads it from the payload field eventTypeField.
	// +kubebuilder:validation:Enum=fixed;field
	EventTypeSource string `json:"eventTypeSource"`

	// EventType is the event type to publish. Required when eventTypeSource is fixed, not allowed
	// when it is field. The event type must exist and be enabled.
	// +optional
	EventType string `json:"eventType,omitempty"`

	// EventTypeField is the payload field holding the event type, as a dot path of at most five
	// segments (e.g. "data.type"). Required when eventTypeSource is field, not allowed when it is
	// fixed.
	// +optional
	EventTypeField string `json:"eventTypeField,omitempty"`

	// EventTypePrefix is put in front of the field's value, e.g. "stripe." (eventTypeSource field
	// only): lowercase letters, digits and dots, starting with a letter, at most 50 characters.
	// +optional
	EventTypePrefix string `json:"eventTypePrefix,omitempty"`

	// ApplicationID limits the event to one outbound application's endpoints. Empty sends it to
	// every subscribed endpoint of the organization.
	// +optional
	ApplicationID string `json:"applicationId,omitempty"`

	// AllowUnverifiedSources also publishes events whose sender the source did not verify (by its
	// signing secret or an IP allowlist). By default those deliveries fail.
	// +optional
	AllowUnverifiedSources bool `json:"allowUnverifiedSources,omitempty"`
}

// WebhookDestinationSpec defines the desired state of a webhook destination.
// +kubebuilder:validation:XValidation:rule="(has(self.purpose) ? self.purpose : \"\") == (has(oldSelf.purpose) ? oldSelf.purpose : \"\")",message="spec.purpose cannot be added, changed or removed after creation"
type WebhookDestinationSpec struct {
	// Name of the destination in Hookbase.
	Name string `json:"name"`

	// Slug is the URL-friendly identifier. Immutable after creation.
	// +optional
	Slug string `json:"slug,omitempty"`

	// Description of the destination. Not sent: the Hookbase API stores no description for a
	// destination, so this is a note for the manifest only.
	// +optional
	Description string `json:"description,omitempty"`

	// Type is the destination type: http; the queue and event-bus types sqs, eventbridge,
	// servicebus, pubsub and oci_queue; the storage types s3, r2, gcs and azure_blob; or bridge,
	// which publishes each delivery as an outbound event. The API does not let it change after
	// creation.
	// +kubebuilder:default=http
	// +kubebuilder:validation:Enum=http;sqs;eventbridge;servicebus;pubsub;oci_queue;s3;r2;gcs;azure_blob;bridge
	// +optional
	Type string `json:"type,omitempty"`

	// Purpose is "shadow" for a shadow destination, which gets sampled copies of production events
	// with personal data replaced by realistic fakes, sent once each, and never a production
	// delivery: point one at a tunnel or a preview deployment. "live", or unset, makes a destination
	// that gets deliveries. Sent on create only; it cannot be added, changed or removed afterwards
	// (delete and recreate the resource instead). A shadow destination must be type http without
	// useStaticIp, and its URL an external host or one of the organization's own tunnel URLs
	// (…/t/<subdomain>…); Pro and Business plans only. Hookbase checks these and the Ready
	// condition reports a refusal. Every route to a shadow destination is a shadow route.
	// +kubebuilder:validation:Enum=live;shadow
	// +optional
	Purpose string `json:"purpose,omitempty"`

	// URL is the endpoint to deliver webhooks to. Required for HTTP destinations; leave it empty
	// for every other type.
	// +optional
	URL string `json:"url,omitempty"`

	// ConfigSecretRef references a K8s Secret whose keys are the configuration of a queue or
	// storage destination, sent as given (every value is a string). Not used by http or bridge.
	// For SQS: "queueUrl", "region", "accessKeyId", "secretAccessKey", "messageGroupId" (optional).
	// For EventBridge: "eventBusName", "region", "accessKeyId", "secretAccessKey", "source" and
	// "detailType" (optional).
	// For Service Bus: "namespace", "queueOrTopicName", "sharedAccessKeyName", "sharedAccessKey".
	// For Pub/Sub: "projectId", "topicId", "serviceAccountKey" (the JSON key).
	// For OCI Queue: "queueId", "region", "endpoint", "authToken".
	// For S3: "bucket", "region", "accessKeyId", "secretAccessKey", "prefix" (optional).
	// For R2: "bucket", "endpoint" (S3 API URL), "accessKeyId", "secretAccessKey", "prefix" (optional).
	// For GCS: "bucket", "projectId", "serviceAccountKey", "prefix" (optional).
	// For Azure Blob: "accountName", "accountKey", "containerName", "prefix" (optional).
	// The storage types also take "fileFormat" (json, jsonl) and "partitionBy" (date, hour, source),
	// and S3 and GCS "compressionType" (none, gzip).
	// +optional
	ConfigSecretRef *SecretKeyRef `json:"configSecretRef,omitempty"`

	// Bridge is the configuration of a bridge destination, required when type is bridge and
	// ignored otherwise. It holds no secrets, so it is set inline rather than from a Secret.
	// +optional
	Bridge *BridgeSpec `json:"bridge,omitempty"`

	// FieldMapping defines field mappings for warehouse destinations.
	// +optional
	FieldMapping []FieldMappingSpec `json:"fieldMapping,omitempty"`

	// Method is the HTTP method for delivery.
	// +kubebuilder:default=POST
	// +kubebuilder:validation:Enum=GET;POST;PUT;PATCH;DELETE
	// +optional
	Method string `json:"method,omitempty"`

	// Headers are additional headers to include in deliveries.
	// +optional
	Headers map[string]string `json:"headers,omitempty"`

	// AuthType is the authentication type (none, basic, bearer, api_key, custom_header).
	// +kubebuilder:validation:Enum=none;basic;bearer;api_key;custom_header
	// +optional
	AuthType string `json:"authType,omitempty"`

	// AuthSecretRef references a K8s Secret containing auth credentials.
	// For bearer: key "token". For basic: keys "username" and "password".
	// For api_key: keys "headerName" and "headerValue".
	// +optional
	AuthSecretRef *SecretKeyRef `json:"authSecretRef,omitempty"`

	// TimeoutMs is the delivery timeout in milliseconds.
	// +optional
	TimeoutMs *int `json:"timeoutMs,omitempty"`

	// RetryCount is not sent: retries are not configured per destination in Hookbase (the route
	// and the delivery worker own the retry policy). Kept so existing manifests still apply.
	// +optional
	RetryCount *int `json:"retryCount,omitempty"`

	// Throttle configures outbound delivery throttling for this destination.
	// +optional
	Throttle *ThrottleSpec `json:"throttle,omitempty"`

	// UseStaticIP enables static IP delivery, routing webhooks through a dedicated
	// proxy with a fixed egress IP address. Available on Pro and Business plans.
	// Defaults to true on qualifying plans.
	// +optional
	UseStaticIP *bool `json:"useStaticIp,omitempty"`

	// BatchSize (1 to 1000) is stored and returned by Hookbase, but it does not change delivery: a
	// storage destination (s3, r2, gcs, azure_blob) writes at most 24 events to a file, and a queue
	// destination (sqs, eventbridge, servicebus, pubsub, oci_queue) sends one message per delivery.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1000
	// +optional
	BatchSize *int `json:"batchSize,omitempty"`

	// BatchWindowSeconds (0 to 300) is stored and returned by Hookbase, but it does not change
	// delivery: a storage destination's batch waits at most 30 seconds, and a queue destination
	// sends one message per delivery.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=300
	// +optional
	BatchWindowSeconds *int `json:"batchWindowSeconds,omitempty"`

	// APIKeyRef references a HookbaseAPIKey or Secret for authentication.
	// +optional
	APIKeyRef *SecretKeyRef `json:"apiKeyRef,omitempty"`
}

// WebhookDestinationStatus defines the observed state of a webhook destination.
type WebhookDestinationStatus struct {
	// DestinationID is the Hookbase API resource ID.
	DestinationID string `json:"destinationId,omitempty"`

	// HasSigningSecret reports whether the destination signs its deliveries. Every http
	// destination does; the operator keeps its secret in the operator-owned Secret
	// "<name>-signing-secret" under key "signingSecret". Other types have none.
	// +optional
	HasSigningSecret bool `json:"hasSigningSecret,omitempty"`

	// Purpose is the destination's purpose as Hookbase reports it: live or shadow.
	// +optional
	Purpose string `json:"purpose,omitempty"`

	// ObservedGeneration is the last generation reconciled.
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// LastSyncTime is the last time the resource was synced.
	LastSyncTime *metav1.Time `json:"lastSyncTime,omitempty"`

	// Conditions represent the latest available observations.
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Destination ID",type=string,JSONPath=`.status.destinationId`
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=`.spec.type`
// +kubebuilder:printcolumn:name="URL",type=string,JSONPath=`.spec.url`
// +kubebuilder:printcolumn:name="Purpose",type=string,JSONPath=`.status.purpose`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// WebhookDestination is the Schema for the webhookdestinations API.
type WebhookDestination struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   WebhookDestinationSpec   `json:"spec,omitempty"`
	Status WebhookDestinationStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// WebhookDestinationList contains a list of WebhookDestination.
type WebhookDestinationList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []WebhookDestination `json:"items"`
}

func init() {
	SchemeBuilder.Register(&WebhookDestination{}, &WebhookDestinationList{})
}
