package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	hookbasesdk "github.com/HookbaseApp/hookbase-go"
	hookbasev1alpha1 "github.com/hookbase/hookbase-operator/api/v1alpha1"
	"github.com/hookbase/hookbase-operator/internal/hookbase"
	"github.com/hookbase/hookbase-operator/internal/metrics"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// WebhookSourceReconciler reconciles WebhookSource objects.
type WebhookSourceReconciler struct {
	client.Client
	Scheme        *runtime.Scheme
	ClientManager *hookbase.ClientManager
	RequeueAfter  time.Duration
}

// +kubebuilder:rbac:groups=hookbase.io,resources=webhooksources,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=hookbase.io,resources=webhooksources/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hookbase.io,resources=webhooksources/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;patch

func (r *WebhookSourceReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := log.FromContext(ctx)
	start := time.Now()
	defer func() {
		metrics.ReconcileDuration.WithLabelValues("WebhookSource").Observe(time.Since(start).Seconds())
	}()

	// 1. Fetch CRD
	var source hookbasev1alpha1.WebhookSource
	if err := r.Get(ctx, req.NamespacedName, &source); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// 2. Resolve API key and get SDK client
	sdkClient, err := r.ClientManager.GetClient(ctx, source.Namespace, source.Spec.APIKeyRef)
	if err != nil {
		log.Error(err, "failed to resolve API key")
		hookbasev1alpha1.SetCondition(&source.Status.Conditions, hookbasev1alpha1.ConditionReady,
			metav1.ConditionFalse, "APIKeyError", err.Error(), source.Generation)
		_ = r.Status().Update(ctx, &source)
		metrics.ReconcileTotal.WithLabelValues("WebhookSource", "error").Inc()
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}

	// 3. Handle deletion
	if !source.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(&source, hookbasev1alpha1.Finalizer) {
			if source.Status.SourceID != "" {
				if err := sdkClient.Sources.Delete(ctx, source.Status.SourceID); err != nil {
					var notFound *hookbasesdk.NotFoundError
					if !errors.As(err, &notFound) {
						log.Error(err, "failed to delete source from Hookbase API")
						return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
					}
				}
				log.Info("deleted source from Hookbase API", "sourceId", source.Status.SourceID)
			}
			controllerutil.RemoveFinalizer(&source, hookbasev1alpha1.Finalizer)
			if err := r.Update(ctx, &source); err != nil {
				return ctrl.Result{}, err
			}
		}
		metrics.ReconcileTotal.WithLabelValues("WebhookSource", "deleted").Inc()
		return ctrl.Result{}, nil
	}

	// 4. Add finalizer
	if !controllerutil.ContainsFinalizer(&source, hookbasev1alpha1.Finalizer) {
		controllerutil.AddFinalizer(&source, hookbasev1alpha1.Finalizer)
		if err := r.Update(ctx, &source); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	// 5. Resolve user-referenced secrets. These Secrets are read, never written.
	signingSecret, signingSecretVersion, err := r.readSecretRef(ctx, source.Namespace, source.Spec.SigningSecretRef, ownedSecretKeySigningSecret)
	if err != nil {
		return r.failRef(ctx, &source, "SigningSecretRefError", err)
	}
	verifyToken, verifyTokenVersion, err := r.readSecretRef(ctx, source.Namespace, source.Spec.VerifyTokenRef, ownedSecretKeyVerifyToken)
	if err != nil {
		return r.failRef(ctx, &source, "VerifyTokenRefError", err)
	}

	// 6. Create or Update
	var apiSource *hookbasesdk.Source
	if source.Status.SourceID == "" {
		// CREATE
		createParams := buildCreateSourceParams(&source)
		if source.Spec.SigningSecretRef != nil {
			createParams.SigningSecret = &signingSecret
		}
		if source.Spec.VerifyTokenRef != nil {
			createParams.VerifyToken = &verifyToken
		}

		created, err := sdkClient.Sources.Create(ctx, createParams)
		if err != nil {
			log.Error(err, "failed to create source in Hookbase API")
			return r.apiFailure(ctx, &source, "CreateFailed", "create", err)
		}
		apiSource = created

		source.Status.SourceID = created.ID
		source.Status.SigningSecretRefVersion = signingSecretVersion
		source.Status.VerifyTokenRefVersion = verifyTokenVersion

		// The API returns a generated secret / verify token once, on create. Keep them in the
		// operator-owned Secret, but only when the user did not supply their own: a referenced
		// Secret is never written to. A null secret (built-in key providers such as wise and
		// aws-sns, or asana/notion whose secret arrives after registration) stores nothing.
		if source.Spec.SigningSecretRef == nil && created.SigningSecret != nil && *created.SigningSecret != "" {
			if err := r.storeOwnedSecretKey(ctx, &source, ownedSecretKeySigningSecret, *created.SigningSecret); err != nil {
				log.Error(err, "failed to store signing secret")
			}
		}
		if source.Spec.VerifyTokenRef == nil && created.VerifyToken != nil && *created.VerifyToken != "" {
			if err := r.storeOwnedSecretKey(ctx, &source, ownedSecretKeyVerifyToken, *created.VerifyToken); err != nil {
				log.Error(err, "failed to store verify token")
			}
		}

		log.Info("created source in Hookbase API", "sourceId", created.ID)
	} else {
		// UPDATE. Read the source first: a source connected to its provider answers 409
		// SOURCE_CONNECTED to an update that touches its signing secret, provider or duplicate
		// detection, so what the update may carry depends on it. The same read fills status
		// (PATCH answers only {success: true}), so status shows the source as it was before this
		// update; the next reconcile picks up what the update changed.
		got, err := sdkClient.Sources.Get(ctx, source.Status.SourceID)
		if err != nil {
			var notFound *hookbasesdk.NotFoundError
			if errors.As(err, &notFound) {
				// Resource was deleted externally, recreate
				source.Status.SourceID = ""
				_ = r.Status().Update(ctx, &source)
				return ctrl.Result{Requeue: true}, nil
			}
			log.Error(err, "failed to read source from Hookbase API before updating it", "sourceId", source.Status.SourceID)
			return r.apiFailure(ctx, &source, "UpdateFailed", "read", err)
		}
		apiSource = got
		connected := got.Connection != nil

		updateParams := buildUpdateSourceParams(&source)
		setVerificationHeaderUpdate(updateParams, &source.Spec, got)

		// Referenced secrets are re-sent only when the Secret changed since the last sync, when
		// the provider changed (the API needs the new provider's secret in the same update), or,
		// for the signing secret, when the verification method changed (the API needs the new
		// method's credential, or the provider's secret when going back to signature, in the same
		// update). A connected source's provider and method can't change, and its signing secret
		// is never sent.
		providerChanged := !connected && string(got.Provider) != source.Spec.Provider
		methodChanged := !connected && verificationMethodChanged(&source.Spec, got)
		if source.Spec.SigningSecretRef != nil && !connected && (providerChanged || methodChanged || signingSecretVersion != source.Status.SigningSecretRefVersion) {
			updateParams.SigningSecret = &signingSecret
		}
		if source.Spec.VerifyTokenRef != nil && (providerChanged || verifyTokenVersion != source.Status.VerifyTokenRefVersion) {
			updateParams.VerifyToken = &verifyToken
		}
		var ignored []string
		if connected {
			ignored = omitConnectedSettings(updateParams, &source.Spec, got)
		}

		if err := sdkClient.Sources.Update(ctx, source.Status.SourceID, updateParams); err != nil {
			var notFound *hookbasesdk.NotFoundError
			if errors.As(err, &notFound) {
				// Resource was deleted externally, recreate
				source.Status.SourceID = ""
				_ = r.Status().Update(ctx, &source)
				return ctrl.Result{Requeue: true}, nil
			}
			log.Error(err, "failed to update source in Hookbase API")
			return r.apiFailure(ctx, &source, "UpdateFailed", "update", err)
		}
		if connected {
			// The referenced signing secret wasn't sent. Forget the version last sent, so that
			// after a disconnect (which leaves the provider's secret on the source) the next
			// update sends the referenced secret again.
			source.Status.SigningSecretRefVersion = ""
		} else {
			source.Status.SigningSecretRefVersion = signingSecretVersion
		}
		source.Status.VerifyTokenRefVersion = verifyTokenVersion
		setConnectedCondition(&source, got, ignored)
		log.V(1).Info("updated source in Hookbase API", "sourceId", source.Status.SourceID)
	}

	if apiSource != nil {
		applySourceStatus(&source.Status, apiSource)
		r.backfillOwnedSecret(ctx, sdkClient, &source, apiSource)
	}

	// 7. Set conditions
	now := metav1.Now()
	source.Status.LastSyncTime = &now
	source.Status.ObservedGeneration = source.Generation
	hookbasev1alpha1.SetCondition(&source.Status.Conditions, hookbasev1alpha1.ConditionReady,
		metav1.ConditionTrue, "Synced", "Source is synced with Hookbase API", source.Generation)
	hookbasev1alpha1.SetCondition(&source.Status.Conditions, hookbasev1alpha1.ConditionSynced,
		metav1.ConditionTrue, "Synced", fmt.Sprintf("Last synced at %s", now.Format(time.RFC3339)), source.Generation)

	if err := r.Status().Update(ctx, &source); err != nil {
		return ctrl.Result{}, err
	}

	metrics.ReconcileTotal.WithLabelValues("WebhookSource", "success").Inc()
	return ctrl.Result{RequeueAfter: r.RequeueAfter}, nil
}

