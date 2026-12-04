package hookbase

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
)

// CircuitState represents the state of a circuit breaker.
type CircuitState string

const (
	CircuitClosed   CircuitState = "closed"
	CircuitOpen     CircuitState = "open"
	CircuitHalfOpen CircuitState = "half_open"
)

// Route represents a webhook routing rule.
type Route struct {
	ID                           string                        `json:"id"`
	OrganizationID               string                        `json:"organizationId"`
	Name                         string                        `json:"name"`
	SourceID                     string                        `json:"sourceId"`
	DestinationID                string                        `json:"destinationId"`
	FilterID                     *string                       `json:"filterId"`
	FilterConditions             JSONString[[]FilterCondition] `json:"filterConditions"`
	FilterLogic                  *string                       `json:"filterLogic"`
	TransformID                  *string                       `json:"transformId"`
	SchemaID                     *string                       `json:"schemaId"`
	Priority                     int                           `json:"priority"`
	IsActive                     FlexBool                      `json:"isActive"`
	CircuitState                 *CircuitState                 `json:"circuitState"`
	CircuitOpenedAt              *string                       `json:"circuitOpenedAt"`
	CircuitCooldownSeconds       *int                          `json:"circuitCooldownSeconds"`
	CircuitFailureThreshold      *int                          `json:"circuitFailureThreshold"`
	CircuitProbeSuccessThreshold *int                          `json:"circuitProbeSuccessThreshold"`
	NotifyOnFailure              FlexBool                      `json:"notifyOnFailure"`
	NotifyOnSuccess              FlexBool                      `json:"notifyOnSuccess"`
	NotifyOnRecovery             FlexBool                      `json:"notifyOnRecovery"`
	NotifyEmails                 *string                       `json:"notifyEmails"`
	FailureThreshold             *int                          `json:"failureThreshold"`
	FailoverDestinationIDs       []string                      `json:"failoverDestinationIds"`
	FailoverAfterAttempts        *int                          `json:"failoverAfterAttempts"`
	// ExpectedResponse is the route's expected-response rule as JSON text, e.g.
	// `{"statusCodes":[200]}`; nil when none is set. The API returns the parsed object, which this
	// field used to fail to decode, failing the whole List or Get.
	ExpectedResponse *string `json:"expectedResponse"`
	CreatedAt        string  `json:"createdAt"`
	UpdatedAt        string  `json:"updatedAt"`
	// HoldOnCircuitOpen reports whether deliveries wait while the route's circuit breaker is open
	// (DeliveryHeld) and are sent once it recovers. When it is false, a delivery is dead-lettered
	// as soon as it meets the open circuit. The API defaults it to true. Holds need a plan with
	// circuit breakers.
	HoldOnCircuitOpen bool `json:"holdOnCircuitOpen"`
	// HeldCount is the number of deliveries held on this route, counted up to 10,000, and
	// HeldCountCapped is true when there are more. Only Get sets them; List and Create leave
	// them zero.
	HeldCount       int  `json:"heldCount"`
	HeldCountCapped bool `json:"heldCountCapped"`
	// Mode is the purpose of the route's destination, and so read-only: DestinationPurposeShadow
	// for a shadow route, which sends sampled, scrubbed copies (see ListShadowDeliveries) instead of
	// deliveries, DestinationPurposeLive otherwise. Empty from an API older than shadow traffic,
	// which means live. A route can't move between a live and a shadow destination (409
	// ROUTE_PURPOSE_CONFLICT).
	Mode DestinationPurpose `json:"mode,omitempty"`
	// SampleRate is a shadow route's share of matching events copied, from 0.0001 to 1 (1 when it
	// was created without one); nil on a live route.
	SampleRate *float64 `json:"sampleRate"`
}

// UnmarshalJSON keeps expectedResponse as JSON text whether the API sends an object or a string.
func (r *Route) UnmarshalJSON(data []byte) error {
	type plain Route
	var w struct {
		plain
		ExpectedResponse json.RawMessage `json:"expectedResponse"`
	}
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	*r = Route(w.plain)
	r.ExpectedResponse = rawJSONText(w.ExpectedResponse)
	return nil
}

