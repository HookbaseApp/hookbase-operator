package test

import (
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	hookbasev1alpha1 "github.com/hookbase/hookbase-operator/api/v1alpha1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"
)

// The CRDs in the chart are maintained by hand, and kind isn't run in unit tests, so the API
// server never sees them here. These tests check that the WebhookSourceConnection CRD parses as a
// CustomResourceDefinition, carries the CEL rules and validation the Go markers declare, and that
// the WebhookSource CRD carries status.connection. They don't evaluate the CEL rules.

// loadCRD reads a chart CRD template, dropping its Helm template lines.
func loadCRD(t *testing.T, file string) *apiextensionsv1.CustomResourceDefinition {
	t.Helper()
	raw, err := os.ReadFile("../chart/templates/crds/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.Contains(line, "{{") {
			kept = append(kept, line)
		}
	}
	var crd apiextensionsv1.CustomResourceDefinition
	if err := yaml.UnmarshalStrict([]byte(strings.Join(kept, "\n")), &crd); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return &crd
}

func connectionSchema(t *testing.T) (*apiextensionsv1.CustomResourceDefinition, apiextensionsv1.JSONSchemaProps) {
	t.Helper()
	crd := loadCRD(t, "hookbase.io_webhooksourceconnections.yaml")
	if len(crd.Spec.Versions) != 1 || crd.Spec.Versions[0].Schema == nil {
		t.Fatalf("expected one version with a schema: %+v", crd.Spec.Versions)
	}
	return crd, *crd.Spec.Versions[0].Schema.OpenAPIV3Schema
}

func rules(v apiextensionsv1.ValidationRules) map[string]string {
	out := map[string]string{}
	for _, r := range v {
		out[r.Rule] = r.Message
	}
	return out
}

func TestWebhookSourceConnectionCRDShape(t *testing.T) {
	crd, schema := connectionSchema(t)
	if crd.Name != "webhooksourceconnections.hookbase.io" || crd.Spec.Group != "hookbase.io" ||
		crd.Spec.Names.Kind != "WebhookSourceConnection" || crd.Spec.Scope != apiextensionsv1.NamespaceScoped {
		t.Errorf("names = %+v, scope %s", crd.Spec.Names, crd.Spec.Scope)
	}
	v := crd.Spec.Versions[0]
	if v.Name != "v1alpha1" || !v.Served || !v.Storage || v.Subresources == nil || v.Subresources.Status == nil {
		t.Errorf("version = %s served=%v storage=%v subresources=%+v", v.Name, v.Served, v.Storage, v.Subresources)
	}

	spec := schema.Properties["spec"]
	if !reflect.DeepEqual(schema.Required, []string{"spec"}) {
		t.Errorf("required = %v", schema.Required)
	}
	if !reflect.DeepEqual(spec.Required, []string{"sourceRef", "provider", "credentialSecretRef"}) {
		t.Errorf("spec.required = %v", spec.Required)
	}
	var providers []string
	for _, e := range spec.Properties["provider"].Enum {
		providers = append(providers, strings.Trim(string(e.Raw), `"`))
	}
	if strings.Join(providers, ",") != "stripe,github,paddle" {
		t.Errorf("provider enum = %v", providers)
	}
	if !reflect.DeepEqual(spec.Properties["credentialSecretRef"].Required, []string{"name"}) {
		t.Errorf("credentialSecretRef must require name")
	}
	if spec.Properties["reconcileEnabled"].Type != "boolean" {
		t.Errorf("reconcileEnabled type = %q", spec.Properties["reconcileEnabled"].Type)
	}

	events := spec.Properties["events"]
	if events.MinItems == nil || *events.MinItems != 1 || events.MaxItems == nil || *events.MaxItems != 300 {
		t.Errorf("events minItems/maxItems = %v/%v", events.MinItems, events.MaxItems)
	}
	item := events.Items.Schema
	if item == nil || item.MaxLength == nil || *item.MaxLength != 100 || item.Pattern != `^(\*|[a-z0-9_]+(\.[a-z0-9_]+)*)$` {
		t.Errorf("events items = %+v", item)
	}
	if _, ok := rules(events.XValidations)["!self.exists(e, e == '*') || self.size() == 1"]; !ok {
		t.Errorf("events should allow \"*\" only alone: %+v", events.XValidations)
	}

	github := spec.Properties["github"]
	if _, ok := rules(github.XValidations)["has(self.org) ? !has(self.owner) && !has(self.repo) : has(self.owner) && has(self.repo)"]; !ok {
		t.Errorf("github should take owner and repo, or org: %+v", github.XValidations)
	}
	for _, f := range []string{"owner", "repo", "org"} {
		if github.Properties[f].Pattern == "" || github.Properties[f].MaxLength == nil {
			t.Errorf("github.%s should be bounded: %+v", f, github.Properties[f])
		}
	}

	var columns []string
	for _, c := range v.AdditionalPrinterColumns {
		columns = append(columns, c.Name)
	}
	if strings.Join(columns, ",") != "Source,Provider,Status,Account,Ready,Age" {
		t.Errorf("printer columns = %v", columns)
	}

	status := schema.Properties["status"]
	for _, f := range []string{"sourceId", "status", "environment", "accountLabel", "remoteId", "credentialHint",
		"credentialRefVersion", "observedGeneration", "lastSyncTime", "conditions"} {
		if _, ok := status.Properties[f]; !ok {
			t.Errorf("status.%s missing", f)
		}
	}
	for f := range status.Properties {
		if strings.Contains(strings.ToLower(f), "credential") && f != "credentialHint" && f != "credentialRefVersion" {
			t.Errorf("status must not have a field that could hold the key: %s", f)
		}
	}
}

// TestWebhookSourceConnectionCRDImmutabilityRules checks the spec-level transition rules: the
// has()-on-both-sides form, which also catches an optional field being added or removed.
func TestWebhookSourceConnectionCRDImmutabilityRules(t *testing.T) {
	_, schema := connectionSchema(t)
	got := rules(schema.Properties["spec"].XValidations)
	want := map[string]string{
		"self.sourceRef == oldSelf.sourceRef": "spec.sourceRef cannot change after creation",
		"self.provider == oldSelf.provider":   "spec.provider cannot change after creation",
		"has(self.events) == has(oldSelf.events) && (!has(self.events) || self.events == oldSelf.events)": "spec.events cannot be added, changed or removed after creation",
		"has(self.github) == has(oldSelf.github) && (!has(self.github) || self.github == oldSelf.github)": "spec.github cannot be added, changed or removed after creation",
		"self.provider == 'github' ? has(self.github) : !has(self.github)":                                "spec.github is required for provider github, and only allowed for it",
	}
	for rule, msg := range want {
		if got[rule] != msg {
			t.Errorf("spec rule %q: message %q, want %q", rule, got[rule], msg)
		}
	}
	if len(got) != len(want) {
		t.Errorf("spec has %d rules, want %d: %v", len(got), len(want), got)
	}
}

// TestWebhookSourceConnectionCRDMatchesMarkers checks that every CEL rule the Go type declares in
// a kubebuilder marker is in the hand-maintained CRD, so the two can't drift apart.
func TestWebhookSourceConnectionCRDMatchesMarkers(t *testing.T) {
	src, err := os.ReadFile("../api/v1alpha1/webhooksourceconnection_types.go")
	if err != nil {
		t.Fatal(err)
	}
	crd, err := os.ReadFile("../chart/templates/crds/hookbase.io_webhooksourceconnections.yaml")
	if err != nil {
		t.Fatal(err)
	}
	markers := regexp.MustCompile(`XValidation:rule="((?:[^"\\]|\\.)*)"`).FindAllStringSubmatch(string(src), -1)
	if len(markers) != 7 {
		t.Fatalf("expected 7 XValidation markers, found %d", len(markers))
	}
	for _, m := range markers {
		rule := strings.ReplaceAll(m[1], `\"`, `"`)
		if !strings.Contains(string(crd), rule) {
			t.Errorf("CRD is missing the rule %q", rule)
		}
	}
}

func TestWebhookSourceCRDHasConnectionStatus(t *testing.T) {
	crd := loadCRD(t, "hookbase.io_webhooksources.yaml")
	conn, ok := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["status"].Properties["connection"]
	if !ok {
		t.Fatal("status.connection missing from the WebhookSource CRD")
	}
	for _, f := range []string{"provider", "status", "environment", "reconcileEnabled"} {
		if _, ok := conn.Properties[f]; !ok {
			t.Errorf("status.connection.%s missing", f)
		}
	}
}

func TestWebhookSourceConnectionDeepCopy(t *testing.T) {
	now := metav1.Now()
	orig := &hookbasev1alpha1.WebhookSourceConnection{
		ObjectMeta: metav1.ObjectMeta{Name: "payments", Namespace: "default"},
		Spec: hookbasev1alpha1.WebhookSourceConnectionSpec{
			SourceRef:           "payments",
			Provider:            "github",
			CredentialSecretRef: hookbasev1alpha1.SecretKeyRef{Name: "token"},
			Events:              []hookbasev1alpha1.ProviderEventType{"push"},
			GitHub:              &hookbasev1alpha1.GitHubConnectionTarget{Owner: "acme", Repo: "api"},
			ReconcileEnabled:    ptr(true),
		},
		Status: hookbasev1alpha1.WebhookSourceConnectionStatus{
			Status:       "active",
			LastSyncTime: &now,
			Conditions:   []metav1.Condition{{Type: "Ready", Status: metav1.ConditionTrue}},
		},
	}
	cp := orig.DeepCopy()
	if !reflect.DeepEqual(orig, cp) {
		t.Fatal("copy differs")
	}
	cp.Spec.Events[0] = "pull_request"
	cp.Spec.GitHub.Repo = "web"
	*cp.Spec.ReconcileEnabled = false
	cp.Status.Conditions[0].Status = metav1.ConditionFalse
	if orig.Spec.Events[0] != "push" || orig.Spec.GitHub.Repo != "api" || !*orig.Spec.ReconcileEnabled ||
		orig.Status.Conditions[0].Status != metav1.ConditionTrue {
		t.Error("changing the copy changed the original")
	}

	src := &hookbasev1alpha1.WebhookSource{Status: hookbasev1alpha1.WebhookSourceStatus{
		Connection: &hookbasev1alpha1.SourceConnectionSummary{Provider: "stripe", Status: "active"},
	}}
	srcCopy := src.DeepCopy()
	srcCopy.Status.Connection.Status = "error"
	if src.Status.Connection.Status != "active" {
		t.Error("WebhookSource status.connection is shared with its copy")
	}
}
