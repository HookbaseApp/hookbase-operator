package controller

import (
	"context"
	"strings"
	"testing"

	hookbasesdk "github.com/HookbaseApp/hookbase-go"
	hookbasev1alpha1 "github.com/hookbase/hookbase-operator/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func (h *sourceHarness) lastPatch() map[string]interface{} {
	h.t.Helper()
	patches := h.api.find("PATCH", "/api/sources/src_1")
	if len(patches) == 0 {
		h.t.Fatal("expected an update")
	}
	return patches[len(patches)-1].Body
}

func (h *sourceHarness) updateSpec(mutate func(*hookbasev1alpha1.WebhookSourceSpec)) {
	h.t.Helper()
	var got hookbasev1alpha1.WebhookSource
	if err := h.k8s.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: "hooks"}, &got); err != nil {
		h.t.Fatal(err)
	}
	mutate(&got.Spec)
	if err := h.k8s.Update(context.Background(), &got); err != nil {
		h.t.Fatal(err)
	}
}

func TestSourceHeaderAuthCreateWithGeneratedCredential(t *testing.T) {
	h := newSourceHarness(t, apiSource("generic", map[string]interface{}{
		"signingSecret": "gen-token-0123456789abcdef", "hasSigningSecret": true,
		"verificationMethod": "header", "verificationHeader": "x-webhook-token", "rejectInvalidSignatures": true,
	}), hookbasev1alpha1.WebhookSourceSpec{Name: "Hooks", Provider: "generic", VerificationMethod: "header", VerificationHeader: "X-Webhook-Token"})
	got := h.sync()

	create := h.api.find("POST", "/api/sources")[0].Body
	if create["verificationMethod"] != "header" || create["verificationHeader"] != "X-Webhook-Token" {
		t.Fatalf("create body: %v", create)
	}
	if _, ok := create["signingSecret"]; ok {
		t.Fatalf("without signingSecretRef the API generates the credential, so none is sent: %v", create)
	}
	// The generated credential is kept like a generated signing secret.
	if s := h.secret("hooks-signing-secret"); s == nil || string(s.Data["signingSecret"]) != "gen-token-0123456789abcdef" {
		t.Fatalf("owned Secret = %+v", s)
	}
	if got.Status.VerificationMethod != "header" || got.Status.VerificationHeader != "x-webhook-token" {
		t.Errorf("status verification = %q / %q", got.Status.VerificationMethod, got.Status.VerificationHeader)
	}

	// The update restates the method; the header is the same apart from case, so it isn't sent,
	// and nothing clears it.
	h.reconcile()
	patch := h.lastPatch()
	if patch["verificationMethod"] != "header" {
		t.Errorf("update verificationMethod = %v", patch["verificationMethod"])
	}
	if v, ok := patch["verificationHeader"]; ok {
		t.Errorf("an unchanged header should not be sent, got %v", v)
	}
	if _, ok := patch["signingSecret"]; ok {
		t.Errorf("the generated credential must not be sent back: %v", patch)
	}
}

func TestSourceVerificationFieldsUnsetAreNotSent(t *testing.T) {
	h := newSourceHarness(t, apiSource("github", map[string]interface{}{"signingSecret": "gen"}),
		hookbasev1alpha1.WebhookSourceSpec{Name: "Hooks", Provider: "github"})
	got := h.sync()
	got = h.reconcile()

	create := h.api.find("POST", "/api/sources")[0].Body
	patch := h.lastPatch()
	for _, body := range []map[string]interface{}{create, patch} {
		for _, f := range []string{"verificationMethod", "verificationHeader"} {
			if _, ok := body[f]; ok {
				t.Errorf("%s should not be sent when unset: %v", f, body)
			}
		}
	}
	// An API older than header auth sends no method, which means signature.
	if got.Status.VerificationMethod != "signature" || got.Status.VerificationHeader != "" {
		t.Errorf("status verification = %q / %q", got.Status.VerificationMethod, got.Status.VerificationHeader)
	}
}

func TestSourceVerificationMethodChangeResendsReferencedSecret(t *testing.T) {
	user := userSecret("token", map[string]string{"signingSecret": "s3cr3t-token-0123456789"})
	h := newSourceHarness(t, apiSource("generic", map[string]interface{}{"verificationMethod": "signature"}),
		hookbasev1alpha1.WebhookSourceSpec{Name: "Hooks", Provider: "generic", SigningSecretRef: &hookbasev1alpha1.SecretKeyRef{Name: "token"}}, user)
	h.sync()
	h.reconcile()
	if _, ok := h.lastPatch()["signingSecret"]; ok {
		t.Fatal("an unchanged Secret is not resent")
	}

	// signature -> bearer needs the credential in the same update.
	h.updateSpec(func(s *hookbasev1alpha1.WebhookSourceSpec) { s.VerificationMethod = "bearer" })
	h.reconcile()
	if p := h.lastPatch(); p["verificationMethod"] != "bearer" || p["signingSecret"] != "s3cr3t-token-0123456789" {
		t.Fatalf("method change should send the method and the credential together: %v", p)
	}

	// Once the source has the method, the credential isn't resent.
	h.api.setSource("verificationMethod", "bearer")
	h.reconcile()
	if _, ok := h.lastPatch()["signingSecret"]; ok {
		t.Fatalf("an unchanged method and Secret should not resend the credential: %v", h.lastPatch())
	}
}

