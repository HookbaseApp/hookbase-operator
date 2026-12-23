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
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

type WebhookFilterReconciler struct {
	client.Client
	Scheme        *runtime.Scheme
	ClientManager *hookbase.ClientManager
	RequeueAfter  time.Duration
}

func (r *WebhookFilterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := log.FromContext(ctx)
	start := time.Now()
	defer func() {
		metrics.ReconcileDuration.WithLabelValues("WebhookFilter").Observe(time.Since(start).Seconds())
	}()

	var filter hookbasev1alpha1.WebhookFilter
	if err := r.Get(ctx, req.NamespacedName, &filter); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	sdkClient, err := r.ClientManager.GetClient(ctx, filter.Namespace, filter.Spec.APIKeyRef)
	if err != nil {
		hookbasev1alpha1.SetCondition(&filter.Status.Conditions, hookbasev1alpha1.ConditionReady,
			metav1.ConditionFalse, "APIKeyError", err.Error(), filter.Generation)
		_ = r.Status().Update(ctx, &filter)
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}

	if !filter.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(&filter, hookbasev1alpha1.Finalizer) {
			if filter.Status.FilterID != "" {
				if err := sdkClient.Filters.Delete(ctx, filter.Status.FilterID); err != nil {
					var notFound *hookbasesdk.NotFoundError
					if !errors.As(err, &notFound) {
						return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
					}
				}
			}
			controllerutil.RemoveFinalizer(&filter, hookbasev1alpha1.Finalizer)
			return ctrl.Result{}, r.Update(ctx, &filter)
		}
		return ctrl.Result{}, nil
	}

	if !controllerutil.ContainsFinalizer(&filter, hookbasev1alpha1.Finalizer) {
		controllerutil.AddFinalizer(&filter, hookbasev1alpha1.Finalizer)
		if err := r.Update(ctx, &filter); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	// Convert conditions
	var conditions []hookbasesdk.FilterCondition
	for _, c := range filter.Spec.Conditions {
		conditions = append(conditions, hookbasesdk.FilterCondition{
			Field:    c.Field,
			Operator: c.Operator,
			Value:    c.Value,
		})
	}

	// spec.isActive unset means on: the CRD defaults it to true, and a resource written while an
	// older CRD (without the field) was installed has none.
	active := filter.Spec.IsActive == nil || *filter.Spec.IsActive

	if filter.Status.FilterID == "" {
		params := &hookbasesdk.CreateFilterParams{
			Name:       filter.Spec.Name,
			Conditions: conditions,
		}
		if filter.Spec.Slug != "" {
			params.Slug = &filter.Spec.Slug
		}
		if filter.Spec.Description != "" {
			params.Description = &filter.Spec.Description
		}
		if filter.Spec.Logic != "" {
			params.Logic = &filter.Spec.Logic
		}

		apiFilter, err := sdkClient.Filters.Create(ctx, params)
		if err != nil {
			log.Error(err, "failed to create filter")
			return r.apiFailure(ctx, &filter, "CreateFailed", "create", active, err)
		}
		filter.Status.FilterID = apiFilter.ID
		log.Info("created filter", "filterId", apiFilter.ID)

		// Hookbase creates every filter on and refuses isActive false on create, so a filter whose
		// spec says off is turned off with a second request. Whether to send it rests on the spec
		// alone; the create reply's isActive is not read.
		if !active {
			off := false
			if err := sdkClient.Filters.Update(ctx, apiFilter.ID, &hookbasesdk.UpdateFilterParams{IsActive: &off}); err != nil {
				return r.turnOffFailed(ctx, &filter, err)
			}
			log.Info("turned off new filter", "filterId", apiFilter.ID)
		}
	} else {
		// isActive goes with every update, so a filter turned on or off outside the cluster is put
		// back to the spec's setting.
		params := &hookbasesdk.UpdateFilterParams{
			Name:       &filter.Spec.Name,
			Conditions: conditions,
			IsActive:   &active,
		}
		if filter.Spec.Description != "" {
			params.Description = &filter.Spec.Description
		}
		if filter.Spec.Logic != "" {
			params.Logic = &filter.Spec.Logic
		}

		if err := sdkClient.Filters.Update(ctx, filter.Status.FilterID, params); err != nil {
			var notFound *hookbasesdk.NotFoundError
			if errors.As(err, &notFound) {
				filter.Status.FilterID = ""
				_ = r.Status().Update(ctx, &filter)
				return ctrl.Result{Requeue: true}, nil
			}
			log.Error(err, "failed to update filter", "filterId", filter.Status.FilterID)
			return r.apiFailure(ctx, &filter, "UpdateFailed", "update", active, err)
		}
	}

	now := metav1.Now()
	filter.Status.LastSyncTime = &now
	filter.Status.ObservedGeneration = filter.Generation
	hookbasev1alpha1.SetCondition(&filter.Status.Conditions, hookbasev1alpha1.ConditionReady,
		metav1.ConditionTrue, "Synced", "Filter is synced", filter.Generation)
	_ = r.Status().Update(ctx, &filter)
	metrics.ReconcileTotal.WithLabelValues("WebhookFilter", "success").Inc()
	return ctrl.Result{RequeueAfter: r.RequeueAfter}, nil
}

