package controller

import (
	"context"
	"errors"
	"fmt"
	"time"

	hookbasesdk "github.com/HookbaseApp/hookbase-go"
	hookbasev1alpha1 "github.com/hookbase/hookbase-operator/api/v1alpha1"
	"github.com/hookbase/hookbase-operator/internal/hookbase"
	"github.com/hookbase/hookbase-operator/internal/metrics"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

type WebhookDestinationReconciler struct {
	client.Client
	Scheme        *runtime.Scheme
	ClientManager *hookbase.ClientManager
	RequeueAfter  time.Duration
}

func (r *WebhookDestinationReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := log.FromContext(ctx)
	start := time.Now()
	defer func() {
		metrics.ReconcileDuration.WithLabelValues("WebhookDestination").Observe(time.Since(start).Seconds())
	}()

	var dest hookbasev1alpha1.WebhookDestination
	if err := r.Get(ctx, req.NamespacedName, &dest); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	sdkClient, err := r.ClientManager.GetClient(ctx, dest.Namespace, dest.Spec.APIKeyRef)
	if err != nil {
		hookbasev1alpha1.SetCondition(&dest.Status.Conditions, hookbasev1alpha1.ConditionReady,
			metav1.ConditionFalse, "APIKeyError", err.Error(), dest.Generation)
		_ = r.Status().Update(ctx, &dest)
		metrics.ReconcileTotal.WithLabelValues("WebhookDestination", "error").Inc()
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}

	// Handle deletion
	if !dest.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(&dest, hookbasev1alpha1.Finalizer) {
			if dest.Status.DestinationID != "" {
				if err := sdkClient.Destinations.Delete(ctx, dest.Status.DestinationID); err != nil {
					var notFound *hookbasesdk.NotFoundError
					if !errors.As(err, &notFound) {
						log.Error(err, "failed to delete destination from Hookbase API")
						return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
					}
				}
			}
			controllerutil.RemoveFinalizer(&dest, hookbasev1alpha1.Finalizer)
			if err := r.Update(ctx, &dest); err != nil {
				return ctrl.Result{}, err
			}
		}
		metrics.ReconcileTotal.WithLabelValues("WebhookDestination", "deleted").Inc()
		return ctrl.Result{}, nil
	}

	// Add finalizer
	if !controllerutil.ContainsFinalizer(&dest, hookbasev1alpha1.Finalizer) {
		controllerutil.AddFinalizer(&dest, hookbasev1alpha1.Finalizer)
		if err := r.Update(ctx, &dest); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	// Resolve auth config from Secret if needed
	authConfig := map[string]interface{}{}
	if dest.Spec.AuthSecretRef != nil && dest.Spec.AuthType != "" && dest.Spec.AuthType != "none" {
		authConfig, err = r.resolveAuthConfig(ctx, dest.Namespace, dest.Spec.AuthSecretRef, dest.Spec.AuthType)
		if err != nil {
			hookbasev1alpha1.SetCondition(&dest.Status.Conditions, hookbasev1alpha1.ConditionReady,
				metav1.ConditionFalse, "AuthSecretError", err.Error(), dest.Generation)
			_ = r.Status().Update(ctx, &dest)
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
	}

	method := hookbasesdk.HTTPMethod(dest.Spec.Method)
	if method == "" {
		method = hookbasesdk.HTTPPost
	}
	authType := hookbasesdk.AuthType(dest.Spec.AuthType)

	// The destination's config: a bridge's comes from spec.bridge; a queue or storage
	// destination's from the Secret configSecretRef names. An http destination has none.
	destType := destinationType(&dest.Spec)
	var config interface{}
	switch {
	case destType == destinationTypeBridge:
		if dest.Spec.Bridge == nil {
			hookbasev1alpha1.SetCondition(&dest.Status.Conditions, hookbasev1alpha1.ConditionReady,
				metav1.ConditionFalse, "InvalidSpec", "spec.bridge is required for bridge destinations", dest.Generation)
			_ = r.Status().Update(ctx, &dest)
			metrics.ReconcileTotal.WithLabelValues("WebhookDestination", "error").Inc()
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		config = toSDKBridgeConfig(dest.Spec.Bridge)
	case destType != destinationTypeHTTP && dest.Spec.ConfigSecretRef != nil:
		secretConfig, err := r.resolveWarehouseConfig(ctx, dest.Namespace, dest.Spec.ConfigSecretRef)
		if err != nil {
			hookbasev1alpha1.SetCondition(&dest.Status.Conditions, hookbasev1alpha1.ConditionReady,
				metav1.ConditionFalse, "ConfigSecretError", err.Error(), dest.Generation)
			_ = r.Status().Update(ctx, &dest)
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		config = secretConfig
	}

	// Convert field mappings
	var sdkFieldMappings []hookbasesdk.FieldMapping
	if len(dest.Spec.FieldMapping) > 0 {
		sdkFieldMappings = toSDKFieldMappings(dest.Spec.FieldMapping)
	}

	sdkThrottle := toSDKThrottle(dest.Spec.Throttle)

	if dest.Status.DestinationID == "" {
		// CREATE
		params := &hookbasesdk.CreateDestinationParams{
			Name:               dest.Spec.Name,
			URL:                dest.Spec.URL,
			Method:             &method,
			Headers:            dest.Spec.Headers,
			AuthConfig:         authConfig,
			TimeoutMs:          dest.Spec.TimeoutMs,
			Throttle:           sdkThrottle,
			UseStaticIP:        dest.Spec.UseStaticIP,
			BatchSize:          dest.Spec.BatchSize,
			BatchWindowSeconds: dest.Spec.BatchWindowSeconds,
			Config:             config,
		}
		// The create schema has no "" for authType (a 400), unlike update, where "" clears it.
		if authType != "" {
			params.AuthType = &authType
		}
		if dest.Spec.Slug != "" {
			params.Slug = &dest.Spec.Slug
		}
		if destType != destinationTypeHTTP {
			dt := hookbasesdk.DestinationType(destType)
			params.Type = &dt
		}
		if len(sdkFieldMappings) > 0 {
			params.FieldMapping = sdkFieldMappings
		}
		// Purpose is sent on create only: it can't change afterwards, and the CRD refuses a change.
		if dest.Spec.Purpose != "" {
			purpose := hookbasesdk.DestinationPurpose(dest.Spec.Purpose)
			params.Purpose = &purpose
		}

		apiDest, err := sdkClient.Destinations.Create(ctx, params)
		if err != nil {
			log.Error(err, "failed to create destination")
			return r.apiFailure(ctx, &dest, "CreateFailed", "create", err)
		}
		dest.Status.DestinationID = apiDest.ID
		dest.Status.HasSigningSecret = apiDest.HasSigningSecret
		dest.Status.Purpose = destinationPurpose(apiDest)
		log.Info("created destination", "destinationId", apiDest.ID)

		// An http destination's signing secret is in the create response only. Keep it in the
		// operator-owned Secret; if that fails, a later reconcile reads it back through
		// reveal-secret.
		if apiDest.SigningSecret != "" {
			if err := r.ownedSecret(&dest).store(ctx, ownedSecretKeySigningSecret, apiDest.SigningSecret); err != nil {
				log.Error(err, "failed to store signing secret")
			}
		} else {
			r.backfillOwnedSecret(ctx, sdkClient, &dest, apiDest)
		}
	} else {
		// UPDATE
		params := &hookbasesdk.UpdateDestinationParams{
			Name:               &dest.Spec.Name,
			URL:                &dest.Spec.URL,
			Method:             &method,
			Headers:            dest.Spec.Headers,
			AuthType:           &authType,
			AuthConfig:         authConfig,
			TimeoutMs:          dest.Spec.TimeoutMs,
			Throttle:           sdkThrottle,
			UseStaticIP:        dest.Spec.UseStaticIP,
			BatchSize:          dest.Spec.BatchSize,
			BatchWindowSeconds: dest.Spec.BatchWindowSeconds,
			Config:             config,
		}
		if len(sdkFieldMappings) > 0 {
			params.FieldMapping = sdkFieldMappings
		}

		if err := sdkClient.Destinations.Update(ctx, dest.Status.DestinationID, params); err != nil {
			var notFound *hookbasesdk.NotFoundError
			if errors.As(err, &notFound) {
				dest.Status.DestinationID = ""
				dest.Status.HasSigningSecret = false
				_ = r.Status().Update(ctx, &dest)
				return ctrl.Result{Requeue: true}, nil
			}
			log.Error(err, "failed to update destination", "destinationId", dest.Status.DestinationID)
			return r.apiFailure(ctx, &dest, "UpdateFailed", "update", err)
		}

		// PATCH answers {success: true}, so an http destination is read back for hasSigningSecret
		// and its purpose (one GET per reconcile). Only http destinations sign, and only they can
		// be shadow destinations, so the others skip it.
		if destType == destinationTypeHTTP {
			got, err := sdkClient.Destinations.Get(ctx, dest.Status.DestinationID)
			if err != nil {
				log.Error(err, "failed to read destination back after update", "destinationId", dest.Status.DestinationID)
			} else {
				dest.Status.HasSigningSecret = got.HasSigningSecret
				dest.Status.Purpose = destinationPurpose(got)
				r.backfillOwnedSecret(ctx, sdkClient, &dest, got)
			}
		} else {
			dest.Status.HasSigningSecret = false
			dest.Status.Purpose = string(hookbasesdk.DestinationPurposeLive)
		}
	}

	now := metav1.Now()
	dest.Status.LastSyncTime = &now
	dest.Status.ObservedGeneration = dest.Generation
	hookbasev1alpha1.SetCondition(&dest.Status.Conditions, hookbasev1alpha1.ConditionReady,
		metav1.ConditionTrue, "Synced", "Destination is synced", dest.Generation)
	hookbasev1alpha1.SetCondition(&dest.Status.Conditions, hookbasev1alpha1.ConditionSynced,
		metav1.ConditionTrue, "Synced", fmt.Sprintf("Last synced at %s", now.Format(time.RFC3339)), dest.Generation)

	_ = r.Status().Update(ctx, &dest)
	metrics.ReconcileTotal.WithLabelValues("WebhookDestination", "success").Inc()
	return ctrl.Result{RequeueAfter: r.RequeueAfter}, nil
}

const (
	destinationTypeHTTP   = "http"
	destinationTypeBridge = "bridge"
)

// apiFailure reports a failed create or update on the Ready condition and requeues (see the
// package-level apiFailure): a refusal such as 403 FEATURE_DISABLED or 400
// SHADOW_DESTINATION_HTTP_ONLY isn't sent again before the requeue.
func (r *WebhookDestinationReconciler) apiFailure(ctx context.Context, dest *hookbasev1alpha1.WebhookDestination, reason, action string, err error) (ctrl.Result, error) {
	detail, wait := apiFailure(err)
	hookbasev1alpha1.SetCondition(&dest.Status.Conditions, hookbasev1alpha1.ConditionReady,
		metav1.ConditionFalse, reason, fmt.Sprintf("Failed to %s the destination: %s", action, detail), dest.Generation)
	_ = r.Status().Update(ctx, dest)
	metrics.ReconcileTotal.WithLabelValues("WebhookDestination", "error").Inc()
	return ctrl.Result{RequeueAfter: wait}, nil
}

// destinationPurpose is the destination's purpose as Hookbase reports it. An API older than shadow
// traffic sends none, which means live; an unknown purpose is kept as is.
func destinationPurpose(apiDest *hookbasesdk.Destination) string {
	if apiDest.Purpose == "" {
		return string(hookbasesdk.DestinationPurposeLive)
	}
	return string(apiDest.Purpose)
}

// destinationType returns spec.type, or http when it is unset.
func destinationType(spec *hookbasev1alpha1.WebhookDestinationSpec) string {
	if spec.Type == "" {
		return destinationTypeHTTP
	}
	return spec.Type
}

// toSDKBridgeConfig maps spec.bridge onto the API's bridge config. Unset fields are omitted, which
// the API requires for the ones that do not belong to the chosen eventTypeSource.
func toSDKBridgeConfig(spec *hookbasev1alpha1.BridgeSpec) *hookbasesdk.BridgeConfig {
	config := &hookbasesdk.BridgeConfig{
		EventTypeSource:        hookbasesdk.BridgeEventTypeSource(spec.EventTypeSource),
		EventType:              spec.EventType,
		EventTypeField:         spec.EventTypeField,
		EventTypePrefix:        spec.EventTypePrefix,
		AllowUnverifiedSources: spec.AllowUnverifiedSources,
	}
	if spec.ApplicationID != "" {
		config.ApplicationID = &spec.ApplicationID
	}
	return config
}

// ownedSecret is the operator-owned Secret "<name>-signing-secret" holding an http destination's
// signing secret.
func (r *WebhookDestinationReconciler) ownedSecret(dest *hookbasev1alpha1.WebhookDestination) ownedSecret {
	return ownedSecret{
		c:      r.Client,
		scheme: r.Scheme,
		owner:  dest,
		kind:   "WebhookDestination",
		labels: map[string]string{"hookbase.io/destination": dest.Name},
	}
}

// backfillOwnedSecret copies a destination's signing secret into the operator-owned Secret when
// the Secret lacks it: a destination created by an operator that did not store it, a Secret
// deleted by hand, or a store that failed after create. It reads the secret through reveal-secret
// only then, never on a reconcile that finds it already stored. A Secret of that name the
// destination does not control is left alone. Failures are logged, not returned.
func (r *WebhookDestinationReconciler) backfillOwnedSecret(ctx context.Context, sdkClient *hookbasesdk.Client, dest *hookbasev1alpha1.WebhookDestination, apiDest *hookbasesdk.Destination) {
	if !apiDest.HasSigningSecret {
		return
	}
	log := log.FromContext(ctx)
	owned := r.ownedSecret(dest)
	data, found, ours, err := owned.read(ctx)
	if err != nil {
		log.Error(err, "failed to read operator-owned Secret")
		return
	}
	if found && !ours {
		log.Info("not storing the signing secret: a Secret with the operator-owned name exists and this destination does not control it",
			"secret", owned.name())
		return
	}
	if len(data[ownedSecretKeySigningSecret]) > 0 {
		return
	}
	revealed, err := sdkClient.Destinations.RevealSecret(ctx, apiDest.ID)
	if err != nil {
		log.Error(err, "failed to reveal signing secret for backfill", "destinationId", apiDest.ID)
		return
	}
	if revealed.SigningSecret == "" {
		return
	}
	if err := owned.store(ctx, ownedSecretKeySigningSecret, revealed.SigningSecret); err != nil {
		log.Error(err, "failed to store signing secret")
	}
}

func (r *WebhookDestinationReconciler) resolveAuthConfig(ctx context.Context, namespace string, ref *hookbasev1alpha1.SecretKeyRef, authType string) (map[string]interface{}, error) {
	var secret corev1.Secret
	if err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: ref.Name}, &secret); err != nil {
		return nil, fmt.Errorf("failed to get auth secret %s: %w", ref.Name, err)
	}

	config := map[string]interface{}{}
	switch authType {
	case "bearer":
		if token, ok := secret.Data["token"]; ok {
			config["token"] = string(token)
		}
	case "basic":
		if user, ok := secret.Data["username"]; ok {
			config["username"] = string(user)
		}
		if pass, ok := secret.Data["password"]; ok {
			config["password"] = string(pass)
		}
	case "api_key":
		if name, ok := secret.Data["headerName"]; ok {
			config["headerName"] = string(name)
		}
		if val, ok := secret.Data["headerValue"]; ok {
			config["headerValue"] = string(val)
		}
	case "custom_header":
		if name, ok := secret.Data["headerName"]; ok {
			config["headerName"] = string(name)
		}
		if val, ok := secret.Data["headerValue"]; ok {
			config["headerValue"] = string(val)
		}
	}
	return config, nil
}

func (r *WebhookDestinationReconciler) resolveWarehouseConfig(ctx context.Context, namespace string, ref *hookbasev1alpha1.SecretKeyRef) (map[string]interface{}, error) {
	var secret corev1.Secret
	if err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: ref.Name}, &secret); err != nil {
		return nil, fmt.Errorf("failed to get config secret %s: %w", ref.Name, err)
	}

	config := make(map[string]interface{}, len(secret.Data))
	for k, v := range secret.Data {
		config[k] = string(v)
	}
	return config, nil
}

func toSDKFieldMappings(specs []hookbasev1alpha1.FieldMappingSpec) []hookbasesdk.FieldMapping {
	mappings := make([]hookbasesdk.FieldMapping, len(specs))
	for i, s := range specs {
		mappings[i] = hookbasesdk.FieldMapping{
			Source:  s.Source,
			Target:  s.Target,
			Type:    s.Type,
			Default: s.Default,
		}
	}
	return mappings
}

func toSDKThrottle(spec *hookbasev1alpha1.ThrottleSpec) *hookbasesdk.Throttle {
	if spec == nil {
		return nil
	}
	mode := spec.Mode
	if mode == "" {
		mode = "off"
	}
	throttle := &hookbasesdk.Throttle{
		Mode:           mode,
		RateLimit:      spec.RateLimit,
		MaxConcurrency: spec.MaxConcurrency,
		QueueLimit:     spec.QueueLimit,
	}
	if spec.RateUnit != "" {
		throttle.RateUnit = &spec.RateUnit
	}
	return throttle
}

func (r *WebhookDestinationReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&hookbasev1alpha1.WebhookDestination{}).
		Owns(&corev1.Secret{}).
		Complete(r)
}