const (
	// ownedSecretKeyVerifyToken is the key the API-generated Meta verify token is stored under in
	// the operator-owned Secret, and the default key read from spec.verifyTokenRef.
	ownedSecretKeyVerifyToken = "verifyToken"
	// providerWhatsApp is the only provider with a Meta verify token.
	providerWhatsApp = "whatsapp"
)

// ownedSecret is the operator-owned Secret "<name>-signing-secret" holding API-generated
// credentials for a source.
func (r *WebhookSourceReconciler) ownedSecret(source *hookbasev1alpha1.WebhookSource) ownedSecret {
	return ownedSecret{
		c:      r.Client,
		scheme: r.Scheme,
		owner:  source,
		kind:   "WebhookSource",
		labels: map[string]string{"hookbase.io/source": source.Name},
	}
}

// rejectInvalidSignatures resolves spec.rejectInvalidSignatures, falling back to the deprecated
// spec.verifySignature.
func rejectInvalidSignatures(spec *hookbasev1alpha1.WebhookSourceSpec) *bool {
	if spec.RejectInvalidSignatures != nil {
		return spec.RejectInvalidSignatures
	}
	return spec.VerifySignature
}

// sourceSlug returns spec.slug, or one derived from spec.name (falling back to the object
// name) in the form the API accepts: ^[a-z0-9-]+$, at most 50 characters.
func sourceSlug(source *hookbasev1alpha1.WebhookSource) string {
	if source.Spec.Slug != "" {
		return source.Spec.Slug
	}
	if slug := slugify(source.Spec.Name); slug != "" {
		return slug
	}
	return slugify(source.Name)
}

