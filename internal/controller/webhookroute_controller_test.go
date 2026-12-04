package controller

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	hookbasev1alpha1 "github.com/hookbase/hookbase-operator/api/v1alpha1"
	"github.com/hookbase/hookbase-operator/internal/hookbase"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

type routeHarness struct {
	t   *testing.T
	api *fakeAPI
	k8s client.Client
	rec *WebhookRouteReconciler
}

// newRouteHarness serves a route whose source "src" is src_1 and whose destinations "primary" and
// "backup" are dst_1 and dst_2; "unsynced" is a destination with no ID yet.
func newRouteHarness(t *testing.T, spec hookbasev1alpha1.WebhookRouteSpec) *routeHarness {
	t.Helper()
	api := &fakeAPI{handle: func(method, path string) (int, interface{}) {
		switch {
		case method == "POST" && path == "/api/routes":
			return http.StatusCreated, map[string]interface{}{"route": map[string]interface{}{"id": "rt_1", "name": "Route"}}
		case method == "PATCH" && path == "/api/routes/rt_1":
			return http.StatusOK, map[string]interface{}{"success": true}
		}
		return http.StatusNotFound, map[string]interface{}{"error": "not found"}
	}}
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)

	meta := func(name string) metav1.ObjectMeta { return metav1.ObjectMeta{Name: name, Namespace: "default"} }
	src := &hookbasev1alpha1.WebhookSource{ObjectMeta: meta("src"), Status: hookbasev1alpha1.WebhookSourceStatus{SourceID: "src_1"}}
	primary := &hookbasev1alpha1.WebhookDestination{ObjectMeta: meta("primary"), Status: hookbasev1alpha1.WebhookDestinationStatus{DestinationID: "dst_1"}}
	backup := &hookbasev1alpha1.WebhookDestination{ObjectMeta: meta("backup"), Status: hookbasev1alpha1.WebhookDestinationStatus{DestinationID: "dst_2"}}
	unsynced := &hookbasev1alpha1.WebhookDestination{ObjectMeta: meta("unsynced")}
	if spec.Name == "" {
		spec.Name = "Route"
	}
	spec.SourceRef, spec.DestinationRef = "src", "primary"
	route := &hookbasev1alpha1.WebhookRoute{ObjectMeta: meta("route"), Spec: spec}

	scheme := testScheme(t)
	k8s := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&hookbasev1alpha1.WebhookRoute{}, &hookbasev1alpha1.WebhookSource{}, &hookbasev1alpha1.WebhookDestination{}).
		WithObjects(src, primary, backup, unsynced, route).
		Build()
	rec := &WebhookRouteReconciler{
		Client:        k8s,
		Scheme:        scheme,
		ClientManager: hookbase.NewClientManager(k8s, server.URL, "whr_bootstrap_test_key"),
	}
	return &routeHarness{t: t, api: api, k8s: k8s, rec: rec}
}

func (h *routeHarness) reconcile() *hookbasev1alpha1.WebhookRoute {
	h.t.Helper()
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "default", Name: "route"}}
	if _, err := h.rec.Reconcile(context.Background(), req); err != nil {
		h.t.Fatalf("reconcile: %v", err)
	}
	var got hookbasev1alpha1.WebhookRoute
	if err := h.k8s.Get(context.Background(), req.NamespacedName, &got); err != nil {
		h.t.Fatal(err)
	}
	return &got
}

func (h *routeHarness) sync() *hookbasev1alpha1.WebhookRoute {
	h.t.Helper()
	got := h.reconcile()
	if got.Status.RouteID == "" {
		got = h.reconcile()
	}
	if got.Status.RouteID == "" {
		h.t.Fatalf("route was not created; conditions: %+v", got.Status.Conditions)
	}
	return got
}

func (h *routeHarness) lastPatch() map[string]interface{} {
	h.t.Helper()
	patches := h.api.find("PATCH", "/api/routes/rt_1")
	if len(patches) == 0 {
		h.t.Fatal("expected an update")
	}
	return patches[len(patches)-1].Body
}