func TestSourceVerificationHeaderChangeIsSent(t *testing.T) {
	h := newSourceHarness(t, apiSource("generic", map[string]interface{}{
		"verificationMethod": "header", "verificationHeader": "x-old-token",
	}), hookbasev1alpha1.WebhookSourceSpec{Name: "Hooks", Provider: "generic", VerificationMethod: "header", VerificationHeader: "X-New-Token"})
	h.sync()
	h.reconcile()
	if v := h.lastPatch()["verificationHeader"]; v != "X-New-Token" {
		t.Fatalf("update verificationHeader = %v", v)
	}
}

func TestSourceLeavingHeaderAuthClearsTheHeader(t *testing.T) {
	user := userSecret("token", map[string]string{"signingSecret": "s3cr3t-token-0123456789"})
	h := newSourceHarness(t, apiSource("generic", map[string]interface{}{
		"verificationMethod": "header", "verificationHeader": "x-webhook-token",
	}), hookbasev1alpha1.WebhookSourceSpec{
		Name: "Hooks", Provider: "generic", VerificationMethod: "header", VerificationHeader: "X-Webhook-Token",
		SigningSecretRef: &hookbasev1alpha1.SecretKeyRef{Name: "token"},
	}, user)
	h.sync()

	h.updateSpec(func(s *hookbasev1alpha1.WebhookSourceSpec) {
		s.VerificationMethod, s.VerificationHeader = "bearer", ""
	})
	h.reconcile()
	p := h.lastPatch()
	if v, ok := p["verificationHeader"]; !ok || v != nil {
		t.Fatalf("leaving header auth should clear the header with null: %v", p)
	}
	if p["verificationMethod"] != "bearer" {
		t.Fatalf("update verificationMethod = %v", p["verificationMethod"])
	}

	// With no method in the spec, the source's method and header are left alone.
	h.updateSpec(func(s *hookbasev1alpha1.WebhookSourceSpec) { s.VerificationMethod = "" })
	h.reconcile()
	p = h.lastPatch()
	for _, f := range []string{"verificationMethod", "verificationHeader"} {
		if _, ok := p[f]; ok {
			t.Errorf("%s should not be sent when the spec has no method: %v", f, p)
		}
	}
}

func TestSourceConnectedLeavesOutAVerificationChange(t *testing.T) {
	h := newSourceHarness(t, apiSource("stripe", map[string]interface{}{"hasSigningSecret": true, "verificationMethod": "signature"}),
		hookbasev1alpha1.WebhookSourceSpec{Name: "Payments", Provider: "stripe"})
	h.sync()
	h.api.setSource("connection", stripeConnection())

	// The same method goes out (the API accepts restating it).
	h.updateSpec(func(s *hookbasev1alpha1.WebhookSourceSpec) { s.VerificationMethod = "signature" })
	got := h.reconcile()
	requireReady(t, got)
	if h.lastPatch()["verificationMethod"] != "signature" {
		t.Fatalf("an unchanged method should still be sent: %v", h.lastPatch())
	}

	// A different method and a header are left out and named on the Connected condition.
	h.updateSpec(func(s *hookbasev1alpha1.WebhookSourceSpec) {
		s.VerificationMethod, s.VerificationHeader = "header", "X-Webhook-Token"
	})
	got = h.reconcile()
	requireReady(t, got)
	p := h.lastPatch()
	for _, f := range []string{"verificationMethod", "verificationHeader"} {
		if _, ok := p[f]; ok {
			t.Errorf("a connected source's update must not carry %s: %v", f, p)
		}
	}
	c := condition(got, hookbasev1alpha1.ConditionConnected)
	if c == nil || c.Status != metav1.ConditionTrue ||
		!strings.Contains(c.Message, "verificationMethod=header") || !strings.Contains(c.Message, "verificationHeader=X-Webhook-Token") {
		t.Fatalf("Connected condition = %+v", c)
	}
}

func TestOmitConnectedSettingsDropsTheVerificationHeaderClear(t *testing.T) {
	src := &hookbasev1alpha1.WebhookSource{Spec: hookbasev1alpha1.WebhookSourceSpec{Name: "x", Provider: "stripe", VerificationMethod: "bearer"}}
	header := "x-webhook-token"
	got := &hookbasesdk.Source{Provider: "stripe", VerificationMethod: hookbasesdk.VerificationMethodHeader, VerificationHeader: &header}
	params := buildUpdateSourceParams(src)
	setVerificationHeaderUpdate(params, &src.Spec, got)
	if !hasClear(params.Clear, hookbasesdk.SourceVerificationHeader) {
		t.Fatalf("an unconnected update leaving header auth should clear the header: %v", params.Clear)
	}
	ignored := omitConnectedSettings(params, &src.Spec, got)
	if params.VerificationMethod != nil || hasClear(params.Clear, hookbasesdk.SourceVerificationHeader) {
		t.Fatalf("connected: method %v, clear %v", params.VerificationMethod, params.Clear)
	}
	if strings.Join(ignored, ",") != "verificationMethod=bearer" {
		t.Errorf("ignored = %v", ignored)
	}
}

func TestSameVerificationHeader(t *testing.T) {
	stored := "x-webhook-token"
	for _, tc := range []struct {
		spec   string
		stored *string
		same   bool
	}{
		{"X-Webhook-Token", &stored, true},
		{"x-webhook-token", &stored, true},
		{" X-Webhook-Token ", &stored, true},
		{"X-Other", &stored, false},
		{"X-Webhook-Token", nil, false},
	} {
		if got := sameVerificationHeader(tc.spec, tc.stored); got != tc.same {
			t.Errorf("sameVerificationHeader(%q, %v) = %v", tc.spec, tc.stored, got)
		}
	}
}

func hasClear(fields []hookbasesdk.SourceField, f hookbasesdk.SourceField) bool {
	for _, x := range fields {
		if x == f {
			return true
		}
	}
	return false
}
