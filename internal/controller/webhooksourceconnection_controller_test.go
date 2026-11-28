package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	hookbasesdk "github.com/HookbaseApp/hookbase-go"
	"github.com/go-logr/logr"
	hookbasev1alpha1 "github.com/hookbase/hookbase-operator/api/v1alpha1"
	"github.com/hookbase/hookbase-operator/internal/hookbase"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

// Fake provider keys, hyphenated so they can't be mistaken for real ones.
const (
	fakeStripeKey        = "rk_test_FAKE-qz7Xv-Wq4mJ-9dLr-T2c8"
	fakeStripeKeyRotated = "rk_test_FAKE-Hn3Lp-Xc5Vb-7tQw-K9e4"
)

// fakeHint is the API's credentialHint for a fake key: the prefix and the last 4 characters.
func fakeHint(key string) string {
	return "rk_test_…" + key[len(key)-4:]
}

// connResponse is a canned answer for the next request with a method, in place of the default.
type connResponse struct {
	status int
	body   interface{}
	// then runs before the answer is written, under the lock (to change the connection as the
	// real API would have).
	then func(a *connectionAPI)
	// withConnection answers {"connection": <the connection after then>} plus these fields, in
	// place of body.
	withConnection map[string]interface{}
	// drop closes the connection without an answer, as a timeout or a network failure looks to
	// the client.
	drop bool
}

// connectionAPI stands in for /api/sources/src_1/connection. By default it behaves like the API:
// GET answers the current connection (null when there is none), PUT connects, PATCH updates,
// DELETE disconnects. Queued responses replace the default for the next request of a method.
type connectionAPI struct {
	mu         sync.Mutex
	connection map[string]interface{}
	queued     map[string][]connResponse
	requests   []recorded
	rawBodies  []string
}

func (a *connectionAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	var body map[string]interface{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &body)
	}
	a.requests = append(a.requests, recorded{Method: r.Method, Path: r.URL.Path, Body: body})
	a.rawBodies = append(a.rawBodies, string(raw))
	w.Header().Set("Content-Type", "application/json")

	if r.URL.Path != "/api/sources/src_1/connection" {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"error": "Source not found", "code": "NOT_FOUND"})
		return
	}
	if q := a.queued[r.Method]; len(q) > 0 {
		a.queued[r.Method] = q[1:]
		resp := q[0]
		if resp.then != nil {
			resp.then(a)
		}
		if resp.drop {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		}
		body := resp.body
		if resp.withConnection != nil {
			out := map[string]interface{}{"connection": a.connection}
			for k, v := range resp.withConnection {
				out[k] = v
			}
			body = out
		}
		w.WriteHeader(resp.status)
		_ = json.NewEncoder(w).Encode(body)
		return
	}

	switch r.Method {
	case "GET":
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"connection": a.connection})
	case "PUT":
		a.connect(body)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"connection": a.connection, "warnings": []string{}})
	case "PATCH":
		if a.connection == nil {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"error": "Source is not connected", "code": "NOT_CONNECTED"})
			return
		}
		if key, ok := body["credential"].(string); ok {
			a.connection["credentialHint"] = fakeHint(key)
			a.connection["status"] = "active"
		}
		if v, ok := body["reconcileEnabled"]; ok {
			a.connection["reconcileEnabled"] = v
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"connection": a.connection})
	case "DELETE":
		if a.connection == nil {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"error": "Source is not connected", "code": "NOT_CONNECTED"})
			return
		}
		a.connection = nil
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"success": true, "remoteRemoved": true, "retrying": false})
	}
}

// connect makes the connection a PUT with body would.
func (a *connectionAPI) connect(body map[string]interface{}) {
	key, _ := body["credential"].(string)
	events := body["events"]
	if events == nil {
		events = []string{"*"}
	}
	a.connection = map[string]interface{}{
		"id":               "conn_1",
		"provider":         body["provider"],
		"environment":      "test",
		"status":           "active",
		"credentialHint":   fakeHint(key),
		"accountLabel":     "Stripe (test mode)",
		"remoteId":         "we_fake_1",
		"events":           events,
		"reconcileEnabled": true,
	}
}

func (a *connectionAPI) queue(method string, resp connResponse) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.queued == nil {
		a.queued = map[string][]connResponse{}
	}
	a.queued[method] = append(a.queued[method], resp)
}