// rawJSONText returns a JSON value as text: a JSON string's contents, any other value verbatim,
// and nil for a missing or null value.
func rawJSONText(raw json.RawMessage) *string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var s string
	if raw[0] == '"' && json.Unmarshal(raw, &s) == nil {
		return &s
	}
	s = string(raw)
	return &s
}

// expectedResponseWire is the request form of ExpectedResponse: the JSON document itself when the
// text is valid JSON (the API stringifies whatever it gets, so sending the text as a JSON string
// stored it double-encoded), otherwise the text as a string.
func expectedResponseWire(v *string) json.RawMessage {
	if v == nil {
		return nil
	}
	if json.Valid([]byte(*v)) {
		return json.RawMessage(*v)
	}
	b, _ := json.Marshal(*v)
	return b
}

// CreateRouteParams are the parameters for creating a route.
type CreateRouteParams struct {
	Name                   string            `json:"name"`
	SourceID               string            `json:"sourceId"`
	DestinationID          string            `json:"destinationId"`
	FilterID               *string           `json:"filterId,omitempty"`
	FilterConditions       []FilterCondition `json:"filterConditions,omitempty"`
	FilterLogic            *string           `json:"filterLogic,omitempty"`
	TransformID            *string           `json:"transformId,omitempty"`
	SchemaID               *string           `json:"schemaId,omitempty"`
	Priority               *int              `json:"priority,omitempty"`
	IsActive               *bool             `json:"isActive,omitempty"`
	NotifyOnFailure        *bool             `json:"notifyOnFailure,omitempty"`
	NotifyOnSuccess        *bool             `json:"notifyOnSuccess,omitempty"`
	NotifyOnRecovery       *bool             `json:"notifyOnRecovery,omitempty"`
	NotifyEmails           *string           `json:"notifyEmails,omitempty"`
	FailureThreshold       *int              `json:"failureThreshold,omitempty"`
	FailoverDestinationIDs []string          `json:"failoverDestinationIds,omitempty"`
	FailoverAfterAttempts  *int              `json:"failoverAfterAttempts,omitempty"`
	// ExpectedResponse is the expected-response rule as JSON text, e.g. `{"statusCodes":[200]}`.
	ExpectedResponse *string `json:"expectedResponse,omitempty"`
	// Circuit breaker settings; nil uses the defaults (300 s cooldown, 5 failures, 2 probes).
	CircuitCooldownSeconds       *int `json:"circuitCooldownSeconds,omitempty"`
	CircuitFailureThreshold      *int `json:"circuitFailureThreshold,omitempty"`
	CircuitProbeSuccessThreshold *int `json:"circuitProbeSuccessThreshold,omitempty"`
	// HoldOnCircuitOpen holds deliveries while the circuit breaker is open, to be sent once it
	// recovers. False dead-letters a delivery as soon as it meets the open circuit. Nil uses the
	// API's default, true.
	HoldOnCircuitOpen *bool `json:"holdOnCircuitOpen,omitempty"`
	// SampleRate is the share of matching events a shadow route copies, from 0.0001 to 1, kept in
	// steps of 0.0001 (the API rounds to the nearest). Nil is not sent, and a shadow route then
	// copies every matching event. Only a route to a shadow destination takes one: on a live route
	// it is a 400 with Code SAMPLE_RATE_NOT_ALLOWED, and out of range a 400 SAMPLE_RATE_INVALID. A
	// shadow route can't have failover destinations (400 SHADOW_ROUTE_FAILOVER), and creating one
	// needs a Pro or Business plan (403 FEATURE_DISABLED).
	SampleRate *float64 `json:"sampleRate,omitempty"`
}

