// Package admission provides validating and defaulting admission webhooks.
package admission

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"strconv"

	hookbasev1alpha1 "github.com/hookbase/hookbase-operator/api/v1alpha1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// +kubebuilder:webhook:path=/validate-hookbase-io-v1alpha1,mutating=false,failurePolicy=fail,sideEffects=None,groups=hookbase.io,resources=webhooksources;webhookdestinations;webhookroutes;webhooktunnels;webhooktransforms;webhookfilters;webhookschemas,verbs=create;update,versions=v1alpha1,name=vhookbase.kb.io,admissionReviewVersions=v1

// HookbaseValidator validates Hookbase CRDs.
type HookbaseValidator struct {
	decoder admission.Decoder
}

// NewHookbaseValidator creates a new validator with the given scheme.
func NewHookbaseValidator(scheme *runtime.Scheme) *HookbaseValidator {
	return &HookbaseValidator{
		decoder: admission.NewDecoder(scheme),
	}
}

// Handle validates incoming requests.
func (v *HookbaseValidator) Handle(ctx context.Context, req admission.Request) admission.Response {
	switch req.Kind.Kind {
	case "WebhookSource":
		return v.validateWebhookSource(ctx, req)
	case "WebhookDestination":
		return v.validateWebhookDestination(ctx, req)
	case "WebhookRoute":
		return v.validateWebhookRoute(ctx, req)
	default:
		return admission.Allowed("")
	}
}

func (v *HookbaseValidator) validateWebhookSource(ctx context.Context, req admission.Request) admission.Response {
	source := &hookbasev1alpha1.WebhookSource{}
	if err := v.decoder.Decode(req, source); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}

	// Slug immutability check on UPDATE
	if req.OldObject.Raw != nil {
		oldSource := &hookbasev1alpha1.WebhookSource{}
		if err := v.decoder.DecodeRaw(req.OldObject, oldSource); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
		if oldSource.Spec.Slug != "" && source.Spec.Slug != oldSource.Spec.Slug {
			return admission.Denied("spec.slug is immutable after creation")
		}
		// The API records a source's catalog entry on create only.
		if source.Spec.CatalogProvider != oldSource.Spec.CatalogProvider {
			return admission.Denied("spec.catalogProvider is immutable after creation")
		}
	}

	// The API's pairing of verificationMethod and verificationHeader (the CRD's CEL rule too).
	if source.Spec.VerificationMethod == "header" && source.Spec.VerificationHeader == "" {
		return admission.Denied("spec.verificationHeader is required for verificationMethod header")
	}
	if source.Spec.VerificationMethod != "header" && source.Spec.VerificationHeader != "" {
		return admission.Denied("spec.verificationHeader is only allowed with verificationMethod header")
	}

	// Validate CIDR ranges
	for _, cidr := range source.Spec.IPAllowlist {
		if _, _, err := net.ParseCIDR(cidr); err != nil {
			return admission.Denied(fmt.Sprintf("invalid CIDR in ipAllowlist: %q: %v", cidr, err))
		}
	}
	for _, cidr := range source.Spec.IPDenylist {
		if _, _, err := net.ParseCIDR(cidr); err != nil {
			return admission.Denied(fmt.Sprintf("invalid CIDR in ipDenylist: %q: %v", cidr, err))
		}
	}

	return admission.Allowed("")
}

func (v *HookbaseValidator) validateWebhookDestination(ctx context.Context, req admission.Request) admission.Response {
	dest := &hookbasev1alpha1.WebhookDestination{}
	if err := v.decoder.Decode(req, dest); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}

	// Slug immutability check on UPDATE
	if req.OldObject.Raw != nil {
		oldDest := &hookbasev1alpha1.WebhookDestination{}
		if err := v.decoder.DecodeRaw(req.OldObject, oldDest); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
		if oldDest.Spec.Slug != "" && dest.Spec.Slug != oldDest.Spec.Slug {
			return admission.Denied("spec.slug is immutable after creation")
		}
		// The API sets a destination's purpose on create only (the CRD has a CEL rule too).
		if dest.Spec.Purpose != oldDest.Spec.Purpose {
			return admission.Denied("spec.purpose is immutable after creation")
		}
	}

	destType := dest.Spec.Type
	if destType == "" {
		destType = "http"
	}

	// A shadow destination is an http destination without a static IP, as the API requires.
	if dest.Spec.Purpose == "shadow" {
		if destType != "http" {
			return admission.Denied("a shadow destination (spec.purpose shadow) must be type http")
		}
		if dest.Spec.UseStaticIP != nil && *dest.Spec.UseStaticIP {
			return admission.Denied("a shadow destination (spec.purpose shadow) takes no spec.useStaticIp")
		}
	}

	switch destType {
	case "http":
		if dest.Spec.URL == "" {
			return admission.Denied("spec.url is required for HTTP destinations")
		}
	case "sqs", "eventbridge", "servicebus", "pubsub", "oci_queue", "s3", "r2", "gcs", "azure_blob":
		if dest.Spec.ConfigSecretRef == nil {
			return admission.Denied(fmt.Sprintf("spec.configSecretRef is required for %s destinations", destType))
		}
	case "bridge":
		if msg := validateBridgeDestination(&dest.Spec); msg != "" {
			return admission.Denied(msg)
		}
	default:
		return admission.Denied(fmt.Sprintf("unsupported destination type: %q", destType))
	}

	return admission.Allowed("")
}