func (a *connectionAPI) count(method string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, r := range a.requests {
		if r.Method == method {
			n++
		}
	}
	return n
}

func (a *connectionAPI) last(method string) recorded {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := len(a.requests) - 1; i >= 0; i-- {
		if a.requests[i].Method == method {
			return a.requests[i]
		}
	}
	return recorded{}
}

// logCapture is a logr sink that keeps every line, at every verbosity, with its values.
type logCapture struct {
	mu     *sync.Mutex
	buf    *bytes.Buffer
	values []interface{}
}

func newLogCapture() *logCapture { return &logCapture{mu: &sync.Mutex{}, buf: &bytes.Buffer{}} }

func (l *logCapture) Init(logr.RuntimeInfo)  {}
func (l *logCapture) Enabled(level int) bool { return true }
func (l *logCapture) Info(level int, msg string, kv ...interface{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(l.buf, "INFO %s %v %v\n", msg, l.values, kv)
}
func (l *logCapture) Error(err error, msg string, kv ...interface{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(l.buf, "ERROR %s err=%v %v %v\n", msg, err, l.values, kv)
}
func (l *logCapture) WithValues(kv ...interface{}) logr.LogSink {
	return &logCapture{mu: l.mu, buf: l.buf, values: append(append([]interface{}{}, l.values...), kv...)}
}
func (l *logCapture) WithName(string) logr.LogSink { return l }

func (l *logCapture) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

type connHarness struct {
	t      *testing.T
	api    *connectionAPI
	k8s    client.Client
	rec    *WebhookSourceConnectionReconciler
	events *record.FakeRecorder
	logs   *logCapture
	seen   []string // events drained so far
}

func stripeConnSpec() hookbasev1alpha1.WebhookSourceConnectionSpec {
	return hookbasev1alpha1.WebhookSourceConnectionSpec{
		SourceRef:           "payments",
		Provider:            "stripe",
		CredentialSecretRef: hookbasev1alpha1.SecretKeyRef{Name: "stripe-key"},
		Events:              []hookbasev1alpha1.ProviderEventType{"invoice.paid", "checkout.session.completed"},
	}
}

// newConnHarness sets up a synced WebhookSource "payments" (src_1) with sourceProvider, the
// Secret "stripe-key" holding fakeStripeKey, and the connection "payments" with spec.
func newConnHarness(t *testing.T, sourceProvider string, spec hookbasev1alpha1.WebhookSourceConnectionSpec) *connHarness {
	t.Helper()
	api := &connectionAPI{}
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := hookbasev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	source := &hookbasev1alpha1.WebhookSource{
		ObjectMeta: metav1.ObjectMeta{Name: "payments", Namespace: "default", UID: types.UID("source-uid")},
		Spec:       hookbasev1alpha1.WebhookSourceSpec{Name: "Payments", Provider: sourceProvider},
		Status:     hookbasev1alpha1.WebhookSourceStatus{SourceID: "src_1", Provider: sourceProvider},
	}
	secret := userSecret("stripe-key", map[string]string{"credential": fakeStripeKey + "\n"})
	conn := &hookbasev1alpha1.WebhookSourceConnection{
		ObjectMeta: metav1.ObjectMeta{Name: "payments", Namespace: "default", Generation: 1},
		Spec:       spec,
	}
	k8s := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&hookbasev1alpha1.WebhookSource{}, &hookbasev1alpha1.WebhookSourceConnection{}).
		WithIndex(&hookbasev1alpha1.WebhookSourceConnection{}, credentialSecretIndex, indexCredentialSecret).
		WithObjects(source, secret, conn).
		Build()

	events := record.NewFakeRecorder(100)
	rec := &WebhookSourceConnectionReconciler{
		Client:        k8s,
		Scheme:        scheme,
		ClientManager: hookbase.NewClientManager(k8s, server.URL, "whr_bootstrap_test_key"),
		Recorder:      events,
	}
	return &connHarness{t: t, api: api, k8s: k8s, rec: rec, events: events, logs: newLogCapture()}
}

var connKey = types.NamespacedName{Namespace: "default", Name: "payments"}

// reconcile runs the reconciler once, logging into the capture, and returns its result and the
// refreshed connection (nil once it is gone).
func (h *connHarness) reconcile() (ctrl.Result, *hookbasev1alpha1.WebhookSourceConnection) {
	h.t.Helper()
	ctx := log.IntoContext(context.Background(), logr.New(h.logs))
	res, err := h.rec.Reconcile(ctx, ctrl.Request{NamespacedName: connKey})
	if err != nil {
		h.t.Fatalf("reconcile: %v", err)
	}
	return res, h.get()
}

// sync runs the first reconcile, which only adds the finalizer, and then the one that does the
// work.
func (h *connHarness) sync() (ctrl.Result, *hookbasev1alpha1.WebhookSourceConnection) {
	h.t.Helper()
	res, got := h.reconcile()
	if !res.Requeue || !strings.Contains(strings.Join(got.Finalizers, ","), hookbasev1alpha1.Finalizer) {
		h.t.Fatalf("first reconcile should add the finalizer and requeue: %+v %v", res, got.Finalizers)
	}
	return h.reconcile()
}

func (h *connHarness) get() *hookbasev1alpha1.WebhookSourceConnection {
	h.t.Helper()
	var got hookbasev1alpha1.WebhookSourceConnection
	err := h.k8s.Get(context.Background(), connKey, &got)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return &got
}

// drainEvents returns the events recorded since the last call.
func (h *connHarness) drainEvents() []string {
	var out []string
	for {
		select {
		case e := <-h.events.Events:
			out = append(out, e)
			h.seen = append(h.seen, e)
		default:
			return out
		}
	}
}

func (h *connHarness) rotateKey(key string) {
	h.t.Helper()
	var s corev1.Secret
	if err := h.k8s.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: "stripe-key"}, &s); err != nil {
		h.t.Fatal(err)
	}
	s.Data["credential"] = []byte(key)
	if err := h.k8s.Update(context.Background(), &s); err != nil {
		h.t.Fatal(err)
	}
}