// MarshalJSON sends ExpectedResponse as the JSON document it holds.
func (p CreateRouteParams) MarshalJSON() ([]byte, error) {
	type wire CreateRouteParams
	return json.Marshal(struct {
		wire
		ExpectedResponse json.RawMessage `json:"expectedResponse,omitempty"`
	}{wire(p), expectedResponseWire(p.ExpectedResponse)})
}

// RouteField names a route setting, for UpdateRouteParams.Clear.
type RouteField string

// The route settings Clear can remove.
const (
	RouteFilterID               RouteField = "filterId"
	RouteFilterConditions       RouteField = "filterConditions"
	RouteTransformID            RouteField = "transformId"
	RouteSchemaID               RouteField = "schemaId"
	RouteNotifyEmails           RouteField = "notifyEmails"
	RouteFailoverDestinationIDs RouteField = "failoverDestinationIds"
	RouteExpectedResponse       RouteField = "expectedResponse"
)

var clearableRouteFields = map[RouteField]bool{
	RouteFilterID: true, RouteFilterConditions: true, RouteTransformID: true, RouteSchemaID: true,
	RouteNotifyEmails: true, RouteFailoverDestinationIDs: true, RouteExpectedResponse: true,
}

// UpdateRouteParams are the parameters for updating a route.
type UpdateRouteParams struct {
	Name                   *string           `json:"name,omitempty"`
	SourceID               *string           `json:"sourceId,omitempty"`
	DestinationID          *string           `json:"destinationId,omitempty"`
	FilterID               *string           `json:"filterId,omitempty"`
	FilterConditions       []FilterCondition `json:"filterConditions,omitempty"`
	FilterLogic            *string           `json:"filterLogic,omitempty"`
	TransformID            *string           `json:"transformId,omitempty"`
	SchemaID               *string           `json:"schemaId,omitempty"`
	Priority               *int              `json:"priority,omitempty"`
	IsActive               *bool             `json:"isActive,omitempty"`
	NotifyOnFailure        *bool             `json:"notifyOnFailure,omitempty"`
	NotifyOnSuccess        *bool             `json:"notifyOnSuccess,omitempty"`
	NotifyOnRecovery       *bool             `json:"notifyOnRecovery,omitempty"`
	NotifyEmails           *string           `json:"notifyEmails,omitempty"`
	FailureThreshold       *int              `json:"failureThreshold,omitempty"`
	FailoverDestinationIDs []string          `json:"failoverDestinationIds,omitempty"`
	FailoverAfterAttempts  *int              `json:"failoverAfterAttempts,omitempty"`
	// ExpectedResponse is the expected-response rule as JSON text, e.g. `{"statusCodes":[200]}`.
	ExpectedResponse *string `json:"expectedResponse,omitempty"`
	// HoldOnCircuitOpen turns holding deliveries while the circuit breaker is open on or off. With
	// it off, a delivery is dead-lettered as soon as it meets the open circuit. Turning it off
	// leaves deliveries already held to be released, and they are dead-lettered on their next
	// attempt if the circuit is still open.
	HoldOnCircuitOpen *bool `json:"holdOnCircuitOpen,omitempty"`
	// SampleRate changes a shadow route's share of matching events copied, from 0.0001 to 1. Nil
	// is not sent and leaves the rate unchanged; there is no way to clear it. On a live route it is
	// a 400 with Code SAMPLE_RATE_NOT_ALLOWED. Changing DestinationID can't turn a live route into
	// a shadow one or back (409 ROUTE_PURPOSE_CONFLICT).
	SampleRate *float64 `json:"sampleRate,omitempty"`

	// Clear names settings to remove: nil and empty fields above mean "leave alone", so they cannot
	// also mean "remove". Naming a field here sends a null for it, e.g. RouteFailoverDestinationIDs
	// to drop every failover destination. Naming a field that is also set is an error.
	Clear []RouteField `json:"-"`
}

