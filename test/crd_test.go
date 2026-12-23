package test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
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
// the WebhookSource CRD carries status.connection; and the same for the shadow-traffic and
// header-auth fields of the WebhookDestination, WebhookRoute and WebhookSource CRDs. They don't
// evaluate the CEL rules (the CI crds job does, on a real API server).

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

func versionSchema(t *testing.T, file string) (apiextensionsv1.CustomResourceDefinitionVersion, apiextensionsv1.JSONSchemaProps) {
	t.Helper()
	crd := loadCRD(t, file)
	if len(crd.Spec.Versions) != 1 || crd.Spec.Versions[0].Schema == nil {
		t.Fatalf("%s: expected one version with a schema", file)
	}
	return crd.Spec.Versions[0], *crd.Spec.Versions[0].Schema.OpenAPIV3Schema
}

func enumValues(p apiextensionsv1.JSONSchemaProps) string {
	var out []string
	for _, e := range p.Enum {
		out = append(out, strings.Trim(string(e.Raw), `"`))
	}
	return strings.Join(out, ",")
}

func printerColumns(v apiextensionsv1.CustomResourceDefinitionVersion) string {
	var out []string
	for _, c := range v.AdditionalPrinterColumns {
		out = append(out, c.Name+"="+c.JSONPath)
	}
	return strings.Join(out, " ")
}

func TestWebhookDestinationCRDPurpose(t *testing.T) {
	v, schema := versionSchema(t, "hookbase.io_webhookdestinations.yaml")
	spec := schema.Properties["spec"]
	purpose := spec.Properties["purpose"]
	if purpose.Type != "string" || enumValues(purpose) != "live,shadow" || purpose.Default != nil {
		t.Errorf("spec.purpose = %+v (enum %s)", purpose, enumValues(purpose))
	}
	want := map[string]string{
		"(has(self.purpose) ? self.purpose : '') == (has(oldSelf.purpose) ? oldSelf.purpose : '')": "spec.purpose cannot be added, changed or removed after creation",
	}
	if got := rules(spec.XValidations); !reflect.DeepEqual(got, want) {
		t.Errorf("spec rules = %v", got)
	}
	if schema.Properties["status"].Properties["purpose"].Type != "string" {
		t.Error("status.purpose missing")
	}
	if !strings.Contains(printerColumns(v), "Purpose=.status.purpose") {
		t.Errorf("printer columns = %s", printerColumns(v))
	}
}

func TestWebhookRouteCRDSampleRate(t *testing.T) {
	v, schema := versionSchema(t, "hookbase.io_webhookroutes.yaml")
	rate := schema.Properties["spec"].Properties["sampleRate"]
	if rate.Type != "string" || rate.Pattern != `^[01](\.[0-9]{1,4})?$` || rate.MaxLength == nil || *rate.MaxLength != 6 || rate.Default != nil {
		t.Errorf("spec.sampleRate = %+v", rate)
	}
	if got := rules(rate.XValidations); !reflect.DeepEqual(got, map[string]string{
		"double(self) >= 0.0001 && double(self) <= 1.0": "spec.sampleRate must be from 0.0001 to 1",
	}) {
		t.Errorf("spec.sampleRate rules = %v", got)
	}
	pattern := regexp.MustCompile(rate.Pattern)
	for value, ok := range map[string]bool{"1": true, "0.25": true, "0.0001": true, "1.0000": true, "0.00001": false, ".5": false, "2": false, "0.5e1": false} {
		if pattern.MatchString(value) != ok {
			t.Errorf("pattern on %q = %v, want %v", value, !ok, ok)
		}
	}
	status := schema.Properties["status"]
	for _, f := range []string{"mode", "sampleRate"} {
		if status.Properties[f].Type != "string" {
			t.Errorf("status.%s missing", f)
		}
	}
	if !strings.Contains(printerColumns(v), "Mode=.status.mode") {
		t.Errorf("printer columns = %s", printerColumns(v))
	}
}