func (h *connHarness) secretVersion() string {
	h.t.Helper()
	var s corev1.Secret
	if err := h.k8s.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: "stripe-key"}, &s); err != nil {
		h.t.Fatal(err)
	}
	return s.ResourceVersion
}

func connReady(conn *hookbasev1alpha1.WebhookSourceConnection) *metav1.Condition {
	return meta.FindStatusCondition(conn.Status.Conditions, string(hookbasev1alpha1.ConditionReady))
}

// requireNoKey fails if the key shows up anywhere the operator writes: logs, events, status or
// the resource as a whole.
func (h *connHarness) requireNoKey(keys ...string) {
	h.t.Helper()
	h.drainEvents()
	var dumped []byte
	if got := h.get(); got != nil {
		dumped, _ = json.Marshal(got)
	}
	for _, key := range keys {
		if strings.Contains(h.logs.String(), key) {
			h.t.Errorf("logs carry the key:\n%s", h.logs.String())
		}
		for _, e := range h.seen {
			if strings.Contains(e, key) {
				h.t.Errorf("event carries the key: %q", e)
			}
		}
		if bytes.Contains(dumped, []byte(key)) {
			h.t.Errorf("resource carries the key: %s", dumped)
		}
	}
}

func TestConnectionCreateSendsOnePUTWithTheKey(t *testing.T) {
	h := newConnHarness(t, "stripe", stripeConnSpec())
	res, got := h.sync()

	if n := h.api.count("PUT"); n != 1 {
		t.Fatalf("expected one PUT, got %d", n)
	}
	body := h.api.last("PUT").Body
	if body["credential"] != fakeStripeKey {
		t.Errorf("PUT should carry the key from the Secret, trimmed")
	}
	if body["provider"] != "stripe" {
		t.Errorf("PUT provider = %v", body["provider"])
	}
	if events, _ := body["events"].([]interface{}); len(events) != 2 || events[0] != "invoice.paid" {
		t.Errorf("PUT events = %v", body["events"])
	}
	if _, ok := body["githubRepository"]; ok {
		t.Errorf("no GitHub target for stripe: %v", body)
	}
	if n := h.api.count("PATCH"); n != 0 {
		t.Errorf("a new connection needs no update, got %d PATCHes", n)
	}

	c := connReady(got)
	if c == nil || c.Status != metav1.ConditionTrue || c.Reason != "Connected" {
		t.Fatalf("Ready = %+v", c)
	}
	st := got.Status
	if st.Status != "active" || st.Environment != "test" || st.AccountLabel != "Stripe (test mode)" || st.RemoteID != "we_fake_1" ||
		st.CredentialHint != fakeHint(fakeStripeKey) || st.SourceID != "src_1" || st.ObservedGeneration != 1 {
		t.Errorf("status = %+v", st)
	}
	if st.CredentialRefVersion != h.secretVersion() {
		t.Errorf("credentialRefVersion = %q, want the Secret's %q", st.CredentialRefVersion, h.secretVersion())
	}
	if len(got.OwnerReferences) != 1 || got.OwnerReferences[0].UID != "source-uid" || got.OwnerReferences[0].Kind != "WebhookSource" {
		t.Errorf("ownerReferences = %+v", got.OwnerReferences)
	}
	if got.OwnerReferences[0].Controller != nil && *got.OwnerReferences[0].Controller {
		t.Errorf("the owner reference should not be a controller reference")
	}
	if res.RequeueAfter != h.rec.RequeueAfter {
		t.Errorf("RequeueAfter = %v", res.RequeueAfter)
	}

	// The next reconcile reads and changes nothing.
	h.reconcile()
	if h.api.count("PUT") != 1 || h.api.count("PATCH") != 0 {
		t.Errorf("a synced connection should only be read: %d PUT, %d PATCH", h.api.count("PUT"), h.api.count("PATCH"))
	}
	h.requireNoKey(fakeStripeKey)
}

