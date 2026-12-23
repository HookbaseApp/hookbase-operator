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

type filterHarness struct {
	t   *testing.T
	api *fakeAPI
	k8s client.Client
	rec *WebhookFilterReconciler
}

var filterKey = types.NamespacedName{Namespace: "default", Name: "filter"}

// newFilterHarness serves a filter API like Hookbase's: POST creates flt_1 and answers with the
// filter, PATCH answers {success: true} only. The create reply leaves isActive out, as an API from
// before the field did. Like a fake client, the harness applies no CRD defaults, so an unset
// spec.isActive stays nil.
func newFilterHarness(t *testing.T, spec hookbasev1alpha1.WebhookFilterSpec) *filterHarness {
	t.Helper()
	api := &fakeAPI{handle: func(method, path string) (int, interface{}) {
		switch {
		case method == "POST" && path == "/api/filters":
			return http.StatusOK, map[string]interface{}{"filter": map[string]interface{}{"id": "flt_1", "name": "Filter", "logic": "AND"}}
		case method == "PATCH" && path == "/api/filters/flt_1":
			return http.StatusOK, map[string]interface{}{"success": true}
		}
		return http.StatusNotFound, map[string]interface{}{"error": "not found"}
	}}
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)

	if spec.Name == "" {
		spec.Name = "Filter"
	}
	if spec.Conditions == nil {
		spec.Conditions = []hookbasev1alpha1.FilterCondition{{Field: "type", Operator: "equals", Value: "push"}}
	}
	filter := &hookbasev1alpha1.WebhookFilter{
		ObjectMeta: metav1.ObjectMeta{Name: filterKey.Name, Namespace: filterKey.Namespace},
		Spec:       spec,
	}

	scheme := testScheme(t)
	k8s := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&hookbasev1alpha1.WebhookFilter{}).
		WithObjects(filter).
		Build()
	rec := &WebhookFilterReconciler{
		Client:        k8s,
		Scheme:        scheme,
		ClientManager: hookbase.NewClientManager(k8s, server.URL, "whr_bootstrap_test_key"),
	}
	return &filterHarness{t: t, api: api, k8s: k8s, rec: rec}
}

// serve replaces the harness's answer to one method and path; everything else is answered as
// before.
func (h *filterHarness) serve(method, path string, status int, body interface{}) {
	h.api.mu.Lock()
	defer h.api.mu.Unlock()
	next := h.api.handle
	h.api.handle = func(m, p string) (int, interface{}) {
		if m == method && p == path {
			return status, body
		}
		return next(m, p)
	}
}

func (h *filterHarness) get() *hookbasev1alpha1.WebhookFilter {
	h.t.Helper()
	var got hookbasev1alpha1.WebhookFilter
	if err := h.k8s.Get(context.Background(), filterKey, &got); err != nil {
		h.t.Fatal(err)
	}
	return &got
}

// reconcileErr runs one reconcile and returns its result and error.
func (h *filterHarness) reconcileErr() (ctrl.Result, error) {
	h.t.Helper()
	return h.rec.Reconcile(context.Background(), ctrl.Request{NamespacedName: filterKey})
}

func (h *filterHarness) reconcile() (*hookbasev1alpha1.WebhookFilter, ctrl.Result) {
	h.t.Helper()
	res, err := h.reconcileErr()
	if err != nil {
		h.t.Fatalf("reconcile: %v", err)
	}
	return h.get(), res
}

// sync runs the first reconcile, which adds the finalizer, and the one after it, which creates the
// filter.
func (h *filterHarness) sync() *hookbasev1alpha1.WebhookFilter {
	h.t.Helper()
	got, _ := h.reconcile()
	if got.Status.FilterID == "" {
		got, _ = h.reconcile()
	}
	if got.Status.FilterID == "" {
		h.t.Fatalf("filter was not created; conditions: %+v", got.Status.Conditions)
	}
	return got
}

func (h *filterHarness) update(mutate func(*hookbasev1alpha1.WebhookFilter)) {
	h.t.Helper()
	got := h.get()
	mutate(got)
	if err := h.k8s.Update(context.Background(), got); err != nil {
		h.t.Fatal(err)
	}
}

// calls lists the API requests made so far, as "METHOD path".
func (h *filterHarness) calls() []string {
	h.api.mu.Lock()
	defer h.api.mu.Unlock()
	var out []string
	for _, r := range h.api.requests {
		out = append(out, r.Method+" "+r.Path)
	}
	return out
}

func (h *filterHarness) lastPatch() map[string]interface{} {
	h.t.Helper()
	patches := h.api.find("PATCH", "/api/filters/flt_1")
	if len(patches) == 0 {
		h.t.Fatal("expected an update")
	}
	return patches[len(patches)-1].Body
}