func slugify(s string) string {
	var b strings.Builder
	dash := false
	for _, c := range strings.ToLower(s) {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			b.WriteRune(c)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	slug := b.String()
	if len(slug) > 50 {
		slug = slug[:50]
	}
	return strings.Trim(slug, "-")
}

func methodStrings(methods []hookbasev1alpha1.IngestMethod) []string {
	if methods == nil {
		return nil
	}
	out := make([]string, len(methods))
	for i, m := range methods {
		out[i] = string(m)
	}
	return out
}

// buildCreateSourceParams maps the spec onto the API's create body. Secrets from references
// are added by the caller.
func buildCreateSourceParams(source *hookbasev1alpha1.WebhookSource) *hookbasesdk.CreateSourceParams {
	spec := &source.Spec
	params := &hookbasesdk.CreateSourceParams{
		Name:                    spec.Name,
		Slug:                    sourceSlug(source),
		RejectInvalidSignatures: rejectInvalidSignatures(spec),
		RateLimitPerMinute:      spec.RateLimitPerMinute,
		DedupWindowHours:        spec.DedupWindowHours,
		TransientMode:           spec.TransientMode,
		IPAllowlist:             spec.IPAllowlist,
		IPDenylist:              spec.IPDenylist,
		AllowedMethods:          methodStrings(spec.AllowedMethods),
	}
	if spec.Provider != "" {
		provider := hookbasesdk.SourceProvider(spec.Provider)
		params.Provider = &provider
	}
	if spec.Description != "" {
		params.Description = &spec.Description
	}
	if spec.CatalogProvider != "" {
		params.CatalogProvider = &spec.CatalogProvider
	}
	if spec.VerificationMethod != "" {
		method := hookbasesdk.SourceVerificationMethod(spec.VerificationMethod)
		params.VerificationMethod = &method
	}
	if spec.VerificationHeader != "" {
		params.VerificationHeader = &spec.VerificationHeader
	}
	if spec.DedupStrategy != "" {
		ds := hookbasesdk.DedupStrategy(spec.DedupStrategy)
		params.DedupStrategy = &ds
	}
	if spec.IPFilterMode != "" {
		mode := hookbasesdk.IPFilterMode(spec.IPFilterMode)
		params.IPFilterMode = &mode
	}
	return params
}

// buildUpdateSourceParams maps the spec onto the API's update body, provider and verification
// method included. Secrets from references and the verification header (setVerificationHeaderUpdate)
// are added by the caller. catalogProvider is not part of it: the API sets it on create only.
//
// A list that is empty in the spec is cleared on the server with an explicit null: the SDK omits
// empty lists, which leaves the server's list alone, so removing ipAllowlist, ipDenylist or
// allowedMethods from a manifest would otherwise never take effect.
func buildUpdateSourceParams(source *hookbasev1alpha1.WebhookSource) *hookbasesdk.UpdateSourceParams {
	spec := &source.Spec
	params := &hookbasesdk.UpdateSourceParams{
		Name:                    &spec.Name,
		RejectInvalidSignatures: rejectInvalidSignatures(spec),
		RateLimitPerMinute:      spec.RateLimitPerMinute,
		DedupWindowHours:        spec.DedupWindowHours,
		TransientMode:           spec.TransientMode,
		IPAllowlist:             spec.IPAllowlist,
		IPDenylist:              spec.IPDenylist,
		AllowedMethods:          methodStrings(spec.AllowedMethods),
	}
	if spec.Provider != "" {
		provider := hookbasesdk.SourceProvider(spec.Provider)
		params.Provider = &provider
	}
	if spec.Description != "" {
		params.Description = &spec.Description
	}
	// Sent only when set: unset leaves the source's method as it is.
	if spec.VerificationMethod != "" {
		method := hookbasesdk.SourceVerificationMethod(spec.VerificationMethod)
		params.VerificationMethod = &method
	}
	if spec.DedupStrategy != "" {
		ds := hookbasesdk.DedupStrategy(spec.DedupStrategy)
		params.DedupStrategy = &ds
	}
	if spec.IPFilterMode != "" {
		mode := hookbasesdk.IPFilterMode(spec.IPFilterMode)
		params.IPFilterMode = &mode
	}
	if len(spec.IPAllowlist) == 0 {
		params.Clear = append(params.Clear, hookbasesdk.SourceIPAllowlist)
	}
	if len(spec.IPDenylist) == 0 {
		params.Clear = append(params.Clear, hookbasesdk.SourceIPDenylist)
	}
	if len(spec.AllowedMethods) == 0 {
		params.Clear = append(params.Clear, hookbasesdk.SourceAllowedMethods)
	}
	return params
}

// verificationMethodOf is a source's verification method as the API names it: an API older than
// header auth sends none, which means signature. An unknown method is kept as is.
func verificationMethodOf(method hookbasesdk.SourceVerificationMethod) string {
	if method == "" {
		return string(hookbasesdk.VerificationMethodSignature)
	}
	return string(method)
}

// verificationMethodChanged reports that the spec sets a verification method other than the
// source's.
func verificationMethodChanged(spec *hookbasev1alpha1.WebhookSourceSpec, src *hookbasesdk.Source) bool {
	return spec.VerificationMethod != "" && spec.VerificationMethod != verificationMethodOf(src.VerificationMethod)
}

// sameVerificationHeader compares a spec's verificationHeader with the one the API stored, which
// it trims and lowercases.
func sameVerificationHeader(spec string, stored *string) bool {
	return stored != nil && strings.EqualFold(strings.TrimSpace(spec), *stored)
}

// setVerificationHeaderUpdate adds the verification header to an update. A header-auth spec sends
// its header when it differs from the source's (case aside); the API needs it in the same update
// when the method changes to header. A spec with another method clears a header the source still
// has, with an explicit null. A spec without a method leaves both alone.
func setVerificationHeaderUpdate(params *hookbasesdk.UpdateSourceParams, spec *hookbasev1alpha1.WebhookSourceSpec, src *hookbasesdk.Source) {
	switch {
	case spec.VerificationMethod == string(hookbasesdk.VerificationMethodHeader):
		if spec.VerificationHeader != "" && !sameVerificationHeader(spec.VerificationHeader, src.VerificationHeader) {
			params.VerificationHeader = &spec.VerificationHeader
		}
	case spec.VerificationMethod != "" && src.VerificationHeader != nil && *src.VerificationHeader != "":
		params.Clear = append(params.Clear, hookbasesdk.SourceVerificationHeader)
	}
}

// connectedDedupWindowHours is the duplicate window a connected source keeps; the API refuses a
// shorter one while the source is connected.
const connectedDedupWindowHours = 168

// omitConnectedSettings removes from an update the settings a connected source holds fixed, which
// the API would refuse with 409 SOURCE_CONNECTED: the signing secret, a provider other than the
// source's, rejectInvalidSignatures, the duplicate window, a duplicate strategy other than auto, a
// verification method other than the source's, any verification header (the API refuses one even
// when it is unchanged), and dedupEnabled=false and a duplicate header (the spec has neither;
// cleared for safety). The
// rest of the update still goes out. It returns the spec fields whose values are not applied, for
// the Connected condition; a dropped value the connection already enforces
// (rejectInvalidSignatures: true, a 168-hour window) is not listed.
func omitConnectedSettings(params *hookbasesdk.UpdateSourceParams, spec *hookbasev1alpha1.WebhookSourceSpec, src *hookbasesdk.Source) []string {
	var ignored []string

	params.SigningSecret = nil
	if spec.SigningSecretRef != nil {
		ignored = append(ignored, "signingSecretRef")
	}
	if params.Provider != nil && *params.Provider != src.Provider {
		ignored = append(ignored, fmt.Sprintf("provider=%s", *params.Provider))
		params.Provider = nil
	}
	if params.RejectInvalidSignatures != nil && !*params.RejectInvalidSignatures {
		if spec.RejectInvalidSignatures != nil {
			ignored = append(ignored, "rejectInvalidSignatures=false")
		} else {
			ignored = append(ignored, "verifySignature=false")
		}
	}
	params.RejectInvalidSignatures = nil
	if params.DedupWindowHours != nil && *params.DedupWindowHours < connectedDedupWindowHours {
		ignored = append(ignored, fmt.Sprintf("dedupWindowHours=%d", *params.DedupWindowHours))
	}
	params.DedupWindowHours = nil
	if params.DedupStrategy != nil && *params.DedupStrategy != hookbasesdk.DedupStrategy("auto") {
		ignored = append(ignored, fmt.Sprintf("dedupStrategy=%s", *params.DedupStrategy))
		params.DedupStrategy = nil
	}
	if params.DedupEnabled != nil && !*params.DedupEnabled {
		params.DedupEnabled = nil
	}
	params.DedupCustomHeader = nil
	if params.VerificationMethod != nil && verificationMethodOf(*params.VerificationMethod) != verificationMethodOf(src.VerificationMethod) {
		ignored = append(ignored, fmt.Sprintf("verificationMethod=%s", *params.VerificationMethod))
		params.VerificationMethod = nil
	}
	if params.VerificationHeader != nil {
		// setVerificationHeaderUpdate sets it only when it differs from the source's.
		ignored = append(ignored, fmt.Sprintf("verificationHeader=%s", *params.VerificationHeader))
		params.VerificationHeader = nil
	}
	// A null is a change too: clearing the secret or the provider, or resetting the window to the
	// API's default of 24 hours, is refused the same way. The verification header's null goes
	// with the method change dropped above, and alone it could leave a header source without one.
	kept := params.Clear[:0:0]
	for _, field := range params.Clear {
		switch field {
		case hookbasesdk.SourceSigningSecret, hookbasesdk.SourceProviderField, hookbasesdk.SourceDedupWindowHours,
			hookbasesdk.SourceVerificationHeader:
		default:
			kept = append(kept, field)
		}
	}
	params.Clear = kept
	return ignored
}

// setConnectedCondition reports on the Connected condition whether the source is connected to its
// provider and which spec fields that leaves unapplied. A source that has never been connected
// gets no condition.
func setConnectedCondition(source *hookbasev1alpha1.WebhookSource, src *hookbasesdk.Source, ignored []string) {
	conditions := &source.Status.Conditions
	if src.Connection == nil {
		if meta.FindStatusCondition(*conditions, string(hookbasev1alpha1.ConditionConnected)) != nil {
			hookbasev1alpha1.SetCondition(conditions, hookbasev1alpha1.ConditionConnected, metav1.ConditionFalse,
				"NotConnected", "The source is not connected to its provider; every spec field is applied", source.Generation)
		}
		return
	}
	c := src.Connection
	msg := fmt.Sprintf("Connected to %s (%s, %s). While the source is connected, Hookbase holds its signing secret, provider and duplicate detection", c.Provider, c.Environment, c.Status)
	if len(ignored) > 0 {
		msg += fmt.Sprintf(", so these spec fields are not applied: %s. Disconnect the source to apply them", strings.Join(ignored, ", "))
	}
	hookbasev1alpha1.SetCondition(conditions, hookbasev1alpha1.ConditionConnected, metav1.ConditionTrue,
		"Connected", msg+".", source.Generation)
}

// applySourceStatus copies the API's view of the source into status. It reads only the source the
// API returned, never the update that was sent, which leaves out settings while it is connected.
func applySourceStatus(status *hookbasev1alpha1.WebhookSourceStatus, src *hookbasesdk.Source) {
	if src.IngestURL != nil {
		status.IngestURL = *src.IngestURL
	}
	status.Provider = string(src.Provider)
	status.HasSigningSecret = src.HasSigningSecret.Bool()
	status.VerifiesWithoutSecret = src.VerifiesWithoutSecret.Bool()
	status.AwaitingSigningSecret = src.AwaitingSigningSecret.Bool()
	status.VerificationMethod = verificationMethodOf(src.VerificationMethod)
	status.VerificationHeader = ""
	if src.VerificationHeader != nil {
		status.VerificationHeader = *src.VerificationHeader
	}
	status.Connection = nil
	if c := src.Connection; c != nil {
		status.Connection = &hookbasev1alpha1.SourceConnectionSummary{
			Provider:         string(c.Provider),
			Status:           string(c.Status),
			Environment:      c.Environment,
			ReconcileEnabled: c.ReconcileEnabled,
		}
	}
}

// readSecretRef reads a user-referenced Secret key. It returns the value and the Secret's
// resourceVersion, or empty strings when ref is nil.
func (r *WebhookSourceReconciler) readSecretRef(ctx context.Context, namespace string, ref *hookbasev1alpha1.SecretKeyRef, defaultKey string) (string, string, error) {
	if ref == nil {
		return "", "", nil
	}
	key := ref.Key
	if key == "" {
		key = defaultKey
	}
	var secret corev1.Secret
	if err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: ref.Name}, &secret); err != nil {
		return "", "", fmt.Errorf("failed to get Secret %s/%s: %w", namespace, ref.Name, err)
	}
	value, ok := secret.Data[key]
	if !ok || len(value) == 0 {
		return "", "", fmt.Errorf("Secret %s/%s has no value under key %q", namespace, ref.Name, key)
	}
	return string(value), secret.ResourceVersion, nil
}