// validateBridgeDestination mirrors the API's checks on a bridge destination, so a manifest it
// would answer 400 for is refused at apply time. It returns the reason, or "" when it is valid.
func validateBridgeDestination(spec *hookbasev1alpha1.WebhookDestinationSpec) string {
	bridge := spec.Bridge
	if bridge == nil {
		return "spec.bridge is required for bridge destinations"
	}
	switch {
	case spec.URL != "":
		return "bridge destinations take no spec.url"
	case len(spec.Headers) > 0:
		return "bridge destinations take no spec.headers"
	case spec.AuthType != "" && spec.AuthType != "none":
		return "bridge destinations take no spec.authType"
	case spec.UseStaticIP != nil && *spec.UseStaticIP:
		return "bridge destinations take no spec.useStaticIp"
	}
	switch bridge.EventTypeSource {
	case "fixed":
		if bridge.EventType == "" {
			return "spec.bridge.eventType is required when eventTypeSource is fixed"
		}
		if bridge.EventTypeField != "" || bridge.EventTypePrefix != "" {
			return "spec.bridge.eventTypeField and eventTypePrefix are only allowed when eventTypeSource is field"
		}
	case "field":
		if bridge.EventTypeField == "" {
			return "spec.bridge.eventTypeField is required when eventTypeSource is field"
		}
		if bridge.EventType != "" {
			return "spec.bridge.eventType is only allowed when eventTypeSource is fixed"
		}
	default:
		return fmt.Sprintf("spec.bridge.eventTypeSource must be fixed or field, not %q", bridge.EventTypeSource)
	}
	return ""
}

func (v *HookbaseValidator) validateWebhookRoute(ctx context.Context, req admission.Request) admission.Response {
	route := &hookbasev1alpha1.WebhookRoute{}
	if err := v.decoder.Decode(req, route); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}

	// filterRef and filterConditions are mutually exclusive
	if route.Spec.FilterRef != "" && len(route.Spec.FilterConditions) > 0 {
		return admission.Denied("spec.filterRef and spec.filterConditions are mutually exclusive")
	}

	if msg := validateSampleRate(route.Spec.SampleRate); msg != "" {
		return admission.Denied(msg)
	}

	return admission.Allowed("")
}

// sampleRatePattern is the CRD's pattern for spec.sampleRate: at most four decimal places, the
// step the API keeps rates in.
var sampleRatePattern = regexp.MustCompile(`^[01](\.[0-9]{1,4})?$`)

// validateSampleRate mirrors the CRD's checks on a route's spec.sampleRate. It returns the reason,
// or "" when it is unset or valid.
func validateSampleRate(rate string) string {
	if rate == "" {
		return ""
	}
	v, err := strconv.ParseFloat(rate, 64)
	if !sampleRatePattern.MatchString(rate) || err != nil || v < 0.0001 || v > 1 {
		return fmt.Sprintf("spec.sampleRate %q must be a decimal from 0.0001 to 1 with at most four decimal places", rate)
	}
	return ""
}

// +kubebuilder:webhook:path=/mutate-hookbase-io-v1alpha1,mutating=true,failurePolicy=fail,sideEffects=None,groups=hookbase.io,resources=webhooksources;webhookdestinations;webhookroutes;hookbasecronjobs,verbs=create,versions=v1alpha1,name=mhookbase.kb.io,admissionReviewVersions=v1

// HookbaseDefaulter defaults Hookbase CRDs.
type HookbaseDefaulter struct {
	decoder admission.Decoder
}

// NewHookbaseDefaulter creates a new defaulter with the given scheme.
func NewHookbaseDefaulter(scheme *runtime.Scheme) *HookbaseDefaulter {
	return &HookbaseDefaulter{
		decoder: admission.NewDecoder(scheme),
	}
}

// Handle applies defaults to incoming create requests.
func (d *HookbaseDefaulter) Handle(ctx context.Context, req admission.Request) admission.Response {
	// Defaulting is handled by kubebuilder +kubebuilder:default markers on the types.
	// This webhook is a placeholder for future complex defaulting logic.
	return admission.Allowed("")
}