func TestRouteRemovingFailoverRefsClearsThemOnTheServer(t *testing.T) {
	h := newRouteHarness(t, hookbasev1alpha1.WebhookRouteSpec{FailoverDestinationRefs: []string{"backup"}})
	h.sync()

	create := h.api.find("POST", "/api/routes")[0].Body
	if ids, ok := create["failoverDestinationIds"].([]interface{}); !ok || len(ids) != 1 || ids[0] != "dst_2" {
		t.Fatalf("create failoverDestinationIds = %v", create["failoverDestinationIds"])
	}

	// Still named: the update restates the list.
	got := h.reconcile()
	if ids, ok := h.lastPatch()["failoverDestinationIds"].([]interface{}); !ok || len(ids) != 1 {
		t.Fatalf("update failoverDestinationIds = %v", h.lastPatch()["failoverDestinationIds"])
	}

	// Removed from the manifest: the update must send an explicit null, or the server keeps them.
	got.Spec.FailoverDestinationRefs = nil
	if err := h.k8s.Update(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	value, ok := h.lastPatch()["failoverDestinationIds"]
	if !ok || value != nil {
		t.Fatalf("update should clear failoverDestinationIds with null, body: %v", h.lastPatch())
	}
}

func TestRouteUnsyncedFailoverRefDoesNotClearTheServerList(t *testing.T) {
	h := newRouteHarness(t, hookbasev1alpha1.WebhookRouteSpec{FailoverDestinationRefs: []string{"unsynced"}})
	h.sync()
	h.reconcile()

	if _, ok := h.lastPatch()["failoverDestinationIds"]; ok {
		t.Fatalf("a named but unsynced failover ref must leave the server's list alone, body: %v", h.lastPatch())
	}
}

func TestRouteHoldOnCircuitOpenSentOnlyWhenSet(t *testing.T) {
	h := newRouteHarness(t, hookbasev1alpha1.WebhookRouteSpec{})
	h.sync()
	got := h.reconcile()

	if _, ok := h.api.find("POST", "/api/routes")[0].Body["holdOnCircuitOpen"]; ok {
		t.Error("create should leave holdOnCircuitOpen to the API's default when unset")
	}
	if _, ok := h.lastPatch()["holdOnCircuitOpen"]; ok {
		t.Error("update should not send holdOnCircuitOpen when unset")
	}

	got.Spec.HoldOnCircuitOpen = boolPtr(false)
	if err := h.k8s.Update(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	if v, ok := h.lastPatch()["holdOnCircuitOpen"]; !ok || v != false {
		t.Fatalf("update holdOnCircuitOpen = %v (sent: %v)", v, ok)
	}
}

func TestRouteHoldOnCircuitOpenSentOnCreate(t *testing.T) {
	h := newRouteHarness(t, hookbasev1alpha1.WebhookRouteSpec{HoldOnCircuitOpen: boolPtr(true)})
	h.sync()

	if v := h.api.find("POST", "/api/routes")[0].Body["holdOnCircuitOpen"]; v != true {
		t.Fatalf("create holdOnCircuitOpen = %v", v)
	}
}

// serve replaces the harness's answer to one method and path; everything else is answered as
// before.
func (h *routeHarness) serve(method, path string, status int, body interface{}) {
	next := h.api.handle
	h.api.handle = func(m, p string) (int, interface{}) {
		if m == method && p == path {
			return status, body
		}
		return next(m, p)
	}
}

func (h *routeHarness) update(mutate func(*hookbasev1alpha1.WebhookRoute)) {
	h.t.Helper()
	var got hookbasev1alpha1.WebhookRoute
	if err := h.k8s.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: "route"}, &got); err != nil {
		h.t.Fatal(err)
	}
	mutate(&got)
	if err := h.k8s.Update(context.Background(), &got); err != nil {
		h.t.Fatal(err)
	}
}

func (h *routeHarness) reconcileResult() ctrl.Result {
	h.t.Helper()
	res, err := h.rec.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "default", Name: "route"}})
	if err != nil {
		h.t.Fatalf("reconcile: %v", err)
	}
	return res
}

