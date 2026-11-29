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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// WebhookSourceConnectionReconciler reconciles WebhookSourceConnection objects: a WebhookSource's
// connection to its provider (Stripe, GitHub or Paddle).
//
// The provider key is read from its Secret on every reconcile and goes only into the request
// body of a connect or a key update. It is never logged, and never put in an event, a condition,
// status or an error message: text that comes back from the API passes through redact first.
type WebhookSourceConnectionReconciler struct {
	client.Client
	Scheme        *runtime.Scheme
	ClientManager *hookbase.ClientManager
	// Recorder emits events on the resource; nil records none.
	Recorder     record.EventRecorder
	RequeueAfter time.Duration
}

// +kubebuilder:rbac:groups=hookbase.io,resources=webhooksourceconnections,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=hookbase.io,resources=webhooksourceconnections/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hookbase.io,resources=webhooksourceconnections/finalizers,verbs=update
// +kubebuilder:rbac:groups=hookbase.io,resources=webhooksources,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

const (
	// connectionCredentialKey is the default key read from spec.credentialSecretRef.
	connectionCredentialKey = "credential"
	// credentialSecretIndex indexes connections by the name of their credential Secret, so a
	// change to the Secret reconciles the connections that use it.
	credentialSecretIndex = "spec.credentialSecretRef.name"

	connectionSourceNotReadyRequeue = 10 * time.Second
	connectionPendingRequeue        = 15 * time.Second
	connectionErrorRequeue          = 30 * time.Second
	// connectionOutcomeUnknownRequeue is the wait after a connect or key update whose outcome
	// Hookbase couldn't confirm, before reading the connection again (the SDK's advice).
	connectionOutcomeUnknownRequeue = time.Minute
	// connectionRejectedRequeue is the wait after the API refuses a connect or a key outright.
	// Connects and key updates share a limit of 10 an hour per organization, so a key that will
	// keep failing isn't sent more than twice an hour. A change to the Secret or to the resource
	// (an annotation will do) reconciles at once.
	connectionRejectedRequeue = 30 * time.Minute
)

// connectionCallOpts go on every SDK call this controller makes: no retries inside the SDK, so a
// 429 comes back with its RetryAfter instead of being slept through in a worker, and the requeue
// is the retry.
var connectionCallOpts = []hookbasesdk.RequestOption{hookbasesdk.WithRequestRetries(0)}

// redactor removes the provider key from text that came back from elsewhere (an API error
// message, a connect warning) before it reaches a log, an event or a condition.
type redactor string

func (k redactor) redact(s string) string {
	if k == "" {
		return s
	}
	return strings.ReplaceAll(s, string(k), "[REDACTED]")
}

func (k redactor) err(err error) error {
	return errors.New(k.redact(err.Error()))
}