func TestConnectionGitHubTarget(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target hookbasev1alpha1.GitHubConnectionTarget
		field  string
		want   string
	}{
		{"repository", hookbasev1alpha1.GitHubConnectionTarget{Owner: "acme", Repo: "api"}, "githubRepository", "acme/api"},
		{"organization", hookbasev1alpha1.GitHubConnectionTarget{Org: "acme"}, "githubOrganization", "acme"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := stripeConnSpec()
			spec.Provider = "github"
			spec.Events = nil
			target := tc.target
			spec.GitHub = &target
			h := newConnHarness(t, "github", spec)
			h.sync()
			body := h.api.last("PUT").Body
			if body[tc.field] != tc.want {
				t.Errorf("PUT %s = %v, want %q: %v", tc.field, body[tc.field], tc.want, body)
			}
			if _, ok := body["events"]; ok {
				t.Errorf("events omitted from the spec should be omitted from the PUT: %v", body)
			}
		})
	}
}

func TestConnectionAdoptsAnExistingConnection(t *testing.T) {
	h := newConnHarness(t, "stripe", stripeConnSpec())
	h.api.connect(map[string]interface{}{"provider": "stripe", "credential": fakeStripeKey})
	_, got := h.sync()

	if n := h.api.count("PUT"); n != 0 {
		t.Fatalf("adopting must not connect again, got %d PUTs", n)
	}
	if n := h.api.count("PATCH"); n != 0 {
		t.Errorf("the connection already holds this key; got %d PATCHes", n)
	}
	if c := connReady(got); c == nil || c.Status != metav1.ConditionTrue {
		t.Fatalf("Ready = %+v", c)
	}
	if got.Status.CredentialRefVersion != h.secretVersion() || got.Status.RemoteID != "we_fake_1" {
		t.Errorf("status = %+v", got.Status)
	}
}

func TestConnectionAdoptWithADifferentKeySendsIt(t *testing.T) {
	h := newConnHarness(t, "stripe", stripeConnSpec())
	h.api.connect(map[string]interface{}{"provider": "stripe", "credential": fakeStripeKeyRotated})
	_, got := h.sync()
	if h.api.count("PUT") != 0 || h.api.count("PATCH") != 1 {
		t.Fatalf("expected no PUT and one PATCH, got %d and %d", h.api.count("PUT"), h.api.count("PATCH"))
	}
	if h.api.last("PATCH").Body["credential"] != fakeStripeKey {
		t.Errorf("PATCH should carry the Secret's key")
	}
	if got.Status.CredentialHint != fakeHint(fakeStripeKey) {
		t.Errorf("credentialHint = %q", got.Status.CredentialHint)
	}
}