func TestWebhookSourceCRDVerification(t *testing.T) {
	v, schema := versionSchema(t, "hookbase.io_webhooksources.yaml")
	spec := schema.Properties["spec"]
	if method := spec.Properties["verificationMethod"]; method.Type != "string" || enumValues(method) != "signature,bearer,basic,header" || method.Default != nil {
		t.Errorf("spec.verificationMethod = %+v", method)
	}
	header := spec.Properties["verificationHeader"]
	if header.Type != "string" || header.MinLength == nil || *header.MinLength != 1 || header.MaxLength == nil || *header.MaxLength != 100 {
		t.Errorf("spec.verificationHeader = %+v", header)
	}
	got := rules(spec.XValidations)
	if got["has(self.verificationMethod) && self.verificationMethod == 'header' ? has(self.verificationHeader) : !has(self.verificationHeader)"] !=
		"spec.verificationHeader is required for verificationMethod header, and only allowed for it" {
		t.Errorf("spec rules = %v", got)
	}
	if len(got) != 2 {
		t.Errorf("spec has %d rules, want 2 (catalogProvider, verificationHeader): %v", len(got), got)
	}
	status := schema.Properties["status"]
	for _, f := range []string{"verificationMethod", "verificationHeader"} {
		if status.Properties[f].Type != "string" {
			t.Errorf("status.%s missing", f)
		}
	}
	if !strings.Contains(printerColumns(v), "Verification=.status.verificationMethod") {
		t.Errorf("printer columns = %s", printerColumns(v))
	}
}

// TestCRDsMatchMarkers checks that every CEL rule a Go type declares in a kubebuilder marker is
// in its hand-maintained CRD. The markers write an empty string as \"\" (gofmt would turn a doubled
// single quote in a comment into a typographic quote), the CRDs as a pair of single quotes, and CEL
// reads both the same.
func TestCRDsMatchMarkers(t *testing.T) {
	for _, tc := range []struct {
		types, crd string
		markers    int
	}{
		{"webhookdestination_types.go", "hookbase.io_webhookdestinations.yaml", 1},
		{"webhookroute_types.go", "hookbase.io_webhookroutes.yaml", 1},
		{"webhooksource_types.go", "hookbase.io_webhooksources.yaml", 2},
	} {
		src, err := os.ReadFile("../api/v1alpha1/" + tc.types)
		if err != nil {
			t.Fatal(err)
		}
		crd, err := os.ReadFile("../chart/templates/crds/" + tc.crd)
		if err != nil {
			t.Fatal(err)
		}
		markers := regexp.MustCompile(`XValidation:rule="((?:[^"\\]|\\.)*)"`).FindAllStringSubmatch(string(src), -1)
		if len(markers) != tc.markers {
			t.Errorf("%s: expected %d XValidation markers, found %d", tc.types, tc.markers, len(markers))
		}
		for _, m := range markers {
			rule := strings.ReplaceAll(m[1], `\"`, `'`)
			if !strings.Contains(string(crd), rule) {
				t.Errorf("%s is missing the rule %q", tc.crd, rule)
			}
		}
	}
}

// fieldDoc returns the doc comment of a struct field in api/v1alpha1, identified by its JSON name,
// with its lines joined by spaces and its kubebuilder marker lines left out, and the markers.
func fieldDoc(t *testing.T, file, typeName, jsonName string) (string, []string) {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "../api/v1alpha1/"+file, nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	var doc *ast.CommentGroup
	ast.Inspect(f, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok || ts.Name.Name != typeName {
			return true
		}
		for _, field := range ts.Type.(*ast.StructType).Fields.List {
			if field.Tag != nil && strings.Contains(field.Tag.Value, `json:"`+jsonName+`,`) {
				doc = field.Doc
			}
		}
		return false
	})
	if doc == nil {
		t.Fatalf("%s.%s has no doc comment", typeName, jsonName)
	}
	var words, markers []string
	for _, line := range strings.Split(strings.TrimSpace(doc.Text()), "\n") {
		if strings.HasPrefix(line, "+") {
			markers = append(markers, line)
		} else {
			words = append(words, line)
		}
	}
	return strings.Join(words, " "), markers
}