// apiFailure reports a failed API call on the Ready condition and requeues (see the package-level
// apiFailure): a refusal, such as a verification method change without the new credential, isn't
// sent again before the requeue.
func (r *WebhookSourceReconciler) apiFailure(ctx context.Context, source *hookbasev1alpha1.WebhookSource, reason, action string, err error) (ctrl.Result, error) {
	detail, wait := apiFailure(err)
	hookbasev1alpha1.SetCondition(&source.Status.Conditions, hookbasev1alpha1.ConditionReady,
		metav1.ConditionFalse, reason, fmt.Sprintf("Failed to %s the source: %s", action, detail), source.Generation)
	_ = r.Status().Update(ctx, source)
	metrics.ReconcileTotal.WithLabelValues("WebhookSource", "error").Inc()
	return ctrl.Result{RequeueAfter: wait}, nil
}

func (r *WebhookSourceReconciler) failRef(ctx context.Context, source *hookbasev1alpha1.WebhookSource, reason string, err error) (ctrl.Result, error) {
	log.FromContext(ctx).Error(err, "failed to resolve secret reference")
	hookbasev1alpha1.SetCondition(&source.Status.Conditions, hookbasev1alpha1.ConditionReady,
		metav1.ConditionFalse, reason, err.Error(), source.Generation)
	_ = r.Status().Update(ctx, source)
	metrics.ReconcileTotal.WithLabelValues("WebhookSource", "error").Inc()
	return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
}