func TestConnectionPendingRequeuesShortly(t *testing.T) {
	h := newConnHarness(t, "stripe", stripeConnSpec())
	h.api.connect(map[string]interface{}{"provider": "stripe", "credential": fakeStripeKey})
	h.api.connection["status"] = "pending"
	res, got := h.sync()
	if h.api.count("PUT") != 0 || h.api.count("PATCH") != 0 {
		t.Fatalf("a pending connection is waited on: %d PUT, %d PATCH", h.api.count("PUT"), h.api.count("PATCH"))
	}
	if res.RequeueAfter != connectionPendingRequeue {
		t.Errorf("RequeueAfter = %v", res.RequeueAfter)
	}
	if c := connReady(got); c == nil || c.Status != metav1.ConditionFalse || c.Reason != "Pending" {
		t.Errorf("Ready = %+v", c)
	}
}

func TestConnectionOutcomeUnknownReadsInsteadOfConnectingAgain(t *testing.T) {
	outcomeUnknown := map[string]interface{}{
		"error": "Hookbase couldn't confirm whether the connection was made",
		"code":  "CONNECT_OUTCOME_UNKNOWN",
	}

	t.Run("connected after all", func(t *testing.T) {
		h := newConnHarness(t, "stripe", stripeConnSpec())
		h.api.queue("PUT", connResponse{status: http.StatusServiceUnavailable, body: outcomeUnknown, then: func(a *connectionAPI) {
			a.connect(map[string]interface{}{"provider": "stripe", "credential": fakeStripeKey})
		}})
		_, got := h.sync()
		if n := h.api.count("PUT"); n != 1 {
			t.Fatalf("expected one PUT, got %d", n)
		}
		if n := h.api.count("GET"); n != 2 {
			t.Errorf("expected the connection read before and after the PUT, got %d GETs", n)
		}
		if c := connReady(got); c == nil || c.Status != metav1.ConditionTrue {
			t.Errorf("Ready = %+v", c)
		}
		if got.Status.CredentialRefVersion != h.secretVersion() || h.api.count("PATCH") != 0 {
			t.Errorf("the adopted connection holds the key; version %q, %d PATCHes", got.Status.CredentialRefVersion, h.api.count("PATCH"))
		}
	})

	t.Run("not there yet", func(t *testing.T) {
		h := newConnHarness(t, "stripe", stripeConnSpec())
		h.api.queue("PUT", connResponse{status: http.StatusServiceUnavailable, body: outcomeUnknown})
		res, got := h.sync()
		if n := h.api.count("PUT"); n != 1 {
			t.Fatalf("expected one PUT, got %d", n)
		}
		if n := h.api.count("GET"); n != 2 {
			t.Errorf("expected a GET after the PUT, got %d GETs", n)
		}
		if res.RequeueAfter != connectionOutcomeUnknownRequeue {
			t.Errorf("RequeueAfter = %v", res.RequeueAfter)
		}
		if c := connReady(got); c == nil || c.Reason != "ConnectOutcomeUnknown" {
			t.Errorf("Ready = %+v", c)
		}
	})

	t.Run("connection dropped", func(t *testing.T) {
		h := newConnHarness(t, "stripe", stripeConnSpec())
		// The answer never arrives (a timeout looks the same to the client), but the connect
		// went through.
		h.api.queue("PUT", connResponse{drop: true, then: func(a *connectionAPI) {
			a.connect(map[string]interface{}{"provider": "stripe", "credential": fakeStripeKey})
		}})
		_, got := h.sync()
		if n := h.api.count("PUT"); n != 1 {
			t.Fatalf("expected one PUT, got %d", n)
		}
		if c := connReady(got); c == nil || c.Status != metav1.ConditionTrue {
			t.Errorf("Ready = %+v", c)
		}
	})
}

func TestConnectionSecretRotationSendsOnePATCHWithTheKey(t *testing.T) {
	h := newConnHarness(t, "stripe", stripeConnSpec())
	h.sync()
	h.rotateKey(fakeStripeKeyRotated)
	_, got := h.reconcile()

	if n := h.api.count("PATCH"); n != 1 {
		t.Fatalf("expected one PATCH, got %d", n)
	}
	body := h.api.last("PATCH").Body
	if body["credential"] != fakeStripeKeyRotated {
		t.Errorf("PATCH should carry the new key")
	}
	if _, ok := body["reconcileEnabled"]; ok {
		t.Errorf("a key rotation sends only the key: %v", body)
	}
	if got.Status.CredentialRefVersion != h.secretVersion() || got.Status.CredentialHint != fakeHint(fakeStripeKeyRotated) {
		t.Errorf("status = %+v", got.Status)
	}
	if h.api.count("PUT") != 1 {
		t.Errorf("a rotation must not connect again")
	}

	// A change to the Secret that keeps the key sends nothing.
	h.rotateKey(fakeStripeKeyRotated + "\n")
	h.reconcile()
	if n := h.api.count("PATCH"); n != 1 {
		t.Errorf("the same key must not be sent again; got %d PATCHes", n)
	}
	h.requireNoKey(fakeStripeKey, fakeStripeKeyRotated)
}