func TestRouteSampleRateSentOnlyWhenSet(t *testing.T) {
	h := newRouteHarness(t, hookbasev1alpha1.WebhookRouteSpec{})
	h.sync()
	h.reconcile()
	if _, ok := h.api.find("POST", "/api/routes")[0].Body["sampleRate"]; ok {
		t.Error("create should not send sampleRate when unset")
	}
	if _, ok := h.lastPatch()["sampleRate"]; ok {
		t.Error("update should not send sampleRate when unset")
	}

	h.update(func(r *hookbasev1alpha1.WebhookRoute) { r.Spec.SampleRate = "0.25" })
	h.reconcile()
	if v := h.lastPatch()["sampleRate"]; v != 0.25 {
		t.Fatalf("update sampleRate = %v, want 0.25", v)
	}

	// Removed from the manifest: nothing is sent, so the route keeps its rate (the API has no null
	// for it).
	h.update(func(r *hookbasev1alpha1.WebhookRoute) { r.Spec.SampleRate = "" })
	h.reconcile()
	if v, ok := h.lastPatch()["sampleRate"]; ok {
		t.Fatalf("update should not send sampleRate once it is removed, sent %v", v)
	}
}

func TestRouteSampleRateSentOnCreate(t *testing.T) {
	h := newRouteHarness(t, hookbasev1alpha1.WebhookRouteSpec{SampleRate: "0.0001"})
	h.sync()
	if v := h.api.find("POST", "/api/routes")[0].Body["sampleRate"]; v != 0.0001 {
		t.Fatalf("create sampleRate = %v, want 0.0001", v)
	}
}

func TestRouteStatusShowsModeAndSampleRate(t *testing.T) {
	h := newRouteHarness(t, hookbasev1alpha1.WebhookRouteSpec{SampleRate: "0.25"})
	h.serve("POST", "/api/routes", http.StatusCreated, map[string]interface{}{"route": map[string]interface{}{
		"id": "rt_1", "name": "Route", "mode": "shadow", "sampleRate": 0.25,
	}})
	got := h.sync()
	if got.Status.Mode != "shadow" || got.Status.SampleRate != "0.25" {
		t.Fatalf("after create: mode %q, sampleRate %q", got.Status.Mode, got.Status.SampleRate)
	}

	// After an update, status comes from reading the route back: the rate Hookbase kept.
	h.serve("GET", "/api/routes/rt_1", http.StatusOK, map[string]interface{}{"route": map[string]interface{}{
		"id": "rt_1", "mode": "shadow", "sampleRate": 1,
	}})
	got = h.reconcile()
	if len(h.api.find("GET", "/api/routes/rt_1")) != 1 {
		t.Fatal("expected one read after the update")
	}
	if got.Status.Mode != "shadow" || got.Status.SampleRate != "1" {
		t.Fatalf("after update: mode %q, sampleRate %q", got.Status.Mode, got.Status.SampleRate)
	}

	// A live route has no rate.
	h.serve("GET", "/api/routes/rt_1", http.StatusOK, map[string]interface{}{"route": map[string]interface{}{
		"id": "rt_1", "mode": "live", "sampleRate": nil,
	}})
	got = h.reconcile()
	if got.Status.Mode != "live" || got.Status.SampleRate != "" {
		t.Fatalf("live route: mode %q, sampleRate %q", got.Status.Mode, got.Status.SampleRate)
	}

	// A mode the operator doesn't know is shown as is; none (an older API) means live.
	h.serve("GET", "/api/routes/rt_1", http.StatusOK, map[string]interface{}{"route": map[string]interface{}{"id": "rt_1", "mode": "canary"}})
	if got = h.reconcile(); got.Status.Mode != "canary" {
		t.Fatalf("unknown mode = %q", got.Status.Mode)
	}
	h.serve("GET", "/api/routes/rt_1", http.StatusOK, map[string]interface{}{"route": map[string]interface{}{"id": "rt_1"}})
	if got = h.reconcile(); got.Status.Mode != "live" {
		t.Fatalf("missing mode = %q, want live", got.Status.Mode)
	}

	// A failed read leaves status as it was; the update went through. (A 403, which the SDK
	// doesn't retry.)
	h.serve("GET", "/api/routes/rt_1", http.StatusForbidden, map[string]interface{}{"error": "denied"})
	got = h.reconcile()
	if got.Status.Mode != "live" || readyCondition(t, got.Status.Conditions).Status != metav1.ConditionTrue {
		t.Fatalf("after a failed read: mode %q, ready %+v", got.Status.Mode, readyCondition(t, got.Status.Conditions))
	}
}