// MarshalJSON sends ExpectedResponse as the JSON document it holds, and a null for each Clear
// field.
func (p UpdateRouteParams) MarshalJSON() ([]byte, error) {
	type wire UpdateRouteParams
	encoded, err := json.Marshal(struct {
		wire
		ExpectedResponse json.RawMessage `json:"expectedResponse,omitempty"`
	}{wire(p), expectedResponseWire(p.ExpectedResponse)})
	if err != nil || len(p.Clear) == 0 {
		return encoded, err
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &body); err != nil {
		return nil, err
	}
	for _, f := range p.Clear {
		if !clearableRouteFields[f] {
			return nil, fmt.Errorf("hookbase: UpdateRouteParams.Clear names %q, which cannot be cleared", string(f))
		}
		if _, set := body[string(f)]; set {
			return nil, fmt.Errorf("hookbase: UpdateRouteParams.Clear names %q but that field is also set; clear it or set it, not both", string(f))
		}
		body[string(f)] = json.RawMessage("null")
	}
	return json.Marshal(body)
}

// ListRoutesParams are the parameters for listing routes.
type ListRoutesParams struct {
	Page     *int `json:"page,omitempty"`
	PageSize *int `json:"pageSize,omitempty"`
	// Deprecated: the API does not filter routes and ignores SourceID, DestinationID and IsActive;
	// the page holds every route. Filter the returned routes yourself.
	SourceID      *string `json:"sourceId,omitempty"`
	DestinationID *string `json:"destinationId,omitempty"`
	IsActive      *bool   `json:"isActive,omitempty"`
}

func (p *ListRoutesParams) toQuery() url.Values {
	if p == nil {
		return nil
	}
	q := url.Values{}
	if p.Page != nil {
		q.Set("page", itoa(*p.Page))
	}
	if p.PageSize != nil {
		q.Set("pageSize", itoa(*p.PageSize))
	}
	if p.SourceID != nil {
		q.Set("sourceId", *p.SourceID)
	}
	if p.DestinationID != nil {
		q.Set("destinationId", *p.DestinationID)
	}
	if p.IsActive != nil {
		q.Set("isActive", btoa(*p.IsActive))
	}
	return q
}

// CircuitStatusInfo contains circuit breaker status for a route.
//
// GET /api/routes/:id/circuit-status (api/src/routes/routes.ts) sends the settings without the
// circuit prefix — cooldownSeconds, failureThreshold, probeSuccessThreshold — and fills in the
// defaults (300, 5 and 2) for unset ones. The Go field names stay as the SDK's public contract;
// the tags map them onto those keys.
type CircuitStatusInfo struct {
	CircuitState    CircuitState `json:"circuitState"`
	CircuitOpenedAt *string      `json:"circuitOpenedAt"`
	// CircuitCooldownSeconds is how long an open circuit waits before probing (cooldownSeconds).
	CircuitCooldownSeconds int `json:"cooldownSeconds"`
	// CircuitFailureThreshold is the failures in a row that open the circuit (failureThreshold).
	CircuitFailureThreshold int `json:"failureThreshold"`
	// CircuitProbeSuccessThreshold is the successful probes that close it (probeSuccessThreshold).
	CircuitProbeSuccessThreshold int `json:"probeSuccessThreshold"`
	// ProbeAttempts is the probes made since the circuit half-opened.
	ProbeAttempts int `json:"probeAttempts"`
	// ConsecutiveFailures is the failures in a row so far.
	ConsecutiveFailures int `json:"consecutiveFailures"`
	// TimeUntilProbeSeconds is the seconds until an open circuit half-opens; nil unless open.
	TimeUntilProbeSeconds *int `json:"timeUntilProbeSeconds"`

	// Deprecated: always zero; the API sends no recentFailures. Use ConsecutiveFailures.
	RecentFailures int `json:"-"`
}

// CircuitBreakerConfig is the configuration for a circuit breaker.
type CircuitBreakerConfig struct {
	CircuitCooldownSeconds       *int `json:"circuitCooldownSeconds,omitempty"`
	CircuitFailureThreshold      *int `json:"circuitFailureThreshold,omitempty"`
	CircuitProbeSuccessThreshold *int `json:"circuitProbeSuccessThreshold,omitempty"`
}