func TestConnectionReconcileEnabledChangeSendsOnlyThatField(t *testing.T) {
	h := newConnHarness(t, "stripe", stripeConnSpec())
	h.sync()
	conn := h.get()
	conn.Spec.ReconcileEnabled = boolPtr(false)
	if err := h.k8s.Update(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	h.reconcile()

	if n := h.api.count("PATCH"); n != 1 {
		t.Fatalf("expected one PATCH, got %d", n)
	}
	body := h.api.last("PATCH").Body
	if _, ok := body["credential"]; ok {
		t.Errorf("turning recovery off must not send the key")
	}
	if v, ok := body["reconcileEnabled"]; !ok || v != false || len(body) != 1 {
		t.Errorf("PATCH body = %v, want only reconcileEnabled: false", body)
	}
	h.reconcile()
	if n := h.api.count("PATCH"); n != 1 {
		t.Errorf("recovery is already off; got %d PATCHes", n)
	}
}

func TestConnectionRateLimitRequeuesAfterRetryAfter(t *testing.T) {
	h := newConnHarness(t, "stripe", stripeConnSpec())
	h.api.queue("PUT", connResponse{status: http.StatusTooManyRequests, body: map[string]interface{}{
		"error": "Too many connection attempts", "code": "RATE_LIMITED", "retryAfter": 42,
	}})
	res, got := h.sync()
	if n := h.api.count("PUT"); n != 1 {
		t.Fatalf("a 429 is not retried in the worker; got %d PUTs", n)
	}
	if res.RequeueAfter != 42*time.Second {
		t.Errorf("RequeueAfter = %v, want 42s", res.RequeueAfter)
	}
	if c := connReady(got); c == nil || c.Status != metav1.ConditionFalse || c.Reason != "RateLimited" {
		t.Errorf("Ready = %+v", c)
	}
}

func TestConnectionProviderMismatchDoesNotConnect(t *testing.T) {
	h := newConnHarness(t, "generic", stripeConnSpec())
	_, got := h.sync()
	if h.api.count("PUT") != 0 {
		t.Fatalf("a source with another provider can't connect; the PUT should not be spent")
	}
	if c := connReady(got); c == nil || c.Reason != "ProviderMismatch" || !strings.Contains(c.Message, `"generic"`) {
		t.Errorf("Ready = %+v", c)
	}
}

func TestConnectionRejectedKeyBacksOff(t *testing.T) {
	h := newConnHarness(t, "stripe", stripeConnSpec())
	h.api.queue("PUT", connResponse{status: http.StatusUnprocessableEntity, body: map[string]interface{}{
		"error": "Stripe refused the key", "code": "PROVIDER_PERMISSION_DENIED",
	}})
	res, got := h.sync()
	if res.RequeueAfter != connectionRejectedRequeue {
		t.Errorf("RequeueAfter = %v", res.RequeueAfter)
	}
	if c := connReady(got); c == nil || c.Reason != "ConnectFailed" || !strings.Contains(c.Message, "PROVIDER_PERMISSION_DENIED") {
		t.Errorf("Ready = %+v", c)
	}
}

func TestConnectionDeleteDisconnectsAndRemovesFinalizer(t *testing.T) {
	h := newConnHarness(t, "stripe", stripeConnSpec())
	h.sync()
	if err := h.k8s.Delete(context.Background(), h.get()); err != nil {
		t.Fatal(err)
	}
	_, got := h.reconcile()
	if n := h.api.count("DELETE"); n != 1 {
		t.Fatalf("expected one DELETE, got %d", n)
	}
	if got != nil {
		t.Fatalf("the finalizer should be removed and the resource gone: %+v", got.Finalizers)
	}
	events := strings.Join(h.drainEvents(), "\n")
	if !strings.Contains(events, "Normal Disconnected") {
		t.Errorf("events = %s", events)
	}
}

func TestConnectionDeleteWithRemoteLeftBehindWarns(t *testing.T) {
	h := newConnHarness(t, "stripe", stripeConnSpec())
	h.sync()
	h.api.queue("DELETE", connResponse{status: http.StatusOK, body: map[string]interface{}{
		"success": true, "remoteRemoved": false, "retrying": true, "message": "Stripe returned 500",
	}})
	if err := h.k8s.Delete(context.Background(), h.get()); err != nil {
		t.Fatal(err)
	}
	_, got := h.reconcile()
	if got != nil {
		t.Fatalf("the finalizer is removed even when the provider's webhook is left behind")
	}
	events := strings.Join(h.drainEvents(), "\n")
	if !strings.Contains(events, "Warning DisconnectIncomplete") || !strings.Contains(events, "Stripe returned 500") ||
		!strings.Contains(events, "keeps trying") {
		t.Errorf("events = %s", events)
	}
}

func TestConnectionDeleteWhenAlreadyGone(t *testing.T) {
	t.Run("not connected", func(t *testing.T) {
		h := newConnHarness(t, "stripe", stripeConnSpec())
		h.sync()
		h.api.mu.Lock()
		h.api.connection = nil
		h.api.mu.Unlock()
		if err := h.k8s.Delete(context.Background(), h.get()); err != nil {
			t.Fatal(err)
		}
		if _, got := h.reconcile(); got != nil || h.api.count("DELETE") != 0 {
			t.Errorf("nothing to disconnect: resource %v, %d DELETEs", got, h.api.count("DELETE"))
		}
	})
	t.Run("disconnect 404", func(t *testing.T) {
		h := newConnHarness(t, "stripe", stripeConnSpec())
		h.sync()
		h.api.queue("DELETE", connResponse{status: http.StatusNotFound, body: map[string]interface{}{"error": "Source is not connected"}})
		if err := h.k8s.Delete(context.Background(), h.get()); err != nil {
			t.Fatal(err)
		}
		if _, got := h.reconcile(); got != nil {
			t.Errorf("a 404 means already disconnected; the finalizer should go")
		}
	})
	t.Run("source deleted", func(t *testing.T) {
		h := newConnHarness(t, "stripe", stripeConnSpec())
		h.sync()
		src := &hookbasev1alpha1.WebhookSource{ObjectMeta: metav1.ObjectMeta{Name: "payments", Namespace: "default"}}
		if err := h.k8s.Delete(context.Background(), src); err != nil {
			t.Fatal(err)
		}
		if err := h.k8s.Delete(context.Background(), h.get()); err != nil {
			t.Fatal(err)
		}
		if _, got := h.reconcile(); got != nil || h.api.count("DELETE") != 0 {
			t.Errorf("deleting the source removes its connection in Hookbase: resource %v, %d DELETEs", got, h.api.count("DELETE"))
		}
	})
}

func TestConnectionKeyNeverLeaks(t *testing.T) {
	h := newConnHarness(t, "stripe", stripeConnSpec())
	// Connect warns, echoing the key; the operator must pass the warning on without it.
	h.api.queue("PUT", connResponse{status: http.StatusOK, withConnection: map[string]interface{}{
		"warnings": []string{"Key " + fakeStripeKey + " can also read charges"},
	}, then: func(a *connectionAPI) {
		a.connect(map[string]interface{}{"provider": "stripe", "credential": fakeStripeKey})
	}})
	h.sync()

	// The rotated key is refused, and the API's message echoes it.
	h.rotateKey(fakeStripeKeyRotated)
	h.api.queue("PATCH", connResponse{status: http.StatusUnprocessableEntity, body: map[string]interface{}{
		"error": "Stripe refused " + fakeStripeKeyRotated, "code": "PROVIDER_CREDENTIAL_INVALID",
	}})
	_, got := h.reconcile()
	if c := connReady(got); c == nil || c.Reason != "CredentialRejected" || !strings.Contains(c.Message, "[REDACTED]") {
		t.Errorf("Ready = %+v", c)
	}

	// Ambiguous and rate-limited key updates, both echoing the key.
	h.api.queue("PATCH", connResponse{status: http.StatusBadGateway, body: map[string]interface{}{
		"error": "provider unavailable for " + fakeStripeKeyRotated, "code": "PROVIDER_UNAVAILABLE",
	}})
	h.reconcile()
	h.api.queue("PATCH", connResponse{status: http.StatusTooManyRequests, body: map[string]interface{}{
		"error": "slow down " + fakeStripeKeyRotated, "code": "RATE_LIMITED", "retryAfter": 120,
	}})
	h.reconcile()

	// The keys did reach the API, in request bodies only.
	h.api.mu.Lock()
	sent := strings.Join(h.api.rawBodies, "\n")
	h.api.mu.Unlock()
	if !strings.Contains(sent, fakeStripeKey) || !strings.Contains(sent, fakeStripeKeyRotated) {
		t.Fatalf("the keys should have been sent to the API")
	}
	events := strings.Join(h.drainEvents(), "\n")
	if !strings.Contains(events, "Warning ConnectWarning Key [REDACTED] can also read charges") {
		t.Errorf("the connect warning should be passed on, redacted: %s", events)
	}
	if !strings.Contains(h.logs.String(), "[REDACTED]") {
		t.Errorf("expected the redacted API messages in the logs:\n%s", h.logs.String())
	}
	h.requireNoKey(fakeStripeKey, fakeStripeKeyRotated)
}

func TestConnectionSourceNotReady(t *testing.T) {
	h := newConnHarness(t, "stripe", stripeConnSpec())
	conn := h.get()
	conn.Spec.SourceRef = "missing"
	if err := h.k8s.Update(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	res, got := h.sync()
	if res.RequeueAfter != connectionSourceNotReadyRequeue || len(h.api.requests) != 0 {
		t.Errorf("RequeueAfter = %v, %d API requests", res.RequeueAfter, len(h.api.requests))
	}
	if c := connReady(got); c == nil || c.Reason != "SourceNotReady" {
		t.Errorf("Ready = %+v", c)
	}
}

func TestConnectionsForSecret(t *testing.T) {
	h := newConnHarness(t, "stripe", stripeConnSpec())
	reqs := h.rec.connectionsForSecret(context.Background(), userSecret("stripe-key", nil))
	if len(reqs) != 1 || reqs[0].NamespacedName != connKey {
		t.Errorf("requests for stripe-key = %v", reqs)
	}
	if reqs := h.rec.connectionsForSecret(context.Background(), userSecret("other", nil)); len(reqs) != 0 {
		t.Errorf("requests for another Secret = %v", reqs)
	}
}

func TestIsAmbiguous(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{&hookbasesdk.TimeoutError{Message: "deadline exceeded", Err: context.DeadlineExceeded}, true},
		{&hookbasesdk.NetworkError{Message: "connection reset"}, true},
		{&hookbasesdk.APIError{Status: 503, Code: "CONNECT_OUTCOME_UNKNOWN"}, true},
		{&hookbasesdk.APIError{Status: 502, Code: "PROVIDER_UNAVAILABLE"}, true},
		{&hookbasesdk.ValidationError{APIError: hookbasesdk.APIError{Status: 422}}, false},
		{&hookbasesdk.ConflictError{APIError: hookbasesdk.APIError{Status: 409}}, false},
		{&hookbasesdk.RateLimitError{APIError: hookbasesdk.APIError{Status: 429}, RetryAfter: 5}, false},
	} {
		if got := isAmbiguous(tc.err); got != tc.want {
			t.Errorf("isAmbiguous(%T %v) = %v, want %v", tc.err, tc.err, got, tc.want)
		}
	}
}

func TestCredentialMatchesHint(t *testing.T) {
	for _, tc := range []struct {
		key, hint string
		want      bool
	}{
		{fakeStripeKey, fakeHint(fakeStripeKey), true},
		{fakeStripeKeyRotated, fakeHint(fakeStripeKey), false},
		{"rk_live_FAKE-qz7Xv-Wq4mJ-9dLr-T2c8", fakeHint(fakeStripeKey), false},
		{fakeStripeKey, "", false},
		{fakeStripeKey, "…T2c8", false},
		{"T2c8", "rk_test_…T2c8", false},
	} {
		if got := credentialMatchesHint(tc.key, tc.hint); got != tc.want {
			t.Errorf("credentialMatchesHint(%q, %q) = %v, want %v", tc.key, tc.hint, got, tc.want)
		}
	}
}