func TestFilterCreatedOnSendsNoUpdate(t *testing.T) {
	for name, isActive := range map[string]*bool{"unset": nil, "true": boolPtr(true)} {
		t.Run(name, func(t *testing.T) {
			h := newFilterHarness(t, hookbasev1alpha1.WebhookFilterSpec{IsActive: isActive})
			got := h.sync()

			if calls := h.calls(); !reflect.DeepEqual(calls, []string{"POST /api/filters"}) {
				t.Fatalf("calls = %v, want only the create", calls)
			}
			if _, ok := h.api.find("POST", "/api/filters")[0].Body["isActive"]; ok {
				t.Error("create must not send isActive: the API refuses false and creates every filter on")
			}
			if c := readyCondition(t, got.Status.Conditions); c.Status != metav1.ConditionTrue {
				t.Fatalf("Ready = %s %s: %s", c.Status, c.Reason, c.Message)
			}
		})
	}
}

func TestFilterCreatedOffIsCreatedThenTurnedOff(t *testing.T) {
	h := newFilterHarness(t, hookbasev1alpha1.WebhookFilterSpec{IsActive: boolPtr(false)})
	got := h.sync()

	want := []string{"POST /api/filters", "PATCH /api/filters/flt_1"}
	if calls := h.calls(); !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
	if _, ok := h.api.find("POST", "/api/filters")[0].Body["isActive"]; ok {
		t.Error("create must not send isActive")
	}
	if body := h.lastPatch(); !reflect.DeepEqual(body, map[string]interface{}{"isActive": false}) {
		t.Fatalf("turn-off body = %v, want only isActive: false", body)
	}
	if got.Status.FilterID != "flt_1" {
		t.Fatalf("filterId = %q", got.Status.FilterID)
	}
	if c := readyCondition(t, got.Status.Conditions); c.Status != metav1.ConditionTrue {
		t.Fatalf("Ready = %s %s: %s", c.Status, c.Reason, c.Message)
	}
}

func TestFilterUpdateAlwaysSendsIsActive(t *testing.T) {
	h := newFilterHarness(t, hookbasev1alpha1.WebhookFilterSpec{})
	h.sync()

	// Unset means on, and is sent, so a filter turned off outside the cluster is turned back on.
	h.reconcile()
	body := h.lastPatch()
	if v, ok := body["isActive"]; !ok || v != true {
		t.Fatalf("update isActive = %v (sent: %v), want true", v, ok)
	}
	if _, ok := body["conditions"]; !ok {
		t.Fatalf("update should send the conditions, body: %v", body)
	}

	h.update(func(f *hookbasev1alpha1.WebhookFilter) { f.Spec.IsActive = boolPtr(false) })
	h.reconcile()
	if v, ok := h.lastPatch()["isActive"]; !ok || v != false {
		t.Fatalf("update isActive = %v (sent: %v), want false", v, ok)
	}

	// Still off: sent again on the next update, so a filter turned on outside the cluster goes off.
	h.reconcile()
	if v, ok := h.lastPatch()["isActive"]; !ok || v != false {
		t.Fatalf("update isActive = %v (sent: %v), want false", v, ok)
	}

	h.update(func(f *hookbasev1alpha1.WebhookFilter) { f.Spec.IsActive = boolPtr(true) })
	h.reconcile()
	if v, ok := h.lastPatch()["isActive"]; !ok || v != true {
		t.Fatalf("update isActive = %v (sent: %v), want true", v, ok)
	}
	if n := len(h.api.find("POST", "/api/filters")); n != 1 {
		t.Fatalf("%d creates, want 1", n)
	}
}

func TestFilterTurnOffFailureAfterCreateDoesNotCreateASecondFilter(t *testing.T) {
	h := newFilterHarness(t, hookbasev1alpha1.WebhookFilterSpec{IsActive: boolPtr(false)})
	h.serve("PATCH", "/api/filters/flt_1", http.StatusForbidden, map[string]interface{}{"error": "Forbidden", "code": "FORBIDDEN"})

	h.reconcile() // adds the finalizer
	if _, err := h.reconcileErr(); err == nil {
		t.Fatal("a failed turn-off must return an error, so the reconcile is retried")
	}
	got := h.get()
	if got.Status.FilterID != "flt_1" {
		t.Fatalf("filterId = %q: the created filter must be recorded, or the next reconcile creates another", got.Status.FilterID)
	}
	c := readyCondition(t, got.Status.Conditions)
	if c.Status != metav1.ConditionFalse || c.Reason != "TurnOffFailed" {
		t.Fatalf("Ready = %s %s: %s", c.Status, c.Reason, c.Message)
	}
	if !strings.Contains(c.Message, "so it is on") || strings.Contains(c.Message, "request_id") {
		t.Fatalf("message = %q", c.Message)
	}

	// The API recovers: the next reconcile updates the filter it made, which turns it off.
	h.serve("PATCH", "/api/filters/flt_1", http.StatusOK, map[string]interface{}{"success": true})
	got, _ = h.reconcile()
	if n := len(h.api.find("POST", "/api/filters")); n != 1 {
		t.Fatalf("%d creates, want 1", n)
	}
	if v, ok := h.lastPatch()["isActive"]; !ok || v != false {
		t.Fatalf("update isActive = %v (sent: %v), want false", v, ok)
	}
	if c := readyCondition(t, got.Status.Conditions); c.Status != metav1.ConditionTrue {
		t.Fatalf("Ready = %s %s: %s", c.Status, c.Reason, c.Message)
	}
}