// ResetCircuitResult is the result of resetting a circuit breaker.
type ResetCircuitResult struct {
	Success       bool   `json:"success"`
	CircuitState  string `json:"circuitState"`
	PreviousState string `json:"previousState"`
}

// RoutesResource provides access to route-related API endpoints.
type RoutesResource struct {
	t *transport
}

// List returns a paginated list of routes.
func (r *RoutesResource) List(ctx context.Context, params *ListRoutesParams, opts ...RequestOption) (*PageResponse[Route], error) {
	var q url.Values
	if params != nil {
		q = params.toQuery()
	}
	var resp struct {
		Routes     []Route `json:"routes"`
		Pagination struct {
			Total    int `json:"total"`
			Page     int `json:"page"`
			PageSize int `json:"pageSize"`
		} `json:"pagination"`
	}
	if err := r.t.do(ctx, "GET", "/api/routes", q, nil, &resp, opts...); err != nil {
		return nil, err
	}
	page := &PageResponse[Route]{
		Data:     resp.Routes,
		Total:    resp.Pagination.Total,
		Page:     resp.Pagination.Page,
		PageSize: resp.Pagination.PageSize,
		HasMore:  resp.Pagination.Page*resp.Pagination.PageSize < resp.Pagination.Total,
	}
	return page, nil
}

// Get returns a route by ID.
func (r *RoutesResource) Get(ctx context.Context, id string, opts ...RequestOption) (*Route, error) {
	var resp struct {
		Route Route `json:"route"`
	}
	if err := r.t.do(ctx, "GET", "/api/routes/"+url.PathEscape(id), nil, nil, &resp, opts...); err != nil {
		return nil, err
	}
	return &resp.Route, nil
}

// Create creates a new route.
func (r *RoutesResource) Create(ctx context.Context, params *CreateRouteParams, opts ...RequestOption) (*Route, error) {
	var resp struct {
		Route Route `json:"route"`
	}
	if err := r.t.do(ctx, "POST", "/api/routes", nil, params, &resp, opts...); err != nil {
		return nil, err
	}
	return &resp.Route, nil
}

// Update updates a route.
func (r *RoutesResource) Update(ctx context.Context, id string, params *UpdateRouteParams, opts ...RequestOption) error {
	return r.t.do(ctx, "PATCH", "/api/routes/"+url.PathEscape(id), nil, params, nil, opts...)
}

// Delete deletes a route.
func (r *RoutesResource) Delete(ctx context.Context, id string, opts ...RequestOption) error {
	return r.t.do(ctx, "DELETE", "/api/routes/"+url.PathEscape(id), nil, nil, nil, opts...)
}

// BulkDelete deletes multiple routes.
func (r *RoutesResource) BulkDelete(ctx context.Context, ids []string, opts ...RequestOption) (*BulkDeleteResult, error) {
	var resp BulkDeleteResult
	body := map[string]interface{}{"ids": ids}
	if err := r.t.do(ctx, "DELETE", "/api/routes/bulk", nil, body, &resp, opts...); err != nil {
		return nil, err
	}
	return &resp, nil
}

// BulkUpdateResult is the result of a bulk update operation.
type BulkUpdateResult struct {
	Success bool `json:"success"`
	Updated int  `json:"updated"`
}

// BulkUpdate updates multiple routes (enable/disable).
func (r *RoutesResource) BulkUpdate(ctx context.Context, ids []string, isActive bool, opts ...RequestOption) (*BulkUpdateResult, error) {
	var resp BulkUpdateResult
	body := map[string]interface{}{"ids": ids, "isActive": isActive}
	if err := r.t.do(ctx, "PATCH", "/api/routes/bulk", nil, body, &resp, opts...); err != nil {
		return nil, err
	}
	return &resp, nil
}