// backfillOwnedSecret fills the operator-owned Secret with credentials it is missing (for
// instance a source created before this operator stored them, a Secret deleted by hand, or an
// asana secret that arrived after registration). Only keys with no user reference are touched,
// and failures are logged rather than failing the reconcile.
func (r *WebhookSourceReconciler) backfillOwnedSecret(ctx context.Context, sdkClient *hookbasesdk.Client, source *hookbasev1alpha1.WebhookSource, src *hookbasesdk.Source) {
	log := log.FromContext(ctx)
	// A connected source's signing secret is the one its provider issued for the webhook Hookbase
	// registered; it isn't copied into the Secret, where it would go stale.
	wantSecret := source.Spec.SigningSecretRef == nil && src.HasSigningSecret.Bool() && src.Connection == nil
	wantToken := source.Spec.VerifyTokenRef == nil && string(src.Provider) == providerWhatsApp
	if !wantSecret && !wantToken {
		return
	}

	existing, found, ours, err := r.ownedSecret(source).read(ctx)
	if err != nil {
		log.Error(err, "failed to read operator-owned Secret")
		return
	}
	if found && !ours {
		return // not ours; storeOwnedSecretKey would refuse anyway
	}

	if wantSecret && len(existing[ownedSecretKeySigningSecret]) == 0 {
		if value, err := sdkClient.Sources.RevealSecret(ctx, src.ID); err != nil {
			log.Error(err, "failed to reveal signing secret for backfill", "sourceId", src.ID)
		} else if value != "" {
			if err := r.storeOwnedSecretKey(ctx, source, ownedSecretKeySigningSecret, value); err != nil {
				log.Error(err, "failed to store signing secret")
			}
		}
	}
	if wantToken && len(existing[ownedSecretKeyVerifyToken]) == 0 {
		if value, err := sdkClient.Sources.VerifyToken(ctx, src.ID); err != nil {
			log.Error(err, "failed to read verify token for backfill", "sourceId", src.ID)
		} else if value != "" {
			if err := r.storeOwnedSecretKey(ctx, source, ownedSecretKeyVerifyToken, value); err != nil {
				log.Error(err, "failed to store verify token")
			}
		}
	}
}