// TestWebhookDestinationCRDBatchFields checks the bounds of batchSize and batchWindowSeconds, the
// API's own (it refuses anything else with 400), and that each CRD description is its Go comment.
func TestWebhookDestinationCRDBatchFields(t *testing.T) {
	_, schema := versionSchema(t, "hookbase.io_webhookdestinations.yaml")
	spec := schema.Properties["spec"]
	for _, tc := range []struct {
		field    string
		min, max float64
	}{
		{"batchSize", 1, 1000},
		{"batchWindowSeconds", 0, 300},
	} {
		p := spec.Properties[tc.field]
		if p.Type != "integer" || p.Minimum == nil || *p.Minimum != tc.min || p.Maximum == nil || *p.Maximum != tc.max {
			t.Errorf("spec.%s = %+v, want an integer from %v to %v", tc.field, p, tc.min, tc.max)
		}
		doc, markers := fieldDoc(t, "webhookdestination_types.go", "WebhookDestinationSpec", tc.field)
		if p.Description != doc {
			t.Errorf("spec.%s description is not the Go comment:\n crd: %q\n  go: %q", tc.field, p.Description, doc)
		}
		for _, m := range []string{
			fmt.Sprintf("+kubebuilder:validation:Minimum=%v", tc.min),
			fmt.Sprintf("+kubebuilder:validation:Maximum=%v", tc.max),
		} {
			if !strings.Contains(strings.Join(markers, "\n"), m) {
				t.Errorf("%s: missing marker %s (has %v)", tc.field, m, markers)
			}
		}
	}
}

// loadCRDNamed reads one CRD from a chart template that holds several, dropping its Helm template
// lines.
func loadCRDNamed(t *testing.T, file, name string) *apiextensionsv1.CustomResourceDefinition {
	t.Helper()
	raw, err := os.ReadFile("../chart/templates/crds/" + file)
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range regexp.MustCompile(`(?m)^---\s*$`).Split(string(raw), -1) {
		var kept []string
		for _, line := range strings.Split(doc, "\n") {
			if !strings.Contains(line, "{{") {
				kept = append(kept, line)
			}
		}
		var crd apiextensionsv1.CustomResourceDefinition
		if err := yaml.UnmarshalStrict([]byte(strings.Join(kept, "\n")), &crd); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if crd.Name == name {
			return &crd
		}
	}
	t.Fatalf("%s has no CRD %s", file, name)
	return nil
}

// TestWebhookFilterCRDIsActive checks spec.isActive in the hand-maintained WebhookFilter CRD
// against its Go field: an optional boolean defaulting to true, described by the Go comment.
func TestWebhookFilterCRDIsActive(t *testing.T) {
	crd := loadCRDNamed(t, "hookbase.io_remaining.yaml", "webhookfilters.hookbase.io")
	if len(crd.Spec.Versions) != 1 || crd.Spec.Versions[0].Schema == nil {
		t.Fatal("expected one version with a schema")
	}
	spec := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"]
	p := spec.Properties["isActive"]
	if p.Type != "boolean" || p.Default == nil || string(p.Default.Raw) != "true" {
		t.Errorf("spec.isActive = %+v, want a boolean defaulting to true", p)
	}
	for _, r := range spec.Required {
		if r == "isActive" {
			t.Error("spec.isActive must be optional")
		}
	}
	doc, markers := fieldDoc(t, "webhookfilter_types.go", "WebhookFilterSpec", "isActive")
	if p.Description != doc {
		t.Errorf("spec.isActive description is not the Go comment:\n crd: %q\n  go: %q", p.Description, doc)
	}
	if !reflect.DeepEqual(markers, []string{"+kubebuilder:default=true", "+optional"}) {
		t.Errorf("markers = %v", markers)
	}

	on := true
	orig := &hookbasev1alpha1.WebhookFilter{Spec: hookbasev1alpha1.WebhookFilterSpec{IsActive: &on}}
	cp := orig.DeepCopy()
	*cp.Spec.IsActive = false
	if !*orig.Spec.IsActive {
		t.Error("WebhookFilter spec.isActive is shared with its copy")
	}
}