func (r *WebhookSourceConnectionReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := log.FromContext(ctx)
	start := time.Now()
	defer func() {
		metrics.ReconcileDuration.WithLabelValues("WebhookSourceConnection").Observe(time.Since(start).Seconds())
	}()

	// 1. Fetch CRD
	var conn hookbasev1alpha1.WebhookSourceConnection
	if err := r.Get(ctx, req.NamespacedName, &conn); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// 2. Handle deletion
	if !conn.DeletionTimestamp.IsZero() {
		return r.finalize(ctx, &conn)
	}

	// 3. Add finalizer
	if !controllerutil.ContainsFinalizer(&conn, hookbasev1alpha1.Finalizer) {
		controllerutil.AddFinalizer(&conn, hookbasev1alpha1.Finalizer)
		if err := r.Update(ctx, &conn); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	// 4. Resolve the source, as WebhookRoute resolves its sourceRef
	var source hookbasev1alpha1.WebhookSource
	if err := r.Get(ctx, types.NamespacedName{Namespace: conn.Namespace, Name: conn.Spec.SourceRef}, &source); err != nil {
		if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		return r.fail(ctx, &conn, "SourceNotReady", fmt.Sprintf("WebhookSource %q not found", conn.Spec.SourceRef), connectionSourceNotReadyRequeue)
	}
	if source.Status.SourceID == "" {
		return r.fail(ctx, &conn, "SourceNotReady", fmt.Sprintf("WebhookSource %q is not yet synced (no sourceId)", conn.Spec.SourceRef), connectionSourceNotReadyRequeue)
	}

	// 5. Owned by the source, so deleting the source deletes the connection resource too. Not a
	// controller reference: the WebhookSource controller doesn't manage it.
	if !hasOwnerReference(&conn, source.UID) {
		if err := controllerutil.SetOwnerReference(&source, &conn, r.Scheme); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.Update(ctx, &conn); err != nil {
			return ctrl.Result{}, err
		}
	}

	sdkClient, err := r.ClientManager.GetClient(ctx, conn.Namespace, source.Spec.APIKeyRef)
	if err != nil {
		log.Error(err, "failed to resolve API key")
		return r.fail(ctx, &conn, "APIKeyError", err.Error(), connectionErrorRequeue)
	}

	// 6. Read the provider key. From here on, every message from the API goes through redact.
	credential, credentialVersion, err := r.readCredential(ctx, &conn)
	if err != nil {
		log.Error(err, "failed to read the credential Secret")
		return r.fail(ctx, &conn, "CredentialSecretError", err.Error(), connectionErrorRequeue)
	}
	key := redactor(credential)
	sourceID := source.Status.SourceID
	conn.Status.SourceID = sourceID

	// 7. Always read the connection first: connect only a source that isn't connected.
	remote, err := sdkClient.Sources.GetConnection(ctx, sourceID, connectionCallOpts...)
	if err != nil {
		return r.apiFailure(ctx, &conn, "GetFailed", "read the connection", err, key)
	}

	if remote == nil {
		var result ctrl.Result
		var done bool
		remote, result, done = r.connect(ctx, sdkClient, &conn, &source, credential, credentialVersion, key)
		if done {
			return result, nil
		}
	}

	// 8. Adopt the connection (one made here, or already there)
	if string(remote.Provider) != conn.Spec.Provider {
		return r.fail(ctx, &conn, "ProviderMismatch", fmt.Sprintf(
			"WebhookSource %q is already connected to %s, not %s. Disconnect it before connecting it to %s",
			conn.Spec.SourceRef, remote.Provider, conn.Spec.Provider, conn.Spec.Provider), r.RequeueAfter)
	}
	applyConnectionStatus(&conn.Status, remote)
	if remote.Status == hookbasesdk.ConnectionStatusPending {
		return r.fail(ctx, &conn, "Pending", "Hookbase is connecting the source to its provider", connectionPendingRequeue)
	}

	// 9. Send the key again when the Secret changed
	if credentialVersion != conn.Status.CredentialRefVersion {
		if remote.Status != hookbasesdk.ConnectionStatusCredentialInvalid && credentialMatchesHint(credential, remote.CredentialHint) {
			// The connection already holds this key: adopted, or a change to the Secret that left
			// the key alone. A key the provider refused is sent again, so it is checked again.
			conn.Status.CredentialRefVersion = credentialVersion
		} else {
			updated, err := sdkClient.Sources.UpdateConnection(ctx, sourceID,
				&hookbasesdk.UpdateSourceConnectionParams{Credential: &credential}, connectionCallOpts...)
			if err != nil {
				if isAmbiguous(err) {
					// Not sent again blind: the next reconcile reads the connection and, if the
					// update went through, finds the new key's hint there.
					log.Error(key.err(err), "key update outcome unknown", "sourceId", sourceID)
					return r.fail(ctx, &conn, "CredentialUpdateOutcomeUnknown",
						"Hookbase couldn't confirm the key update; checking the connection again in a minute", connectionOutcomeUnknownRequeue)
				}
				return r.apiFailure(ctx, &conn, "CredentialRejected", "update the connection's key", err, key)
			}
			remote = updated
			conn.Status.CredentialRefVersion = credentialVersion
			r.event(&conn, corev1.EventTypeNormal, "CredentialUpdated",
				fmt.Sprintf("Sent the key in Secret %q to Hookbase (%s)", conn.Spec.CredentialSecretRef.Name, remote.CredentialHint))
			log.Info("updated the connection's key", "sourceId", sourceID, "credentialHint", remote.CredentialHint)
		}
	}

	// 10. Recovery on or off, sent on its own
	if want := conn.Spec.ReconcileEnabled; want != nil && *want != remote.ReconcileEnabled {
		updated, err := sdkClient.Sources.UpdateConnection(ctx, sourceID,
			&hookbasesdk.UpdateSourceConnectionParams{ReconcileEnabled: want}, connectionCallOpts...)
		if err != nil {
			return r.apiFailure(ctx, &conn, "UpdateFailed", "turn recovery on or off", err, key)
		}
		remote = updated
		log.V(1).Info("set recovery", "sourceId", sourceID, "reconcileEnabled", *want)
	}

	// 11. Status
	applyConnectionStatus(&conn.Status, remote)
	now := metav1.Now()
	conn.Status.LastSyncTime = &now
	conn.Status.ObservedGeneration = conn.Generation
	status, reason, msg := connectionReadiness(remote, &conn)
	hookbasev1alpha1.SetCondition(&conn.Status.Conditions, hookbasev1alpha1.ConditionReady,
		status, reason, key.redact(msg), conn.Generation)
	hookbasev1alpha1.SetCondition(&conn.Status.Conditions, hookbasev1alpha1.ConditionSynced,
		metav1.ConditionTrue, "Synced", fmt.Sprintf("Last synced at %s", now.Format(time.RFC3339)), conn.Generation)
	if err := r.Status().Update(ctx, &conn); err != nil {
		return ctrl.Result{}, err
	}

	metrics.ReconcileTotal.WithLabelValues("WebhookSourceConnection", "success").Inc()
	return ctrl.Result{RequeueAfter: r.RequeueAfter}, nil
}

// connect connects the source with one PUT. It returns the connection to adopt, or done with the
// result to return when there is none yet. A PUT whose outcome is unknown (a 5xx, among them
// 503 CONNECT_OUTCOME_UNKNOWN, a timeout or a dropped connection) is never sent again here: the
// provider may already have registered the webhook, so the connection is read back instead, and
// the next reconcile connects again only if it is still missing.
func (r *WebhookSourceConnectionReconciler) connect(ctx context.Context, sdkClient *hookbasesdk.Client,
	conn *hookbasev1alpha1.WebhookSourceConnection, source *hookbasev1alpha1.WebhookSource,
	credential, credentialVersion string, key redactor) (*hookbasesdk.SourceConnection, ctrl.Result, bool) {
	log := log.FromContext(ctx)
	sourceID := source.Status.SourceID

	// The API connects only a source whose provider is the connection's; say so without
	// spending one of the organization's connect attempts.
	sourceProvider := source.Status.Provider
	if sourceProvider == "" {
		sourceProvider = source.Spec.Provider
	}
	if sourceProvider != "" && sourceProvider != conn.Spec.Provider {
		res, _ := r.fail(ctx, conn, "ProviderMismatch", fmt.Sprintf(
			"WebhookSource %q has provider %q; set its spec.provider to %q to connect it to %s",
			conn.Spec.SourceRef, sourceProvider, conn.Spec.Provider, conn.Spec.Provider), connectionErrorRequeue)
		return nil, res, true
	}

	params := &hookbasesdk.ConnectSourceParams{
		Provider:   hookbasesdk.SourceProvider(conn.Spec.Provider),
		Credential: credential,
	}
	for _, e := range conn.Spec.Events {
		params.Events = append(params.Events, string(e))
	}
	if gh := conn.Spec.GitHub; gh != nil {
		if gh.Org != "" {
			org := gh.Org
			params.GitHubOrganization = &org
		} else {
			repo := gh.Owner + "/" + gh.Repo
			params.GitHubRepository = &repo
		}
	}

	result, err := sdkClient.Sources.Connect(ctx, sourceID, params, connectionCallOpts...)
	if err == nil {
		conn.Status.CredentialRefVersion = credentialVersion
		for _, warning := range result.Warnings {
			r.event(conn, corev1.EventTypeWarning, "ConnectWarning", key.redact(warning))
		}
		r.event(conn, corev1.EventTypeNormal, "Connected", fmt.Sprintf("Connected the source to %s", conn.Spec.Provider))
		log.Info("connected source to its provider", "sourceId", sourceID, "provider", conn.Spec.Provider)
		return &result.Connection, ctrl.Result{}, false
	}

	var conflict *hookbasesdk.ConflictError
	switch {
	case isAmbiguous(err):
		log.Error(key.err(err), "connect outcome unknown; reading the connection instead of connecting again", "sourceId", sourceID)
		remote, getErr := sdkClient.Sources.GetConnection(ctx, sourceID, connectionCallOpts...)
		if getErr == nil && remote != nil {
			return remote, ctrl.Result{}, false
		}
		res, _ := r.fail(ctx, conn, "ConnectOutcomeUnknown",
			"Hookbase couldn't confirm whether the connect went through; reading the connection again in a minute before connecting again",
			connectionOutcomeUnknownRequeue)
		return nil, res, true
	case errors.As(err, &conflict):
		// CONNECTION_CONFLICT: another connect is in progress, or one finished in between.
		remote, getErr := sdkClient.Sources.GetConnection(ctx, sourceID, connectionCallOpts...)
		if getErr == nil && remote != nil {
			return remote, ctrl.Result{}, false
		}
		res, _ := r.fail(ctx, conn, "ConnectConflict", key.redact(conflict.Message), connectionPendingRequeue)
		return nil, res, true
	default:
		res, _ := r.apiFailure(ctx, conn, "ConnectFailed", "connect the source", err, key)
		return nil, res, true
	}
}

// finalize disconnects the source when the resource is deleted. Disconnecting leaves the source's
// current settings in place, signing secret included.
func (r *WebhookSourceConnectionReconciler) finalize(ctx context.Context, conn *hookbasev1alpha1.WebhookSourceConnection) (ctrl.Result, error) {
	log := log.FromContext(ctx)
	if !controllerutil.ContainsFinalizer(conn, hookbasev1alpha1.Finalizer) {
		return ctrl.Result{}, nil
	}

	if result, done := r.disconnect(ctx, conn); !done {
		return result, nil
	}

	controllerutil.RemoveFinalizer(conn, hookbasev1alpha1.Finalizer)
	if err := r.Update(ctx, conn); err != nil {
		return ctrl.Result{}, err
	}
	log.Info("removed finalizer", "sourceRef", conn.Spec.SourceRef)
	metrics.ReconcileTotal.WithLabelValues("WebhookSourceConnection", "deleted").Inc()
	return ctrl.Result{}, nil
}

// disconnect calls Disconnect for the connection this resource stands for. done means the
// finalizer can go: disconnected, already gone, or not this resource's to disconnect.
func (r *WebhookSourceConnectionReconciler) disconnect(ctx context.Context, conn *hookbasev1alpha1.WebhookSourceConnection) (ctrl.Result, bool) {
	log := log.FromContext(ctx)

	var source hookbasev1alpha1.WebhookSource
	if err := r.Get(ctx, types.NamespacedName{Namespace: conn.Namespace, Name: conn.Spec.SourceRef}, &source); err != nil {
		if apierrors.IsNotFound(err) {
			// Deleting the source in Hookbase removes its connection, and Hookbase deletes the
			// provider's webhook in the background.
			log.Info("WebhookSource is gone; nothing to disconnect", "sourceRef", conn.Spec.SourceRef)
			return ctrl.Result{}, true
		}
		log.Error(err, "failed to read the WebhookSource")
		return ctrl.Result{RequeueAfter: connectionSourceNotReadyRequeue}, false
	}
	sourceID := source.Status.SourceID
	if sourceID == "" || (conn.Status.SourceID != "" && conn.Status.SourceID != sourceID) {
		// Never synced, or the source this resource connected was replaced.
		return ctrl.Result{}, true
	}

	sdkClient, err := r.ClientManager.GetClient(ctx, conn.Namespace, source.Spec.APIKeyRef)
	if err != nil {
		log.Error(err, "failed to resolve API key")
		return ctrl.Result{RequeueAfter: connectionErrorRequeue}, false
	}

	remote, err := sdkClient.Sources.GetConnection(ctx, sourceID, connectionCallOpts...)
	var notFound *hookbasesdk.NotFoundError
	switch {
	case errors.As(err, &notFound):
		return ctrl.Result{}, true // the source is gone in Hookbase
	case err != nil:
		log.Error(err, "failed to read the connection before disconnecting", "sourceId", sourceID)
		return disconnectRetry(err), false
	case remote == nil:
		return ctrl.Result{}, true
	case string(remote.Provider) != conn.Spec.Provider:
		// Not the connection this resource stands for.
		return ctrl.Result{}, true
	}

	result, err := sdkClient.Sources.Disconnect(ctx, sourceID, connectionCallOpts...)
	if err != nil {
		var conflict *hookbasesdk.ConflictError
		switch {
		case errors.As(err, &notFound):
			return ctrl.Result{}, true // disconnected in between
		case errors.As(err, &conflict):
			// A connect is in progress; disconnect once it has finished.
			log.Info("connect in progress; disconnecting once it finishes", "sourceId", sourceID)
			return ctrl.Result{RequeueAfter: connectionPendingRequeue}, false
		default:
			log.Error(err, "failed to disconnect the source", "sourceId", sourceID)
			r.event(conn, corev1.EventTypeWarning, "DisconnectFailed", err.Error())
			return disconnectRetry(err), false
		}
	}

	if result.RemoteRemoved {
		r.event(conn, corev1.EventTypeNormal, "Disconnected",
			fmt.Sprintf("Disconnected the source from %s and deleted the webhook Hookbase registered there", conn.Spec.Provider))
	} else {
		msg := fmt.Sprintf("Disconnected the source from %s, but Hookbase could not delete the webhook it registered there", conn.Spec.Provider)
		if result.Message != nil && *result.Message != "" {
			msg += ": " + *result.Message
		}
		if result.Retrying {
			msg += ". Hookbase keeps trying to delete it"
		} else {
			msg += ". Delete it in the provider's dashboard"
		}
		r.event(conn, corev1.EventTypeWarning, "DisconnectIncomplete", msg)
	}
	log.Info("disconnected source", "sourceId", sourceID, "remoteRemoved", result.RemoteRemoved, "retrying", result.Retrying)
	return ctrl.Result{}, true
}

func disconnectRetry(err error) ctrl.Result {
	var rateLimited *hookbasesdk.RateLimitError
	if errors.As(err, &rateLimited) {
		return ctrl.Result{RequeueAfter: retryAfter(rateLimited)}
	}
	return ctrl.Result{RequeueAfter: connectionSourceNotReadyRequeue}
}

// apiFailure reports a failed API call on the Ready condition and picks the requeue: RetryAfter
// for a 429, a minute for an unknown outcome, connectionRejectedRequeue for a 400, 403 or 422
// (sending the same thing again gets the same answer), and connectionErrorRequeue otherwise. A
// 404 means the source is gone in Hookbase; the WebhookSource controller recreates it.
func (r *WebhookSourceConnectionReconciler) apiFailure(ctx context.Context, conn *hookbasev1alpha1.WebhookSourceConnection,
	reason, action string, err error, key redactor) (ctrl.Result, error) {
	safe := key.err(err)
	log.FromContext(ctx).Error(safe, "failed to "+action, "sourceId", conn.Status.SourceID)

	var (
		rateLimited *hookbasesdk.RateLimitError
		notFound    *hookbasesdk.NotFoundError
		validation  *hookbasesdk.ValidationError
		forbidden   *hookbasesdk.ForbiddenError
	)
	switch {
	case errors.As(err, &rateLimited):
		wait := retryAfter(rateLimited)
		return r.fail(ctx, conn, "RateLimited", fmt.Sprintf("Failed to %s: %s; trying again in %s", action, safe, wait), wait)
	case errors.As(err, &notFound):
		return r.fail(ctx, conn, "SourceNotReady", fmt.Sprintf("Failed to %s: %s", action, safe), connectionSourceNotReadyRequeue)
	case isAmbiguous(err):
		return r.fail(ctx, conn, reason, fmt.Sprintf("Failed to %s: %s", action, safe), connectionErrorRequeue)
	case errors.As(err, &validation), errors.As(err, &forbidden):
		return r.fail(ctx, conn, reason, fmt.Sprintf("Failed to %s: %s", action, safe), connectionRejectedRequeue)
	default:
		return r.fail(ctx, conn, reason, fmt.Sprintf("Failed to %s: %s", action, safe), connectionErrorRequeue)
	}
}

// fail sets Ready to False with the reason and message, writes status, and requeues after wait.
// The message must already be free of the key.
func (r *WebhookSourceConnectionReconciler) fail(ctx context.Context, conn *hookbasev1alpha1.WebhookSourceConnection,
	reason, message string, wait time.Duration) (ctrl.Result, error) {
	hookbasev1alpha1.SetCondition(&conn.Status.Conditions, hookbasev1alpha1.ConditionReady,
		metav1.ConditionFalse, reason, message, conn.Generation)
	conn.Status.ObservedGeneration = conn.Generation
	if err := r.Status().Update(ctx, conn); err != nil {
		log.FromContext(ctx).Error(err, "failed to update status")
	}
	metrics.ReconcileTotal.WithLabelValues("WebhookSourceConnection", "error").Inc()
	return ctrl.Result{RequeueAfter: wait}, nil
}

func (r *WebhookSourceConnectionReconciler) event(conn *hookbasev1alpha1.WebhookSourceConnection, eventType, reason, message string) {
	if r.Recorder != nil {
		r.Recorder.Event(conn, eventType, reason, message)
	}
}

// readCredential reads the provider key from spec.credentialSecretRef, trimmed of surrounding
// whitespace (a Secret made from a file often ends in a newline). It returns the key and the
// Secret's resourceVersion. Errors name the Secret and key, never the value.
func (r *WebhookSourceConnectionReconciler) readCredential(ctx context.Context, conn *hookbasev1alpha1.WebhookSourceConnection) (string, string, error) {
	ref := conn.Spec.CredentialSecretRef
	key := ref.Key
	if key == "" {
		key = connectionCredentialKey
	}
	var secret corev1.Secret
	if err := r.Get(ctx, types.NamespacedName{Namespace: conn.Namespace, Name: ref.Name}, &secret); err != nil {
		return "", "", fmt.Errorf("failed to get Secret %s/%s: %w", conn.Namespace, ref.Name, err)
	}
	value := strings.TrimSpace(string(secret.Data[key]))
	if value == "" {
		return "", "", fmt.Errorf("Secret %s/%s has no value under key %q", conn.Namespace, ref.Name, key)
	}
	return value, secret.ResourceVersion, nil
}

// applyConnectionStatus copies the API's view of the connection into status.
func applyConnectionStatus(status *hookbasev1alpha1.WebhookSourceConnectionStatus, remote *hookbasesdk.SourceConnection) {
	status.Status = string(remote.Status)
	status.Environment = remote.Environment
	status.CredentialHint = remote.CredentialHint
	status.AccountLabel = ""
	if remote.AccountLabel != nil {
		status.AccountLabel = *remote.AccountLabel
	}
	status.RemoteID = ""
	if remote.RemoteID != nil {
		status.RemoteID = *remote.RemoteID
	}
}

// connectionReadiness maps the connection's status onto the Ready condition.
func connectionReadiness(remote *hookbasesdk.SourceConnection, conn *hookbasev1alpha1.WebhookSourceConnection) (metav1.ConditionStatus, string, string) {
	label := string(remote.Provider)
	if remote.AccountLabel != nil && *remote.AccountLabel != "" {
		label = *remote.AccountLabel
	}
	lastError := ""
	if remote.LastError != nil && *remote.LastError != "" {
		lastError = ": " + *remote.LastError
	}
	switch remote.Status {
	case hookbasesdk.ConnectionStatusActive:
		return metav1.ConditionTrue, "Connected", fmt.Sprintf("Connected to %s", label)
	case hookbasesdk.ConnectionStatusError:
		return metav1.ConditionFalse, "RecoveryFailed", fmt.Sprintf(
			"Connected to %s, but the last recovery run failed%s", label, lastError)
	case hookbasesdk.ConnectionStatusCredentialInvalid:
		return metav1.ConditionFalse, "CredentialInvalid", fmt.Sprintf(
			"%s refused the stored key (%s)%s. Put a working key in Secret %q; any change to the Secret sends its key again",
			label, remote.CredentialHint, lastError, conn.Spec.CredentialSecretRef.Name)
	default:
		return metav1.ConditionUnknown, "UnknownStatus", fmt.Sprintf("The connection's status is %q", remote.Status)
	}
}

// credentialMatchesHint reports whether the key fits the connection's hint: the provider prefix,
// "…", and the last 4 characters ("rk_live_…a1b2").
func credentialMatchesHint(credential, hint string) bool {
	prefix, last4, ok := strings.Cut(hint, "…")
	if !ok || prefix == "" || len(last4) != 4 || len(credential) < len(prefix)+len(last4) {
		return false
	}
	return strings.HasPrefix(credential, prefix) && strings.HasSuffix(credential, last4)
}

// isAmbiguous reports a failure that leaves unknown whether the API acted: a 5xx (503
// CONNECT_OUTCOME_UNKNOWN among them), a timeout or a network error.
func isAmbiguous(err error) bool {
	var (
		timeout *hookbasesdk.TimeoutError
		network *hookbasesdk.NetworkError
		apiErr  *hookbasesdk.APIError
	)
	switch {
	case errors.As(err, &timeout), errors.As(err, &network):
		return true
	case errors.As(err, &apiErr):
		return apiErr.Status >= 500
	}
	return false
}

func retryAfter(err *hookbasesdk.RateLimitError) time.Duration {
	if err.RetryAfter > 0 {
		return time.Duration(err.RetryAfter) * time.Second
	}
	return time.Minute
}

func hasOwnerReference(obj metav1.Object, uid types.UID) bool {
	for _, ref := range obj.GetOwnerReferences() {
		if ref.UID == uid {
			return true
		}
	}
	return false
}

// connectionsForSecret maps a Secret to the connections whose key it holds.
func (r *WebhookSourceConnectionReconciler) connectionsForSecret(ctx context.Context, obj client.Object) []reconcile.Request {
	var list hookbasev1alpha1.WebhookSourceConnectionList
	if err := r.List(ctx, &list, client.InNamespace(obj.GetNamespace()),
		client.MatchingFields{credentialSecretIndex: obj.GetName()}); err != nil {
		log.FromContext(ctx).Error(err, "failed to list connections for a Secret", "secret", obj.GetName())
		return nil
	}
	requests := make([]reconcile.Request, 0, len(list.Items))
	for _, item := range list.Items {
		requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: item.Namespace, Name: item.Name}})
	}
	return requests
}

func indexCredentialSecret(obj client.Object) []string {
	conn, ok := obj.(*hookbasev1alpha1.WebhookSourceConnection)
	if !ok || conn.Spec.CredentialSecretRef.Name == "" {
		return nil
	}
	return []string{conn.Spec.CredentialSecretRef.Name}
}

// SetupWithManager sets up the controller with the Manager. Status writes don't reconcile again
// (each reconcile calls the API); spec changes, annotation changes (to retry by hand) and changes
// to the credential Secret do.
func (r *WebhookSourceConnectionReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &hookbasev1alpha1.WebhookSourceConnection{},
		credentialSecretIndex, indexCredentialSecret); err != nil {
		return err
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&hookbasev1alpha1.WebhookSourceConnection{}, builder.WithPredicates(
			predicate.Or(predicate.GenerationChangedPredicate{}, predicate.AnnotationChangedPredicate{}))).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.connectionsForSecret)).
		Complete(r)
}