func TestFilterCreateReplyWithoutIsActiveReadsAsOn(t *testing.T) {
	// The harness's create reply has no isActive (the SDK decodes that as false). It must not be
	// taken as off: a filter whose spec is on is not updated after create.
	h := newFilterHarness(t, hookbasev1alpha1.WebhookFilterSpec{IsActive: boolPtr(true)})
	h.sync()
	if n := len(h.api.find("PATCH", "/api/filters/flt_1")); n != 0 {
		t.Fatalf("%d updates after create, want none", n)
	}

	// Nor is a null one: whether to turn a new filter off is decided by the spec alone.
	h = newFilterHarness(t, hookbasev1alpha1.WebhookFilterSpec{})
	h.serve("POST", "/api/filters", http.StatusOK, map[string]interface{}{"filter": map[string]interface{}{"id": "flt_1", "name": "Filter", "isActive": nil}})
	h.sync()
	if n := len(h.api.find("PATCH", "/api/filters/flt_1")); n != 0 {
		t.Fatalf("%d updates after create, want none", n)
	}
}

func TestFilterTurnOnRefusedForConditionsSaysToChangeThem(t *testing.T) {
	h := newFilterHarness(t, hookbasev1alpha1.WebhookFilterSpec{IsActive: boolPtr(false)})
	h.sync()

	h.serve("PATCH", "/api/filters/flt_1", http.StatusBadRequest, map[string]interface{}{
		"error": "conditions[0].value is a regex that can backtrack without bound", "code": "REGEX_UNSAFE",
	})
	h.update(func(f *hookbasev1alpha1.WebhookFilter) { f.Spec.IsActive = boolPtr(true) })
	got, res := h.reconcile()

	if v, ok := h.lastPatch()["isActive"]; !ok || v != true {
		t.Fatalf("update isActive = %v (sent: %v), want true", v, ok)
	}
	c := readyCondition(t, got.Status.Conditions)
	if c.Status != metav1.ConditionFalse || c.Reason != "ConditionsRejected" {
		t.Fatalf("Ready = %s %s: %s", c.Status, c.Reason, c.Message)
	}
	for _, want := range []string{"stays off", "Change spec.conditions", "REGEX_UNSAFE", "backtrack"} {
		if !strings.Contains(c.Message, want) {
			t.Errorf("message %q should contain %q", c.Message, want)
		}
	}
	if strings.Contains(c.Message, "request_id") {
		t.Errorf("message %q carries the request ID, which changes the status on every attempt", c.Message)
	}
	if res.RequeueAfter != apiRejectedRequeue {
		t.Errorf("requeue = %v, want %v for a refused request", res.RequeueAfter, apiRejectedRequeue)
	}

	// The same refusal again leaves the status as it was.
	before := c
	got, _ = h.reconcile()
	if after := readyCondition(t, got.Status.Conditions); after.Message != before.Message || !after.LastTransitionTime.Equal(&before.LastTransitionTime) {
		t.Fatalf("condition changed on a repeated refusal: %+v -> %+v", before, after)
	}
}

func TestFilterCreateRefusedForUnsafeRegexSaysToChangeConditions(t *testing.T) {
	h := newFilterHarness(t, hookbasev1alpha1.WebhookFilterSpec{})
	h.serve("POST", "/api/filters", http.StatusBadRequest, map[string]interface{}{
		"error": "conditions[0].value is a regex that can backtrack without bound", "code": "REGEX_UNSAFE",
	})
	h.reconcile()
	got, _ := h.reconcile()

	if got.Status.FilterID != "" {
		t.Fatalf("filterId = %q", got.Status.FilterID)
	}
	c := readyCondition(t, got.Status.Conditions)
	if c.Reason != "ConditionsRejected" || !strings.Contains(c.Message, "Change spec.conditions") {
		t.Fatalf("Ready = %s %s: %s", c.Status, c.Reason, c.Message)
	}
}