// A refused update is reported on the Ready condition and not retried until the requeue. The
// message leaves out the request ID, which differs on every call, so a second attempt leaves status
// exactly as it was: the API server then skips the write and sends no watch event. (A status that
// changed on every attempt would reconcile the route again at once, around the requeue.)
func TestRoutePurposeConflictIsReportedWithoutAHotLoop(t *testing.T) {
	h := newRouteHarness(t, hookbasev1alpha1.WebhookRouteSpec{})
	h.sync()
	h.serve("PATCH", "/api/routes/rt_1", http.StatusConflict, map[string]interface{}{
		"error": "This route's destination is a live destination, and a route can't move to a shadow destination.",
		"code":  "ROUTE_PURPOSE_CONFLICT",
	})

	res := h.reconcileResult()
	if res.RequeueAfter != apiRejectedRequeue {
		t.Fatalf("requeue = %v, want %v", res.RequeueAfter, apiRejectedRequeue)
	}
	first := h.reconcile()
	ready := readyCondition(t, first.Status.Conditions)
	if ready.Status != metav1.ConditionFalse || ready.Reason != "RoutePurposeConflict" {
		t.Fatalf("ready = %+v", ready)
	}
	for _, want := range []string{"ROUTE_PURPOSE_CONFLICT", "409", `"primary"`, "status.mode"} {
		if !strings.Contains(ready.Message, want) {
			t.Errorf("message should contain %q: %s", want, ready.Message)
		}
	}
	if strings.Contains(ready.Message, "request_id") {
		t.Errorf("message must not carry the request ID: %s", ready.Message)
	}

	// The fake client bumps resourceVersion on every write, so compare the status itself.
	second := h.reconcile()
	if !reflect.DeepEqual(second.Status, first.Status) {
		t.Fatalf("a repeated refusal changed status:\nfirst:  %+v\nsecond: %+v", first.Status, second.Status)
	}
}

func TestRouteSampleRateNotAllowedIsReported(t *testing.T) {
	h := newRouteHarness(t, hookbasev1alpha1.WebhookRouteSpec{SampleRate: "0.5"})
	h.serve("POST", "/api/routes", http.StatusBadRequest, map[string]interface{}{
		"error": "sampleRate only applies to shadow routes.",
		"code":  "SAMPLE_RATE_NOT_ALLOWED",
	})
	h.reconcile() // adds the finalizer
	if res := h.reconcileResult(); res.RequeueAfter != apiRejectedRequeue {
		t.Fatalf("requeue = %v, want %v", res.RequeueAfter, apiRejectedRequeue)
	}
	got := h.reconcile()
	ready := readyCondition(t, got.Status.Conditions)
	if ready.Reason != "SampleRateNotAllowed" || !strings.Contains(ready.Message, "Remove spec.sampleRate") ||
		!strings.Contains(ready.Message, "SAMPLE_RATE_NOT_ALLOWED") {
		t.Fatalf("ready = %+v", ready)
	}
	if got.Status.RouteID != "" {
		t.Fatalf("routeId = %q after a refused create", got.Status.RouteID)
	}
}

func TestRouteOtherFailuresKeepTheirCode(t *testing.T) {
	h := newRouteHarness(t, hookbasev1alpha1.WebhookRouteSpec{FailoverDestinationRefs: []string{"backup"}})
	h.sync()
	h.serve("PATCH", "/api/routes/rt_1", http.StatusBadRequest, map[string]interface{}{
		"error": "A shadow route can't have failover destinations.",
		"code":  "SHADOW_ROUTE_FAILOVER",
	})
	if res := h.reconcileResult(); res.RequeueAfter != apiRejectedRequeue {
		t.Fatalf("requeue = %v, want %v", res.RequeueAfter, apiRejectedRequeue)
	}
	got := h.reconcile()
	ready := readyCondition(t, got.Status.Conditions)
	if ready.Reason != "UpdateFailed" || !strings.Contains(ready.Message, "SHADOW_ROUTE_FAILOVER") ||
		!strings.Contains(ready.Message, "can't have failover destinations") {
		t.Fatalf("ready = %+v", ready)
	}
}

func TestRouteInvalidSampleRateIsNotSent(t *testing.T) {
	h := newRouteHarness(t, hookbasev1alpha1.WebhookRouteSpec{SampleRate: "2"})
	h.reconcile()
	got := h.reconcile()
	if len(h.api.find("POST", "/api/routes")) != 0 {
		t.Fatal("an out-of-range sampleRate must not reach the API")
	}
	if ready := readyCondition(t, got.Status.Conditions); ready.Reason != "InvalidSpec" {
		t.Fatalf("ready = %+v", ready)
	}
}
