package test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	hookbasev1alpha1 "github.com/hookbase/hookbase-operator/api/v1alpha1"
	"sigs.k8s.io/yaml"
)

// filterOperators are the operators the API accepts in a filter or route condition; it refuses
// any other with 400 when the filter or route is saved.
var filterOperators = map[string]bool{
	"equals": true, "not_equals": true, "contains": true, "starts_with": true, "ends_with": true,
	"exists": true, "not_exists": true, "greater_than": true, "less_than": true, "regex": true,
}

// TestSampleFilterConditions checks every WebhookRoute and WebhookFilter condition in
// config/samples: its operator is one the API accepts, and its field is not under "headers".
// Conditions read only the payload, so a field such as headers.x-github-event reads a payload
// field named "headers" and never matches.
func TestSampleFilterConditions(t *testing.T) {
	files, err := filepath.Glob("../config/samples/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	separator := regexp.MustCompile(`(?m)^---\s*$`)
	checked := 0
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for i, doc := range separator.Split(string(raw), -1) {
			var meta struct {
				Kind string `json:"kind"`
			}
			if err := yaml.Unmarshal([]byte(doc), &meta); err != nil {
				t.Fatalf("%s, document %d: %v", file, i, err)
			}
			var conditions []hookbasev1alpha1.FilterCondition
			switch meta.Kind {
			case "WebhookRoute":
				var route hookbasev1alpha1.WebhookRoute
				if err := yaml.UnmarshalStrict([]byte(doc), &route); err != nil {
					t.Fatalf("%s, document %d: %v", file, i, err)
				}
				conditions = route.Spec.FilterConditions
			case "WebhookFilter":
				var filter hookbasev1alpha1.WebhookFilter
				if err := yaml.UnmarshalStrict([]byte(doc), &filter); err != nil {
					t.Fatalf("%s, document %d: %v", file, i, err)
				}
				conditions = filter.Spec.Conditions
			}
			for _, c := range conditions {
				checked++
				if !filterOperators[c.Operator] {
					t.Errorf("%s, document %d: operator %q is not one the API accepts", file, i, c.Operator)
				}
				if c.Field == "headers" || strings.HasPrefix(c.Field, "headers.") {
					t.Errorf("%s, document %d: field %q reads the payload, not the request headers", file, i, c.Field)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no filter conditions found in config/samples")
	}
}