// storeOwnedSecretKey sets one key in the operator-owned Secret "<name>-signing-secret",
// creating it (owned by the source, so it is garbage-collected with it) when missing. Other keys
// are preserved. A Secret of that name that this source does not control is never modified.
func (r *WebhookSourceReconciler) storeOwnedSecretKey(ctx context.Context, source *hookbasev1alpha1.WebhookSource, key, value string) error {
	return r.ownedSecret(source).store(ctx, key, value)
}

// SetupWithManager sets up the controller with the Manager. A WebhookSourceConnection that
// connects or disconnects the source reconciles it, so the Connected condition follows promptly.
func (r *WebhookSourceReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&hookbasev1alpha1.WebhookSource{}).
		Owns(&corev1.Secret{}).
		Watches(&hookbasev1alpha1.WebhookSourceConnection{},
			handler.EnqueueRequestsFromMapFunc(sourceForConnection),
			builder.WithPredicates(connectionStateChanged)).
		Complete(r)
}

// sourceForConnection maps a WebhookSourceConnection to the WebhookSource it connects.
func sourceForConnection(_ context.Context, obj client.Object) []reconcile.Request {
	conn, ok := obj.(*hookbasev1alpha1.WebhookSourceConnection)
	if !ok || conn.Spec.SourceRef == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: conn.Namespace, Name: conn.Spec.SourceRef}}}
}

// connectionStateChanged passes a connection's status changing (connected, pending, failed) and
// its removal, not every status write.
var connectionStateChanged = predicate.Funcs{
	CreateFunc:  func(event.CreateEvent) bool { return false },
	GenericFunc: func(event.GenericEvent) bool { return false },
	DeleteFunc:  func(event.DeleteEvent) bool { return true },
	UpdateFunc: func(e event.UpdateEvent) bool {
		oldConn, okOld := e.ObjectOld.(*hookbasev1alpha1.WebhookSourceConnection)
		newConn, okNew := e.ObjectNew.(*hookbasev1alpha1.WebhookSourceConnection)
		return okOld && okNew && oldConn.Status.Status != newConn.Status.Status
	},
}
