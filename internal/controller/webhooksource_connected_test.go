package controller

import (
	"context"
	"strings"
	"testing"

	hookbasesdk "github.com/HookbaseApp/hookbase-go"
	hookbasev1alpha1 "github.com/hookbase/hookbase-operator/api/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// stripeConnection is the connection summary GET /api/sources/:id carries for a connected source.
func stripeConnection() map[string]interface{} {
	return map[string]interface{}{
		"provider":         "stripe",
		"status":           "active",
		"environment":      "test",
		"reconcileEnabled": true,
	}
}

// lockedSpec is a source spec that a connected source answers 409 SOURCE_CONNECTED to, sent
// whole: its signing secret, rejectInvalidSignatures false, a strategy other than auto, a
// window under 168 hours.
func lockedSpec() hookbasev1alpha1.WebhookSourceSpec {
	return hookbasev1alpha1.WebhookSourceSpec{
		Name:                    "Payments",
		Provider:                "stripe",
		Description:             "Stripe events",
		SigningSecretRef:        &hookbasev1alpha1.SecretKeyRef{Name: "stripe-secret"},
		RejectInvalidSignatures: boolPtr(false),
		RateLimitPerMinute:      intPtr(300),
		DedupStrategy:           "payload_hash",
		DedupWindowHours:        intPtr(24),
		TransientMode:           boolPtr(true),
		IPAllowlist:             []string{"10.0.0.0/8"},
	}
}

func condition(src *hookbasev1alpha1.WebhookSource, t hookbasev1alpha1.ConditionType) *metav1.Condition {
	return meta.FindStatusCondition(src.Status.Conditions, string(t))
}

func requireReady(t *testing.T, src *hookbasev1alpha1.WebhookSource) {
	t.Helper()
	if c := condition(src, hookbasev1alpha1.ConditionReady); c == nil || c.Status != metav1.ConditionTrue {
		t.Fatalf("source not Ready: %+v", src.Status.Conditions)
	}
}

func TestSourceConnectedUpdateLeavesOutLockedSettings(t *testing.T) {
	h := newSourceHarness(t, apiSource("stripe", map[string]interface{}{"hasSigningSecret": true}), lockedSpec(),
		userSecret("stripe-secret", map[string]string{"signingSecret": "whsec_user_value"}))
	h.sync()

	// The source is connected in Hookbase, and the referenced Secret changes: without the fix the
	// update would carry the new secret and every locked setting, and get a 409.
	h.api.setSource("connection", stripeConnection())
	sec := h.secret("stripe-secret")
	sec.Data["signingSecret"] = []byte("whsec_rotated_value")
	if err := h.k8s.Update(context.Background(), sec); err != nil {
		t.Fatal(err)
	}
	before := len(h.api.find("PATCH", "/api/sources/src_1"))
	got := h.reconcile()
	requireReady(t, got)

	patches := h.api.find("PATCH", "/api/sources/src_1")
	if len(patches) != before+1 {
		t.Fatalf("expected one more update, got %d", len(patches)-before)
	}
	body := patches[len(patches)-1].Body
	for _, locked := range []string{"signingSecret", "rejectInvalidSignatures", "dedupWindowHours", "dedupStrategy", "dedupEnabled", "dedupCustomHeader"} {
		if _, ok := body[locked]; ok {
			t.Errorf("update for a connected source must not carry %q: %v", locked, body)
		}
	}
	// Everything else still goes out, provider included while it matches.
	want := map[string]interface{}{
		"name":               "Payments",
		"provider":           "stripe",
		"description":        "Stripe events",
		"rateLimitPerMinute": float64(300),
		"transientMode":      true,
	}
	for k, v := range want {
		if body[k] != v {
			t.Errorf("update body %s = %v, want %v", k, body[k], v)
		}
	}
	if _, ok := body["ipAllowlist"]; !ok {
		t.Errorf("update must still carry ipAllowlist: %v", body)
	}

	// The read comes before the update, and is the only one.
	var order []string
	for _, r := range h.api.requests[len(h.api.requests)-2:] {
		order = append(order, r.Method)
	}
	if strings.Join(order, ",") != "GET,PATCH" {
		t.Errorf("expected GET then PATCH, got %v", order)
	}

	c := condition(got, hookbasev1alpha1.ConditionConnected)
	if c == nil || c.Status != metav1.ConditionTrue || c.Reason != "Connected" {
		t.Fatalf("Connected condition = %+v", c)
	}
	for _, field := range []string{"signingSecretRef", "rejectInvalidSignatures=false", "dedupStrategy=payload_hash", "dedupWindowHours=24"} {
		if !strings.Contains(c.Message, field) {
			t.Errorf("Connected message should name %s: %q", field, c.Message)
		}
	}
	if strings.Contains(c.Message, "whsec_") {
		t.Errorf("Connected message must not carry the secret: %q", c.Message)
	}
	if got.Status.Connection == nil || got.Status.Connection.Provider != "stripe" || got.Status.Connection.Status != "active" ||
		got.Status.Connection.Environment != "test" || !got.Status.Connection.ReconcileEnabled {
		t.Errorf("status.connection = %+v", got.Status.Connection)
	}
}

func TestSourceConnectedLeavesOutADifferentProvider(t *testing.T) {
	spec := hookbasev1alpha1.WebhookSourceSpec{
		Name:                    "Payments",
		Provider:                "generic",
		RejectInvalidSignatures: boolPtr(true),
		DedupStrategy:           "auto",
		DedupWindowHours:        intPtr(168),
	}
	h := newSourceHarness(t, apiSource("stripe", nil), spec)
	h.sync()
	h.api.setSource("connection", stripeConnection())

	got := h.reconcile()
	requireReady(t, got)
	patches := h.api.find("PATCH", "/api/sources/src_1")
	body := patches[len(patches)-1].Body
	if _, ok := body["provider"]; ok {
		t.Errorf("a provider other than the connected source's must be left out: %v", body)
	}
	if body["dedupStrategy"] != "auto" {
		t.Errorf("dedupStrategy auto is allowed while connected and should still be sent: %v", body)
	}
	c := condition(got, hookbasev1alpha1.ConditionConnected)
	if c == nil || !strings.Contains(c.Message, "provider=generic") {
		t.Fatalf("Connected condition should name provider=generic: %+v", c)
	}
	// Values the connection already enforces aren't reported as ignored.
	for _, notIgnored := range []string{"rejectInvalidSignatures", "dedupStrategy", "dedupWindowHours"} {
		if strings.Contains(c.Message, notIgnored) {
			t.Errorf("Connected message should not name %s: %q", notIgnored, c.Message)
		}
	}
}

func TestSourceConnectedSkipsSigningSecretBackfill(t *testing.T) {
	h := newSourceHarness(t, apiSource("stripe", map[string]interface{}{"hasSigningSecret": true}),
		hookbasev1alpha1.WebhookSourceSpec{Name: "Payments", Provider: "stripe"})
	h.api.reveal = "whsec_from_the_provider"
	h.api.setSource("connection", stripeConnection())
	h.sync()      // create; the create path doesn't backfill
	h.reconcile() // update

	if reveals := h.api.find("GET", "/reveal-secret"); len(reveals) != 0 {
		t.Errorf("a connected source's secret must not be copied into the owned Secret; got %d reveals", len(reveals))
	}
	if s := h.secret("hooks-signing-secret"); s != nil {
		t.Errorf("owned Secret should not exist: %+v", s.Data)
	}
}

func TestSourceUnconnectedUpdateIsUnchanged(t *testing.T) {
	h := newSourceHarness(t, apiSource("stripe", map[string]interface{}{"hasSigningSecret": true}), lockedSpec(),
		userSecret("stripe-secret", map[string]string{"signingSecret": "whsec_user_value"}))
	h.sync()
	sec := h.secret("stripe-secret")
	sec.Data["signingSecret"] = []byte("whsec_rotated_value")
	if err := h.k8s.Update(context.Background(), sec); err != nil {
		t.Fatal(err)
	}
	got := h.reconcile()
	requireReady(t, got)

	patches := h.api.find("PATCH", "/api/sources/src_1")
	body := patches[len(patches)-1].Body
	want := map[string]interface{}{
		"signingSecret":           "whsec_rotated_value",
		"provider":                "stripe",
		"rejectInvalidSignatures": false,
		"dedupStrategy":           "payload_hash",
		"dedupWindowHours":        float64(24),
	}
	for k, v := range want {
		if body[k] != v {
			t.Errorf("update body %s = %v, want %v", k, body[k], v)
		}
	}
	if c := condition(got, hookbasev1alpha1.ConditionConnected); c != nil {
		t.Errorf("a source that was never connected gets no Connected condition: %+v", c)
	}
	if got.Status.Connection != nil {
		t.Errorf("status.connection should be unset: %+v", got.Status.Connection)
	}
}

func TestSourceDisconnectedAppliesTheSpecAgain(t *testing.T) {
	h := newSourceHarness(t, apiSource("stripe", map[string]interface{}{"hasSigningSecret": true}), lockedSpec(),
		userSecret("stripe-secret", map[string]string{"signingSecret": "whsec_user_value"}))
	h.sync()
	h.api.setSource("connection", stripeConnection())
	requireReady(t, h.reconcile())

	// Disconnected: the Secret hasn't changed, but the source holds the provider's secret now,
	// so the referenced one is sent again along with the rest of the spec.
	h.api.setSource("connection", nil)
	got := h.reconcile()
	requireReady(t, got)
	patches := h.api.find("PATCH", "/api/sources/src_1")
	body := patches[len(patches)-1].Body
	if body["signingSecret"] != "whsec_user_value" || body["rejectInvalidSignatures"] != false || body["dedupWindowHours"] != float64(24) {
		t.Errorf("after a disconnect the spec should be applied whole: %v", body)
	}
	c := condition(got, hookbasev1alpha1.ConditionConnected)
	if c == nil || c.Status != metav1.ConditionFalse || c.Reason != "NotConnected" {
		t.Errorf("Connected condition after a disconnect = %+v", c)
	}
	if got.Status.Connection != nil {
		t.Errorf("status.connection should be cleared: %+v", got.Status.Connection)
	}
}

func TestOmitConnectedSettingsDropsLockedClears(t *testing.T) {
	src := &hookbasev1alpha1.WebhookSource{Spec: hookbasev1alpha1.WebhookSourceSpec{Name: "x", Provider: "stripe"}}
	params := buildUpdateSourceParams(src)
	params.Clear = append(params.Clear, "signingSecret", "provider", "dedupWindowHours", "description")
	_ = omitConnectedSettings(params, &src.Spec, &hookbasesdk.Source{Provider: "stripe"})
	var kept []string
	for _, f := range params.Clear {
		kept = append(kept, string(f))
	}
	if strings.Join(kept, ",") != "ipAllowlist,ipDenylist,allowedMethods,description" {
		t.Errorf("Clear after omitConnectedSettings = %v", kept)
	}
}