// codeRegexUnsafe is the API's code for a regex condition it won't run: one that can backtrack
// without bound.
const codeRegexUnsafe = "REGEX_UNSAFE"

// apiFailure reports a failed create or update on the Ready condition and requeues (see the
// package-level apiFailure). Conditions Hookbase refuses get their own reason, ConditionsRejected,
// and a message saying to change spec.conditions: any 400 to an update (every update sends the
// conditions, and the CRD's enum covers logic), and a 400 REGEX_UNSAFE to a create. A refused
// update changes nothing, so a filter that is off stays off.
func (r *WebhookFilterReconciler) apiFailure(ctx context.Context, filter *hookbasev1alpha1.WebhookFilter, reason, action string, active bool, err error) (ctrl.Result, error) {
	detail, wait := apiFailure(err)
	message := fmt.Sprintf("Failed to %s the filter: %s", action, detail)
	var validation *hookbasesdk.ValidationError
	if errors.As(err, &validation) && (action == "update" || validation.Code == codeRegexUnsafe) {
		reason = "ConditionsRejected"
		switch {
		case action == "create":
			message = fmt.Sprintf("Hookbase refused the filter's conditions, so the filter was not created. "+
				"Change spec.conditions. %s", detail)
		case active:
			message = fmt.Sprintf("Hookbase refused the filter's conditions, so the update was not applied: a filter "+
				"that is off stays off, since Hookbase turns one on only with conditions that pass its checks. "+
				"Change spec.conditions. %s", detail)
		default:
			message = fmt.Sprintf("Hookbase refused the filter's conditions, so the update was not applied: the "+
				"filter keeps its current conditions and stays on or off as it is. Change spec.conditions. %s", detail)
		}
	}
	hookbasev1alpha1.SetCondition(&filter.Status.Conditions, hookbasev1alpha1.ConditionReady,
		metav1.ConditionFalse, reason, message, filter.Generation)
	_ = r.Status().Update(ctx, filter)
	metrics.ReconcileTotal.WithLabelValues("WebhookFilter", "error").Inc()
	return ctrl.Result{RequeueAfter: wait}, nil
}

// turnOffFailed handles a filter that was created but could not be turned off: it exists, and it is
// on. Its ID is written to status so the next reconcile updates it, which turns it off, instead of
// creating a second filter. The error is returned so the reconcile is retried.
func (r *WebhookFilterReconciler) turnOffFailed(ctx context.Context, filter *hookbasev1alpha1.WebhookFilter, err error) (ctrl.Result, error) {
	log.FromContext(ctx).Error(err, "created filter but failed to turn it off", "filterId", filter.Status.FilterID)
	detail, _ := apiFailure(err)
	hookbasev1alpha1.SetCondition(&filter.Status.Conditions, hookbasev1alpha1.ConditionReady,
		metav1.ConditionFalse, "TurnOffFailed",
		fmt.Sprintf("The filter was created, but turning it off failed, so it is on until a later reconcile turns it off. %s", detail),
		filter.Generation)
	metrics.ReconcileTotal.WithLabelValues("WebhookFilter", "error").Inc()
	if statusErr := r.Status().Update(ctx, filter); statusErr != nil {
		return ctrl.Result{}, errors.Join(err, fmt.Errorf("recording filter ID %s in status: %w", filter.Status.FilterID, statusErr))
	}
	return ctrl.Result{}, fmt.Errorf("turning off new filter %s: %w", filter.Status.FilterID, err)
}

func (r *WebhookFilterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&hookbasev1alpha1.WebhookFilter{}).
		Complete(r)
}