// Export exports routes as JSON.
func (r *RoutesResource) Export(ctx context.Context, ids []string, opts ...RequestOption) (interface{}, error) {
	var q url.Values
	if len(ids) > 0 {
		q = url.Values{"ids": {joinIDs(ids)}}
	}
	var resp interface{}
	if err := r.t.do(ctx, "GET", "/api/routes/export", q, nil, &resp, opts...); err != nil {
		return nil, err
	}
	return resp, nil
}

// ImportRoutesParams are the parameters for importing routes. Each route is a map in the export's
// shape; a route to a shadow destination may carry "sampleRate" (a number from 0.0001 to 1).
type ImportRoutesParams struct {
	Routes []map[string]interface{} `json:"routes"`
	// ConflictStrategy is what to do with an item whose name already exists: skip, rename or
	// overwrite. The API requires one; Import sends skip when it is nil.
	ConflictStrategy *string `json:"conflictStrategy,omitempty"`
	// ValidateOnly reports what would happen without changing anything.
	ValidateOnly *bool `json:"validateOnly,omitempty"`
}

// Import imports routes from JSON.
func (r *RoutesResource) Import(ctx context.Context, params *ImportRoutesParams, opts ...RequestOption) (*ImportResult, error) {
	var resp ImportResult
	body := ImportRoutesParams{}
	if params != nil {
		body = *params
	}
	if body.ConflictStrategy == nil {
		body.ConflictStrategy = Ptr(defaultConflictStrategy)
	}
	if err := r.t.do(ctx, "POST", "/api/routes/import", nil, body, &resp, opts...); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetCircuitStatus returns the circuit breaker status for a route.
func (r *RoutesResource) GetCircuitStatus(ctx context.Context, routeID string, opts ...RequestOption) (*CircuitStatusInfo, error) {
	var resp CircuitStatusInfo
	if err := r.t.do(ctx, "GET", "/api/routes/"+url.PathEscape(routeID)+"/circuit-status", nil, nil, &resp, opts...); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ResetCircuit resets (closes) the circuit breaker for a route.
func (r *RoutesResource) ResetCircuit(ctx context.Context, routeID string, opts ...RequestOption) (*ResetCircuitResult, error) {
	var resp ResetCircuitResult
	if err := r.t.do(ctx, "POST", "/api/routes/"+url.PathEscape(routeID)+"/reset-circuit", nil, nil, &resp, opts...); err != nil {
		return nil, err
	}
	return &resp, nil
}

// UpdateCircuitConfig updates the circuit breaker configuration for a route.
func (r *RoutesResource) UpdateCircuitConfig(ctx context.Context, routeID string, config *CircuitBreakerConfig, opts ...RequestOption) error {
	return r.t.do(ctx, "PATCH", "/api/routes/"+url.PathEscape(routeID)+"/circuit-config", nil, config, nil, opts...)
}

// ShadowDeliveryStatus is what became of a shadow route's copy. It is an open string type: a
// status the API adds later decodes as is.
type ShadowDeliveryStatus string

const (
	// ShadowDeliverySending: the copy is being prepared or sent.
	ShadowDeliverySending ShadowDeliveryStatus = "sending"
	// ShadowDeliveryDelivered: the receiver answered 2xx.
	ShadowDeliveryDelivered ShadowDeliveryStatus = "delivered"
	// ShadowDeliveryFailed: the copy was sent and failed; Reason says how.
	ShadowDeliveryFailed ShadowDeliveryStatus = "failed"
	// ShadowDeliverySkipped: the copy was not sent; Reason says why.
	ShadowDeliverySkipped ShadowDeliveryStatus = "skipped"
	// ShadowDeliveryUnknown: still sending an hour after it was claimed, with no recorded
	// outcome. It may or may not have been sent, and is never resent.
	ShadowDeliveryUnknown ShadowDeliveryStatus = "unknown"
)

// ShadowDelivery is one sampled copy a shadow route made of an event (Routes.ListShadowDeliveries).
// Copies never create deliveries, so this log is their only record. The copy's webhook-id and
// X-Delivery-ID are "shd_" followed by ID.
//
// Error and ResponseExcerpt are written by the receiving server or the route's transform: treat
// them as untrusted data, and don't log them where their text could be taken for your own.
type ShadowDelivery struct {
	ID      string `json:"id"`
	EventID string `json:"eventId"`
	RouteID string `json:"routeId"`
	// DestinationID is the route's destination when the copy was made.
	DestinationID string               `json:"destinationId"`
	Status        ShadowDeliveryStatus `json:"status"`
	// Reason says why a copy was skipped or failed; nil for one delivered or still sending. An
	// open set: skipped as expired (its event was over 15 minutes old by its turn), paused (the
	// route had a network error, timeout or 502-504 in the last 60 seconds), route_unavailable,
	// inactive, source_mismatch, url_refused, tunnel_unavailable, scrubber_unavailable,
	// payload_unavailable, undecryptable, too_large, redaction_failed, non_json or
	// transform_unavailable; failed as transform_failed, destination_config, timeout,
	// network_error or http_status (StatusCode outside 200-299).
	Reason *string `json:"reason"`
	// StatusCode is the receiver's HTTP status; nil when no response came back.
	StatusCode *int `json:"statusCode"`
	LatencyMs  *int `json:"latencyMs"`
	// Error describes the failure; nil when there was none.
	Error *string `json:"error"`
	// ResponseExcerpt is up to 2 KB of the receiver's response body.
	ResponseExcerpt *string `json:"responseExcerpt"`
	// ScrubbedValues is how many values in the copy were replaced with fakes.
	ScrubbedValues *int    `json:"scrubbedValues"`
	CreatedAt      string  `json:"createdAt"`
	CompletedAt    *string `json:"completedAt"`
}

// ListShadowDeliveriesParams are the parameters for Routes.ListShadowDeliveries.
type ListShadowDeliveriesParams struct {
	// Limit is the page size, 1 to 100 (the API clamps it). Defaults to 50.
	Limit *int `json:"limit,omitempty"`
	// Cursor is the previous page's NextCursor, passed back unchanged; nil or empty for the first
	// page. A cursor the API didn't issue is a 400 with Code INVALID_CURSOR.
	Cursor *string `json:"cursor,omitempty"`
}

func (p *ListShadowDeliveriesParams) toQuery() url.Values {
	if p == nil {
		return nil
	}
	q := url.Values{}
	if p.Limit != nil {
		q.Set("limit", itoa(*p.Limit))
	}
	if p.Cursor != nil && *p.Cursor != "" {
		q.Set("cursor", *p.Cursor)
	}
	return q
}

// ListShadowDeliveries returns one page of a shadow route's copy log, newest first: one entry per
// event that was in the route's sample and passed its filter and schema. A live route's log is
// empty. Pass the returned NextCursor back as ListShadowDeliveriesParams.Cursor for the next page,
// until HasMore is false. An unknown route is a *NotFoundError.
func (r *RoutesResource) ListShadowDeliveries(ctx context.Context, routeID string, params *ListShadowDeliveriesParams, opts ...RequestOption) (*CursorResponse[ShadowDelivery], error) {
	var resp struct {
		ShadowDeliveries []ShadowDelivery `json:"shadowDeliveries"`
		NextCursor       *string          `json:"nextCursor"`
	}
	if err := r.t.do(ctx, "GET", "/api/routes/"+url.PathEscape(routeID)+"/shadow-deliveries", params.toQuery(), nil, &resp, opts...); err != nil {
		return nil, err
	}
	if resp.ShadowDeliveries == nil {
		resp.ShadowDeliveries = []ShadowDelivery{}
	}
	if resp.NextCursor != nil && *resp.NextCursor == "" {
		resp.NextCursor = nil
	}
	return &CursorResponse[ShadowDelivery]{
		Data:       resp.ShadowDeliveries,
		HasMore:    resp.NextCursor != nil,
		NextCursor: resp.NextCursor,
	}, nil
}
