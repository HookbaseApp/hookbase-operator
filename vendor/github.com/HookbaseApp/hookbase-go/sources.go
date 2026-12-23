package hookbase

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
)

// SourceProvider represents the type of webhook provider.
//
// It is an open string type: the API accepts exactly the values in SUPPORTED_SIGNATURE_PROVIDERS
// (api/src/utils/signature-schemes.ts) and answers anything else with a 400 that names the
// problem, so a provider added server-side after this release can be used as
// SourceProvider("new-id") without waiting for an SDK update. The constants below are the 78
// values the API accepted when this version was cut. Regenerate them with
// `npx tsx scripts/print-source-enums.ts` in the api package rather than hand-adding one.
//
// SendGrid, Mailgun and Linear were dropped in the 2026-09 correction because the API did not
// accept them then; it does now, with real verification schemes, so all three are back (note the
// spelling, SourceProviderSendgrid, which matches the generator rather than the old SendGrid).
//
// Several values are aliases that resolve to another scheme server-side: svix, clerk, resend,
// render, etsy and stytch verify as standard-webhooks, and generic as custom. They are kept
// because they are the names those senders are known by.
//
// The provider decides what, if anything, goes in the signing secret; see the Providers catalog
// (client.Providers.Get) and its SignatureVerification.SecretSource:
//
//   - provider: the vendor issues the secret and it must be pasted. Several (standard-webhooks, svix,
//     clerk, resend, airtable, gitlab-signing-token, supabase-auth-hooks, and the discord and
//     sendgrid public keys) are required on create and format-checked, both as a 400.
//   - operator: Hookbase generates one when SigningSecret is omitted and returns it once on Create.
//   - either: the vendor issues a secret and also accepts one typed in (tally, sumsub, launchdarkly,
//     bitbucket, jira, heroku, calendly). Omit SigningSecret and Hookbase generates one, returned
//     once on Create, to paste into the vendor; or paste the vendor's. RotateSecret is allowed.
//   - public_key: paste the vendor's public key.
//   - built_in: wise, wise-sandbox and aws-sns verify against a key Hookbase already has. Sending
//     any SigningSecret is a 400, Create returns no secret, and VerifiesWithoutSecret is true.
//   - none: the vendor does not sign; a secret may still be set for custom HMAC.
//
// asana and notion issue their secret only after the URL is registered with them: Create returns
// no secret and AwaitingSigningSecret is true until one is set (for notion, see
// GetPendingVerification and AdoptPendingVerification). whatsapp also carries a verify token; see
// CreateSourceParams.VerifyToken.
type SourceProvider string

const (
	SourceProviderAdyen                  SourceProvider = "adyen"
	SourceProviderAirtable               SourceProvider = "airtable"
	SourceProviderAsana                  SourceProvider = "asana"
	SourceProviderAuth0                  SourceProvider = "auth0"
	SourceProviderAwsSns                 SourceProvider = "aws-sns"
	SourceProviderBigcommerce            SourceProvider = "bigcommerce"
	SourceProviderBitbucket              SourceProvider = "bitbucket"
	SourceProviderBraintree              SourceProvider = "braintree"
	SourceProviderCalendly               SourceProvider = "calendly"
	SourceProviderChargebee              SourceProvider = "chargebee"
	SourceProviderCircleci               SourceProvider = "circleci"
	SourceProviderClerk                  SourceProvider = "clerk"
	SourceProviderClickup                SourceProvider = "clickup"
	SourceProviderCloudflare             SourceProvider = "cloudflare"
	SourceProviderCoinbaseCommerce       SourceProvider = "coinbase-commerce"
	SourceProviderCustom                 SourceProvider = "custom"
	SourceProviderDatadog                SourceProvider = "datadog"
	SourceProviderDiscord                SourceProvider = "discord"
	SourceProviderDocusign               SourceProvider = "docusign"
	SourceProviderEtsy                   SourceProvider = "etsy"
	SourceProviderFreshdesk              SourceProvider = "freshdesk"
	SourceProviderGeneric                SourceProvider = "generic"
	SourceProviderGitHub                 SourceProvider = "github"
	SourceProviderGitLab                 SourceProvider = "gitlab"
	SourceProviderGitLabSigningToken     SourceProvider = "gitlab-signing-token"
	SourceProviderGocardless             SourceProvider = "gocardless"
	SourceProviderGrafana                SourceProvider = "grafana"
	SourceProviderGrafanaHmac            SourceProvider = "grafana-hmac"
	SourceProviderGrafanaHmacTimestamped SourceProvider = "grafana-hmac-timestamped"
	SourceProviderHeroku                 SourceProvider = "heroku"
	SourceProviderHubspot                SourceProvider = "hubspot"
	SourceProviderIntercom               SourceProvider = "intercom"
	SourceProviderJira                   SourceProvider = "jira"
	SourceProviderKlaviyo                SourceProvider = "klaviyo"
	SourceProviderLaunchdarkly           SourceProvider = "launchdarkly"
	SourceProviderLemonSqueezy           SourceProvider = "lemonsqueezy"
	SourceProviderLinear                 SourceProvider = "linear"
	SourceProviderMailchimp              SourceProvider = "mailchimp"
	SourceProviderMailgun                SourceProvider = "mailgun"
	SourceProviderMollie                 SourceProvider = "mollie"
	SourceProviderNetlify                SourceProvider = "netlify"
	SourceProviderNewrelic               SourceProvider = "newrelic"
	SourceProviderNotion                 SourceProvider = "notion"
	SourceProviderOkta                   SourceProvider = "okta"
	SourceProviderPaddle                 SourceProvider = "paddle"
	SourceProviderPagerduty              SourceProvider = "pagerduty"
	SourceProviderPaypal                 SourceProvider = "paypal"
	SourceProviderPipedrive              SourceProvider = "pipedrive"
	SourceProviderPostmark               SourceProvider = "postmark"
	SourceProviderRailway                SourceProvider = "railway"
	SourceProviderRazorpay               SourceProvider = "razorpay"
	SourceProviderRender                 SourceProvider = "render"
	SourceProviderResend                 SourceProvider = "resend"
	SourceProviderSegment                SourceProvider = "segment"
	SourceProviderSendgrid               SourceProvider = "sendgrid"
	SourceProviderSentry                 SourceProvider = "sentry"
	SourceProviderShopify                SourceProvider = "shopify"
	SourceProviderSlack                  SourceProvider = "slack"
	SourceProviderSquare                 SourceProvider = "square"
	SourceProviderStandardWebhooks       SourceProvider = "standard-webhooks"
	SourceProviderStripe                 SourceProvider = "stripe"
	SourceProviderStytch                 SourceProvider = "stytch"
	SourceProviderSupabase               SourceProvider = "supabase"
	SourceProviderSupabaseAuthHooks      SourceProvider = "supabase-auth-hooks"
	SourceProviderSvix                   SourceProvider = "svix"
	SourceProviderTelegram               SourceProvider = "telegram"
	SourceProviderTerraformCloud         SourceProvider = "terraform-cloud"
	SourceProviderTrello                 SourceProvider = "trello"
	SourceProviderTwilio                 SourceProvider = "twilio"
	SourceProviderTypeform               SourceProvider = "typeform"
	SourceProviderVercel                 SourceProvider = "vercel"
	SourceProviderWhatsapp               SourceProvider = "whatsapp"
	SourceProviderWise                   SourceProvider = "wise"
	SourceProviderWiseSandbox            SourceProvider = "wise-sandbox"
	SourceProviderWoocommerce            SourceProvider = "woocommerce"
	SourceProviderWorkOS                 SourceProvider = "workos"
	SourceProviderZendesk                SourceProvider = "zendesk"
	SourceProviderZoom                   SourceProvider = "zoom"
)

// DedupStrategy represents the deduplication strategy.
type DedupStrategy string

// Corrected alongside SourceProvider: DedupHeader and DedupEventID were never accepted by the
// API, and the three values it actually defaults to and documents were missing. DedupAuto is
// the server-side default.
const (
	DedupAuto           DedupStrategy = "auto"
	DedupProviderID     DedupStrategy = "provider_id"
	DedupPayloadHash    DedupStrategy = "payload_hash"
	DedupIdempotencyKey DedupStrategy = "idempotency_key"
	DedupNone           DedupStrategy = "none"
)

// SourceVerificationMethod is how ingest checks a source's requests. It is an open string type: a
// method the API adds later decodes as is.
//
// With bearer, basic or header, the source's signing secret is the static credential the sender
// puts in a header, instead of a key the provider signs with. Omit SigningSecret on create and the
// API generates one, returned once; RevealSecret and RotateSecret work as for a signing secret. A
// credential you supply must be 16 to 1024 visible ASCII characters with at least 8 distinct ones
// (for basic, the password), checked by the API. Providers verified with a key they publish or a
// certificate the request points at (wise and aws-sns, for example) can't use these methods (400).
type SourceVerificationMethod string

const (
	// VerificationMethodSignature checks the provider's signature scheme. The default.
	VerificationMethodSignature SourceVerificationMethod = "signature"
	// VerificationMethodBearer checks Authorization: Bearer <signing secret>.
	VerificationMethodBearer SourceVerificationMethod = "bearer"
	// VerificationMethodBasic checks Authorization: Basic <signing secret>. Supply the secret as
	// "username:password" or its base64; the API stores the base64.
	VerificationMethodBasic SourceVerificationMethod = "basic"
	// VerificationMethodHeader checks that the header named by VerificationHeader carries the
	// signing secret exactly.
	VerificationMethodHeader SourceVerificationMethod = "header"
)

// IPFilterMode represents the IP filter mode.
type IPFilterMode string

const (
	IPFilterNone      IPFilterMode = "none"
	IPFilterAllowlist IPFilterMode = "allowlist"
	IPFilterDenylist  IPFilterMode = "denylist"
	IPFilterBoth      IPFilterMode = "both"
)

// Source represents an inbound webhook source as the API returns it.
//
// Most responses do not carry the signing secret: they set HasSigningSecret and
// SigningSecretLast4 instead. SigningSecret is populated only by Create, which returns the
// generated secret once, and it is nil on every source that came from List or Get. It is also nil
// on a Create response for a provider with no secret to return (built-in key providers such as
// wise, and asana or notion, whose secret arrives after registration).
type Source struct {
	ID             string         `json:"id"`
	OrganizationID string         `json:"organizationId"`
	Name           string         `json:"name"`
	Slug           string         `json:"slug"`
	Provider       SourceProvider `json:"provider"`
	Description    *string        `json:"description"`
	// HasSigningSecret reports whether a signing secret is set. The secret itself is not returned.
	HasSigningSecret FlexBool `json:"hasSigningSecret"`
	// SigningSecret is the full secret, returned only by Create. nil on List and Get responses;
	// use RevealSecret to read it again afterwards.
	SigningSecret *string `json:"signingSecret,omitempty"`
	// SigningSecretLast4 is the last four characters of the signing secret, prefixed with "...".
	SigningSecretLast4 *string `json:"signingSecretLast4"`
	// VerifiesWithoutSecret reports that the provider verifies against a key Hookbase already
	// holds (wise, wise-sandbox, aws-sns), so HasSigningSecret being false is not a gap.
	VerifiesWithoutSecret FlexBool `json:"verifiesWithoutSecret"`
	// AwaitingSigningSecret reports that the provider issues its secret only after the ingest URL
	// is registered with it (asana, notion) and none has been set yet. Events are unverified
	// until one is.
	AwaitingSigningSecret FlexBool `json:"awaitingSigningSecret"`
	// VerifyToken is the Meta verify token, returned in full only by Create for providers that
	// use one (whatsapp). nil everywhere else; use SourcesResource.VerifyToken to read it again.
	VerifyToken *string `json:"verifyToken,omitempty"`
	// RejectInvalidSignatures rejects events whose signature fails verification. It defaults to
	// false, in which case a failing event is flagged with signatureValid: false and delivered.
	RejectInvalidSignatures FlexBool     `json:"rejectInvalidSignatures"`
	RateLimitPerMinute      *int         `json:"rateLimitPerMinute"`
	IsActive                FlexBool     `json:"isActive"`
	CustomDomainID          *string      `json:"customDomainId"`
	IPFilterMode            IPFilterMode `json:"ipFilterMode"`
	IPAllowlist             []string     `json:"ipAllowlist"`
	IPDenylist              []string     `json:"ipDenylist"`
	// EncryptFields are JSONPath expressions whose values are encrypted at rest.
	EncryptFields []string `json:"encryptFields"`
	// MaskFields are JSONPath expressions whose values are masked in stored payloads.
	MaskFields        []string      `json:"maskFields"`
	DedupEnabled      FlexBool      `json:"dedupEnabled"`
	DedupStrategy     DedupStrategy `json:"dedupStrategy"`
	DedupWindowHours  int           `json:"dedupWindowHours"`
	DedupCustomHeader *string       `json:"dedupCustomHeader"`
	// TransientMode - payloads never stored at rest (HIPAA/GDPR compliance)
	TransientMode FlexBool `json:"transientMode"`
	// AllowedMethods - HTTP verbs the ingest endpoint accepts. Empty means any method.
	AllowedMethods []string `json:"allowedMethods"`
	EventCount     int      `json:"eventCount"`
	RouteCount     int      `json:"routeCount"`
	// IngestURL is returned by Get and Create. It is not included in List responses.
	IngestURL *string `json:"ingestUrl"`
	// CatalogProvider is the provider-catalog entry (GET /api/catalog/providers) the source was
	// created from; nil when none was given. It is set on create only.
	CatalogProvider *string `json:"catalogProvider"`
	// Connection is set by Get and List when the source is connected to its provider (Stripe,
	// GitHub or Paddle) with Connect; nil when it isn't. GetConnection reads the whole connection.
	Connection *SourceConnectionSummary `json:"connection,omitempty"`
	// VerificationMethod is how requests are checked: VerificationMethodSignature (the provider's
	// scheme), or bearer, basic or header, where the signing secret is a static credential. Set by
	// Create, Get and List; empty from an API older than header auth, which means signature.
	VerificationMethod SourceVerificationMethod `json:"verificationMethod,omitempty"`
	// VerificationHeader is the header a VerificationMethodHeader source reads its token from,
	// lowercase; nil for every other method.
	VerificationHeader *string `json:"verificationHeader"`
	CreatedAt          string  `json:"createdAt"`
	UpdatedAt          string  `json:"updatedAt"`

	// The fields below name response keys the API has never sent. They decoded to the zero value
	// on every version of this SDK that declared them, so reading one has always told you nothing
	// about the source. They are kept, tagged json:"-", so existing code still compiles; each one
	// names the field that carries the value it was supposed to. They will go in v2.

	// Deprecated: always false. Use RejectInvalidSignatures.
	VerifySignature FlexBool `json:"-"`
	// Deprecated: always nil. Use DedupWindowHours.
	DedupWindow *int `json:"-"`
	// Deprecated: always nil. Use DedupCustomHeader.
	DedupHeaderName *string `json:"-"`
	// Deprecated: always nil. Use RateLimitPerMinute.
	RateLimit *int `json:"-"`
	// Deprecated: always nil. The API has no per-source rate limit window; RateLimitPerMinute is
	// per minute by definition.
	RateLimitWindow *int `json:"-"`
	// Deprecated: always nil. The API does not return a last-event timestamp on a source; query
	// the events endpoint filtered by source instead.
	LastEventAt *string `json:"-"`
}

// CreateSourceParams are the parameters for creating a source.
type CreateSourceParams struct {
	Name string `json:"name"`
	// Slug is required: it forms the ingest URL, /ingest/<org>/<slug>, and cannot be changed later.
	Slug        string          `json:"slug"`
	Provider    *SourceProvider `json:"provider,omitempty"`
	Description *string         `json:"description,omitempty"`
	// SigningSecret supplies the secret the provider signs with. What it must be depends on the
	// provider (see SourceProvider): vendor-issued secrets are required for some providers and
	// format-checked, built-in key providers refuse one with a 400, and for operator-chosen
	// secrets (SecretSourceOperator or SecretSourceEither) omitting it makes the API generate one,
	// returned once on the created source. With a
	// VerificationMethod other than signature it is the static credential instead.
	SigningSecret *string `json:"signingSecret,omitempty"`
	// VerifyToken is the Meta verify token (whatsapp only; any other provider is a 400). Omit it,
	// or send "", and the API generates one, returned once on the created source.
	VerifyToken *string `json:"verifyToken,omitempty"`
	// RejectInvalidSignatures rejects events whose signature fails verification. Defaults to false,
	// or to true with a VerificationMethod other than signature.
	RejectInvalidSignatures *bool          `json:"rejectInvalidSignatures,omitempty"`
	RateLimitPerMinute      *int           `json:"rateLimitPerMinute,omitempty"`
	IPFilterMode            *IPFilterMode  `json:"ipFilterMode,omitempty"`
	IPAllowlist             []string       `json:"ipAllowlist,omitempty"`
	IPDenylist              []string       `json:"ipDenylist,omitempty"`
	EncryptFields           []string       `json:"encryptFields,omitempty"`
	MaskFields              []string       `json:"maskFields,omitempty"`
	DedupEnabled            *bool          `json:"dedupEnabled,omitempty"`
	DedupStrategy           *DedupStrategy `json:"dedupStrategy,omitempty"`
	// DedupWindowHours is the deduplication window in hours, 1 to 168.
	DedupWindowHours *int `json:"dedupWindowHours,omitempty"`
	// DedupCustomHeader is the header to deduplicate on when DedupStrategy is idempotency_key.
	DedupCustomHeader *string `json:"dedupCustomHeader,omitempty"`
	TransientMode     *bool   `json:"transientMode,omitempty"`
	// AllowedMethods restricts the ingest endpoint to these HTTP verbs. Omit for any method.
	AllowedMethods []string `json:"allowedMethods,omitempty"`
	// CatalogProvider records the provider-catalog entry id the source is made from, e.g. a
	// template that saves as a custom HMAC source. The API rejects an id not in the catalog, and
	// it cannot be changed after creation (UpdateSourceParams has no such field).
	CatalogProvider *string `json:"catalogProvider,omitempty"`
	// VerificationMethod checks a static credential in a header instead of the provider's
	// signature (see SourceVerificationMethod); nil uses VerificationMethodSignature. With bearer,
	// basic or header, SigningSecret is that credential (omit it and the API generates one), and
	// RejectInvalidSignatures defaults to true.
	VerificationMethod *SourceVerificationMethod `json:"verificationMethod,omitempty"`
	// VerificationHeader is the header the sender puts the token in, e.g. "X-Webhook-Token".
	// Required with VerificationMethodHeader and not allowed with any other method (a 400 either
	// way). The API stores it lowercase and refuses some names, such as ones ingest stores.
	VerificationHeader *string `json:"verificationHeader,omitempty"`
}

// SourceField names one source setting, for UpdateSourceParams.Clear.
type SourceField string

// The settings PATCH /api/sources/:id accepts a null for.
const (
	SourceDescription SourceField = "description"
	// SourceProviderField clears the provider, which also clears the signing secret and turns off
	// RejectInvalidSignatures.
	SourceProviderField SourceField = "provider"
	// SourceSigningSecret clears the signing secret. For a provider whose secret Hookbase
	// generates, use RotateSecret instead to get a fresh one.
	SourceSigningSecret SourceField = "signingSecret"
	// SourceVerifyToken makes the API generate a fresh Meta verify token (whatsapp only). It is
	// the same as RotateVerifyToken except that the new token is not returned.
	SourceVerifyToken        SourceField = "verifyToken"
	SourceRateLimitPerMinute SourceField = "rateLimitPerMinute"
	SourceIPAllowlist        SourceField = "ipAllowlist"
	SourceIPDenylist         SourceField = "ipDenylist"
	SourceEncryptFields      SourceField = "encryptFields"
	SourceMaskFields         SourceField = "maskFields"
	SourceDedupStrategy      SourceField = "dedupStrategy"
	SourceDedupWindowHours   SourceField = "dedupWindowHours"
	SourceDedupCustomHeader  SourceField = "dedupCustomHeader"
	SourceAllowedMethods     SourceField = "allowedMethods"
	// SourceVerificationHeader clears the verification header. Only a source that is not (or is
	// no longer, in the same update) VerificationMethodHeader can be without one; the API stores
	// none for the other methods anyway.
	SourceVerificationHeader SourceField = "verificationHeader"
)

// clearableSourceFields is the allowlist behind Clear: the fields updateSourceSchema in the API
// declares nullable. Anything else would be a 400 from the server; refusing it here says why.
var clearableSourceFields = map[SourceField]bool{
	SourceDescription:        true,
	SourceProviderField:      true,
	SourceSigningSecret:      true,
	SourceVerifyToken:        true,
	SourceRateLimitPerMinute: true,
	SourceIPAllowlist:        true,
	SourceIPDenylist:         true,
	SourceEncryptFields:      true,
	SourceMaskFields:         true,
	SourceDedupStrategy:      true,
	SourceDedupWindowHours:   true,
	SourceDedupCustomHeader:  true,
	SourceAllowedMethods:     true,
	SourceVerificationHeader: true,
}

// UpdateSourceParams are the parameters for updating a source.
//
// Every field is optional: only the ones set are sent, and only the settings sent are changed.
// To send an explicit null (clear a secret, regenerate a verify token), name the field in Clear.
type UpdateSourceParams struct {
	Name        *string         `json:"name,omitempty"`
	Description *string         `json:"description,omitempty"`
	Provider    *SourceProvider `json:"provider,omitempty"`
	IsActive    *bool           `json:"isActive,omitempty"`
	// SigningSecret replaces the signing secret, subject to the same per-provider rules as on
	// create. Switching Provider to one with a vendor-issued secret needs the new secret in the
	// same update (a 400 otherwise). To clear it, use Clear: []SourceField{SourceSigningSecret}.
	// On a bearer, basic or header source it is the static credential, which can't be cleared.
	SigningSecret *string `json:"signingSecret,omitempty"`
	// VerifyToken sets the Meta verify token (whatsapp only; any other provider is a 400). To have
	// the API generate a fresh one, use Clear: []SourceField{SourceVerifyToken}, or
	// RotateVerifyToken, which also returns it.
	VerifyToken             *string        `json:"verifyToken,omitempty"`
	RejectInvalidSignatures *bool          `json:"rejectInvalidSignatures,omitempty"`
	RateLimitPerMinute      *int           `json:"rateLimitPerMinute,omitempty"`
	IPFilterMode            *IPFilterMode  `json:"ipFilterMode,omitempty"`
	IPAllowlist             []string       `json:"ipAllowlist,omitempty"`
	IPDenylist              []string       `json:"ipDenylist,omitempty"`
	EncryptFields           []string       `json:"encryptFields,omitempty"`
	MaskFields              []string       `json:"maskFields,omitempty"`
	DedupEnabled            *bool          `json:"dedupEnabled,omitempty"`
	DedupStrategy           *DedupStrategy `json:"dedupStrategy,omitempty"`
	DedupWindowHours        *int           `json:"dedupWindowHours,omitempty"`
	DedupCustomHeader       *string        `json:"dedupCustomHeader,omitempty"`
	TransientMode           *bool          `json:"transientMode,omitempty"`
	// AllowedMethods restricts the ingest endpoint to these HTTP verbs. Omit for any method.
	AllowedMethods []string `json:"allowedMethods,omitempty"`
	// VerificationMethod switches how requests are checked (see SourceVerificationMethod). Moving
	// to bearer, basic or header needs the new credential as SigningSecret in the same update,
	// except between bearer and header, which share a plain token and keep it. Moving to one of
	// them from the signature also turns RejectInvalidSignatures on unless the update sets it.
	// Moving back to signature needs the provider's signing secret in the same update for most
	// providers. A missing secret is a 400 either way.
	VerificationMethod *SourceVerificationMethod `json:"verificationMethod,omitempty"`
	// VerificationHeader sets the header a VerificationMethodHeader source reads its token from.
	// Required when switching to header (nil then keeps the header of a source already using
	// header), and not allowed with any other method. Moving to another method drops it. To send
	// a null, use Clear: []SourceField{SourceVerificationHeader}.
	VerificationHeader *string `json:"verificationHeader,omitempty"`

	// Clear names settings to send as an explicit JSON null. Every other field on this struct is a
	// pointer or a slice, where nil means "leave this alone", so nil cannot also mean "set this
	// back to nothing". This follows UpdateEndpointParams.Clear:
	//
	//	params := UpdateSourceParams{Clear: []SourceField{SourceSigningSecret}}
	//
	// Only fields the API accepts null for are allowed; anything else, or a field that is also set
	// on this struct, is a marshalling error rather than a silent choice between them.
	Clear []SourceField `json:"-"`
}

// MarshalJSON adds the nulls Clear names to whatever the struct emits. Update posts this struct
// directly, so this is the PATCH body.
func (p UpdateSourceParams) MarshalJSON() ([]byte, error) {
	type wire UpdateSourceParams
	encoded, err := json.Marshal(wire(p))
	if err != nil {
		return nil, err
	}
	if len(p.Clear) == 0 {
		return encoded, nil
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &body); err != nil {
		return nil, err
	}
	for _, field := range p.Clear {
		if !clearableSourceFields[field] {
			return nil, fmt.Errorf("hookbase: UpdateSourceParams.Clear names %q, which the API does not accept a null for", string(field))
		}
		if _, alsoSet := body[string(field)]; alsoSet {
			return nil, fmt.Errorf("hookbase: UpdateSourceParams.Clear names %q but that field is also set; clear it or set it, not both", string(field))
		}
		body[string(field)] = json.RawMessage("null")
	}
	return json.Marshal(body)
}

// ListSourcesParams are the parameters for listing sources.
type ListSourcesParams struct {
	Page     *int `json:"page,omitempty"`
	PageSize *int `json:"pageSize,omitempty"`
	// Deprecated: the API does not filter sources and ignores Search, Provider and IsActive; the
	// page holds every source. Filter the returned sources yourself.
	Search   *string         `json:"search,omitempty"`
	Provider *SourceProvider `json:"provider,omitempty"`
	IsActive *bool           `json:"isActive,omitempty"`
}

func (p *ListSourcesParams) toQuery() url.Values {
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
	if p.Search != nil {
		q.Set("search", *p.Search)
	}
	if p.Provider != nil {
		q.Set("provider", string(*p.Provider))
	}
	if p.IsActive != nil {
		q.Set("isActive", btoa(*p.IsActive))
	}
	return q
}

// SourcesResource provides access to source-related API endpoints.
type SourcesResource struct {
	t *transport
}

// List returns a paginated list of sources.
func (r *SourcesResource) List(ctx context.Context, params *ListSourcesParams, opts ...RequestOption) (*PageResponse[Source], error) {
	var q url.Values
	if params != nil {
		q = params.toQuery()
	}
	var resp struct {
		Sources    []Source `json:"sources"`
		Pagination struct {
			Total    int `json:"total"`
			Page     int `json:"page"`
			PageSize int `json:"pageSize"`
		} `json:"pagination"`
	}
	if err := r.t.do(ctx, "GET", "/api/sources", q, nil, &resp, opts...); err != nil {
		return nil, err
	}
	page := &PageResponse[Source]{
		Data:     resp.Sources,
		Total:    resp.Pagination.Total,
		Page:     resp.Pagination.Page,
		PageSize: resp.Pagination.PageSize,
		HasMore:  resp.Pagination.Page*resp.Pagination.PageSize < resp.Pagination.Total,
	}
	return page, nil
}

// Get returns a source by ID or slug. An unknown ID or slug is a *NotFoundError.
func (r *SourcesResource) Get(ctx context.Context, id string, opts ...RequestOption) (*Source, error) {
	var resp struct {
		Source Source `json:"source"`
	}
	if err := r.t.do(ctx, "GET", "/api/sources/"+url.PathEscape(id), nil, nil, &resp, opts...); err != nil {
		return nil, err
	}
	return &resp.Source, nil
}

// Create creates a new source.
func (r *SourcesResource) Create(ctx context.Context, params *CreateSourceParams, opts ...RequestOption) (*Source, error) {
	var resp struct {
		Source Source `json:"source"`
	}
	if err := r.t.do(ctx, "POST", "/api/sources", nil, params, &resp, opts...); err != nil {
		return nil, err
	}
	return &resp.Source, nil
}

// Update updates a source. The API answers {success: true} rather than the updated source; call
// Get to read it back.
func (r *SourcesResource) Update(ctx context.Context, id string, params *UpdateSourceParams, opts ...RequestOption) error {
	return r.t.do(ctx, "PATCH", "/api/sources/"+url.PathEscape(id), nil, params, nil, opts...)
}

// Delete deletes a source.
func (r *SourcesResource) Delete(ctx context.Context, id string, opts ...RequestOption) error {
	return r.t.do(ctx, "DELETE", "/api/sources/"+url.PathEscape(id), nil, nil, nil, opts...)
}

// RotateSecret replaces the signing secret with a freshly generated one and returns it.
//
// It only applies where Hookbase can choose the secret, which includes providers whose catalog
// SecretSource is operator or either. The API answers with a 400 (a
// *ValidationError) for providers whose key is built in (wise, aws-sns), that verify with a
// public key (paste the vendor's new key with Update instead), that issue their own secret
// (standard-webhooks and friends: regenerate it at the vendor, then Update), and whose secret
// arrives after registration (asana, notion).
func (r *SourcesResource) RotateSecret(ctx context.Context, id string, opts ...RequestOption) (string, error) {
	var resp struct {
		SigningSecret string `json:"signingSecret"`
	}
	if err := r.t.do(ctx, "POST", "/api/sources/"+url.PathEscape(id)+"/rotate-secret", nil, nil, &resp, opts...); err != nil {
		return "", err
	}
	return resp.SigningSecret, nil
}

// RevealSecret reveals the signing secret for a source. A source with no secret is a
// *NotFoundError.
func (r *SourcesResource) RevealSecret(ctx context.Context, id string, opts ...RequestOption) (string, error) {
	var resp struct {
		SigningSecret string `json:"signingSecret"`
	}
	if err := r.t.do(ctx, "GET", "/api/sources/"+url.PathEscape(id)+"/reveal-secret", nil, nil, &resp, opts...); err != nil {
		return "", err
	}
	return resp.SigningSecret, nil
}

// VerifyToken returns the Meta verify token for a source (whatsapp). A provider with no verify
// token is a 400 (*ValidationError).
func (r *SourcesResource) VerifyToken(ctx context.Context, id string, opts ...RequestOption) (string, error) {
	var resp struct {
		VerifyToken string `json:"verifyToken"`
	}
	if err := r.t.do(ctx, "GET", "/api/sources/"+url.PathEscape(id)+"/verify-token", nil, nil, &resp, opts...); err != nil {
		return "", err
	}
	return resp.VerifyToken, nil
}

// RotateVerifyToken generates a new Meta verify token for a source and returns it. Meta checks
// the token only when the callback URL is (re)registered, so paste the new one there.
func (r *SourcesResource) RotateVerifyToken(ctx context.Context, id string, opts ...RequestOption) (string, error) {
	var resp struct {
		VerifyToken string `json:"verifyToken"`
	}
	if err := r.t.do(ctx, "POST", "/api/sources/"+url.PathEscape(id)+"/rotate-verify-token", nil, nil, &resp, opts...); err != nil {
		return "", err
	}
	return resp.VerifyToken, nil
}

// PendingVerification is a verification token a vendor delivered to the ingest URL during
// registration (notion), parked until an operator adopts it as the signing secret.
type PendingVerification struct {
	Provider   string  `json:"provider"`
	Token      string  `json:"token"`
	ReceivedAt string  `json:"receivedAt"`
	ClientIP   *string `json:"clientIp"`
}

// GetPendingVerification returns the verification token waiting for a source. When none is
// waiting (or the source does not exist) it returns a *NotFoundError; check with errors.As.
//
// The token arrived unauthenticated, so paste it into the vendor's verify form first and only
// then AdoptPendingVerification: a planted token simply fails there.
func (r *SourcesResource) GetPendingVerification(ctx context.Context, id string, opts ...RequestOption) (*PendingVerification, error) {
	var resp PendingVerification
	if err := r.t.do(ctx, "GET", "/api/sources/"+url.PathEscape(id)+"/pending-verification", nil, nil, &resp, opts...); err != nil {
		return nil, err
	}
	return &resp, nil
}

// AdoptPendingVerification makes the waiting verification token the source's signing secret.
// When none is waiting it returns a *NotFoundError.
func (r *SourcesResource) AdoptPendingVerification(ctx context.Context, id string, opts ...RequestOption) error {
	return r.t.do(ctx, "POST", "/api/sources/"+url.PathEscape(id)+"/pending-verification/adopt", nil, nil, nil, opts...)
}

// SourceConnectionStatus is the state of a source's connection to its provider. It is an open
// string type: a status the API adds later decodes as is.
type SourceConnectionStatus string

const (
	// ConnectionStatusPending: a connect is in progress.
	ConnectionStatusPending SourceConnectionStatus = "pending"
	// ConnectionStatusActive: the webhook is registered and in use.
	ConnectionStatusActive SourceConnectionStatus = "active"
	// ConnectionStatusError: the last recovery run failed; SourceConnection.LastError says why.
	ConnectionStatusError SourceConnectionStatus = "error"
	// ConnectionStatusCredentialInvalid: the provider refused the stored key. Replace it with
	// UpdateConnection.
	ConnectionStatusCredentialInvalid SourceConnectionStatus = "credential_invalid"
)

// RecoveryMethod is how connected-source recovery gets a missed event to its source. It is an open
// string type.
type RecoveryMethod string

const (
	// RecoverySelfIngest: Hookbase fetched the Stripe event and ingested it itself.
	RecoverySelfIngest RecoveryMethod = "self_ingest"
	// RecoveryRedelivery: GitHub was asked to redeliver the delivery.
	RecoveryRedelivery RecoveryMethod = "redelivery"
	// RecoveryReplay: Paddle was asked to replay the notification.
	RecoveryReplay RecoveryMethod = "replay"
)

// RecoveryItemStatus is what became of an event recovery found missing. It is an open string type.
type RecoveryItemStatus string

const (
	// RecoveryItemPending: requested or to be retried, and not arrived yet.
	RecoveryItemPending RecoveryItemStatus = "pending"
	// RecoveryItemRecovered: it reached the source.
	RecoveryItemRecovered RecoveryItemStatus = "recovered"
	// RecoveryItemGaveUp: 3 attempts failed, or the provider no longer has it.
	RecoveryItemGaveUp RecoveryItemStatus = "gave_up"
)

// SourceConnectionSummary is what Get and List say about a source's connection to its provider
// (Source.Connection). GetConnection reads the whole connection.
type SourceConnectionSummary struct {
	// Provider is stripe, github or paddle.
	Provider SourceProvider         `json:"provider"`
	Status   SourceConnectionStatus `json:"status"`
	// Environment comes from the key: live or test (Stripe), live (GitHub), live or sandbox
	// (Paddle).
	Environment string `json:"environment"`
	// ReconcileEnabled reports that recovery is on.
	ReconcileEnabled bool `json:"reconcileEnabled"`
}

// SourceConnection is a source's connection to its provider (Stripe, GitHub or Paddle): the
// webhook Hookbase registered with the stored API key, and the state of recovery. The key itself
// is never returned; CredentialHint identifies it.
type SourceConnection struct {
	ID string `json:"id"`
	// Provider is stripe, github or paddle.
	Provider SourceProvider `json:"provider"`
	// Environment comes from the key: live or test (Stripe), live (GitHub), live or sandbox
	// (Paddle).
	Environment string                 `json:"environment"`
	Status      SourceConnectionStatus `json:"status"`
	// CredentialHint is the key's prefix and its last 4 characters, e.g. "rk_live_…a1b2".
	CredentialHint string `json:"credentialHint"`
	// CredentialExpiresAt is when the key expires, where the provider says (GitHub fine-grained
	// tokens); nil otherwise.
	CredentialExpiresAt *string `json:"credentialExpiresAt"`
	// AccountLabel names the provider account: "Stripe (live mode)", the GitHub "owner/repo" or
	// organization, "Paddle (sandbox)". nil while a connect is pending.
	AccountLabel *string `json:"accountLabel"`
	// RemoteID is the provider's id for the webhook Hookbase created; nil until it is registered.
	RemoteID *string `json:"remoteId"`
	// Events are the event types the webhook was registered with; ["*"] for every event.
	Events []string `json:"events"`
	// PriorSourceSettings are the source's settings before connect changed them. Disconnect
	// doesn't restore them. nil while a connect is pending.
	PriorSourceSettings *SourcePriorSettings `json:"priorSourceSettings"`
	// GitHubTarget is where a GitHub webhook is; nil for other providers.
	GitHubTarget *GitHubTarget `json:"githubTarget"`
	// ReconcileEnabled reports that recovery is on. It is on from connect; recovery runs only on
	// Pro and Business plans.
	ReconcileEnabled bool `json:"reconcileEnabled"`
	// Running reports a recovery run (or a cleanup attempt) in progress.
	Running bool `json:"running"`
	// NextRunAt is when recovery is next due; nil when recovery is off or Status is pending or
	// credential_invalid.
	NextRunAt *string `json:"nextRunAt"`
	LastRunAt *string `json:"lastRunAt"`
	// LastRun is the last recovery run's result; nil before the first run.
	LastRun *RecoveryRun `json:"lastRun"`
	// LastError says why the last run failed, while Status is error or credential_invalid.
	LastError           *string `json:"lastError"`
	ConsecutiveFailures int     `json:"consecutiveFailures"`
	// RecoveredTotal is the number of events recovery has got to the source since connect.
	RecoveredTotal int    `json:"recoveredTotal"`
	CreatedAt      string `json:"createdAt"`
	UpdatedAt      string `json:"updatedAt"`
}

// SourcePriorSettings are a source's settings from before Connect set it up to verify the
// provider's signatures.
type SourcePriorSettings struct {
	Provider                *SourceProvider `json:"provider"`
	HadSigningSecret        bool            `json:"hadSigningSecret"`
	RejectInvalidSignatures *bool           `json:"rejectInvalidSignatures"`
	DedupEnabled            *bool           `json:"dedupEnabled"`
	DedupStrategy           *DedupStrategy  `json:"dedupStrategy"`
	DedupWindowHours        *int            `json:"dedupWindowHours"`
	DedupCustomHeader       *string         `json:"dedupCustomHeader"`
}

// GitHubTarget is where a connected GitHub source's webhook is: Kind "repo" sets Owner and Repo,
// Kind "org" sets Org.
type GitHubTarget struct {
	Kind  string `json:"kind"`
	Owner string `json:"owner,omitempty"`
	Repo  string `json:"repo,omitempty"`
	Org   string `json:"org,omitempty"`
}

// RecoveryRun is the result of one recovery run (SourceConnection.LastRun).
type RecoveryRun struct {
	StartedAt  string `json:"startedAt"`
	FinishedAt string `json:"finishedAt"`
	// Found is the number of events the provider listed as not delivered.
	Found int `json:"found"`
	// AlreadyReceived is the number the source turned out to have received after all.
	AlreadyReceived int `json:"alreadyReceived"`
	// Recovered is the number that reached the source: Stripe events Hookbase ingested, and
	// earlier redeliveries or replays that have since arrived.
	Recovered int `json:"recovered"`
	// Requested is the number of redeliveries (GitHub) and replays (Paddle) requested.
	Requested int `json:"requested"`
	// GaveUp is the number given up on: 3 attempts failed, or the provider no longer has them.
	GaveUp int `json:"gaveUp"`
	// Behind reports more to scan; the next run is due within 2 minutes instead of 15.
	Behind bool `json:"behind"`
	// StoppedReason says why the run ended: caught_up, behind, rate_limited, credential_invalid,
	// provider_error, needs_action (something at the provider or on the source has to change;
	// LastError says what), source_unavailable (the source is disabled), ingest_error or
	// internal_error.
	StoppedReason string `json:"stoppedReason"`
	// DroppedBefore is set for Stripe only, when the scan skipped events from before this time,
	// which were past the lookback window.
	DroppedBefore *string `json:"droppedBefore,omitempty"`
}

// RecoveryItem is an event recovery found missing for a source, and what became of it (the
// recovery ledger).
type RecoveryItem struct {
	// ProviderEventID is the provider's event id: evt_... (Stripe), the delivery guid (GitHub),
	// the event id (Paddle).
	ProviderEventID string             `json:"providerEventId"`
	Method          RecoveryMethod     `json:"method"`
	Status          RecoveryItemStatus `json:"status"`
	Attempts        int                `json:"attempts"`
	// ProviderRef is the provider's id for the delivery (GitHub) or notification (Paddle) that was
	// retried; nil for Stripe.
	ProviderRef *string `json:"providerRef"`
	// EventID is the Hookbase event it arrived as, when known.
	EventID       *string `json:"eventId"`
	FirstSeenAt   string  `json:"firstSeenAt"`
	LastAttemptAt *string `json:"lastAttemptAt"`
	RecoveredAt   *string `json:"recoveredAt"`
}

// EventRecovery says how connected-source recovery got an event to its source
// (EventDetail.Recovery).
type EventRecovery struct {
	// Method is self_ingest (Stripe), redelivery (GitHub) or replay (Paddle).
	Method      RecoveryMethod `json:"method"`
	RecoveredAt string         `json:"recoveredAt"`
}

// redactedCredential replaces a provider key when connection params are printed.
const redactedCredential = "[REDACTED]"

// ConnectSourceParams are the parameters for connecting a source to its provider.
//
// Credential is a provider API key. Printing the params (fmt with any verb, the log package, or
// log/slog) shows it as [REDACTED], and WithDebug redacts it from the logged request; only the
// request itself carries it.
type ConnectSourceParams struct {
	// Provider is required: stripe, github or paddle. It must match the source's provider when the
	// source has one.
	Provider SourceProvider `json:"provider"`
	// Credential is required: a least-privilege provider API key (1 to 300 characters). Stripe: a
	// restricted key (rk_live_ or rk_test_) with Webhook Endpoints: Write and Events: Read. GitHub:
	// a fine-grained personal access token (github_pat_) limited to the repository or
	// organization, with Webhooks: Read and write. Paddle: an API key (pdl_live_apikey_ or
	// pdl_sdbx_apikey_) with notification_setting.write and notification.write. The key's prefix
	// sets the connection's environment.
	Credential string `json:"credential"`
	// Events are the event types to subscribe the webhook to (1 to 300), in the provider's names:
	// invoice.paid (Stripe), pull_request (GitHub), transaction.completed (Paddle). Omit it, or
	// send ["*"] alone, for every event.
	Events []string `json:"events,omitempty"`
	// GitHubRepository is "owner/repo", for GitHub only. Give it or GitHubOrganization, not both.
	GitHubRepository *string `json:"githubRepository,omitempty"`
	// GitHubOrganization is an organization name, for GitHub only: a webhook on all its
	// repositories.
	GitHubOrganization *string `json:"githubOrganization,omitempty"`
}

// redactedConnectSourceParams has ConnectSourceParams' fields without its methods, so printing it
// doesn't call Format again.
type redactedConnectSourceParams ConnectSourceParams

func (p ConnectSourceParams) redactedCopy() redactedConnectSourceParams {
	r := redactedConnectSourceParams(p)
	if r.Credential != "" {
		r.Credential = redactedCredential
	}
	return r
}

// Format prints the params with Credential replaced by [REDACTED], for every verb (%v, %+v, %#v,
// %s ...).
func (p ConnectSourceParams) Format(f fmt.State, verb rune) {
	fmt.Fprintf(f, fmt.FormatString(f, verb), p.redactedCopy())
}

// LogValue gives log/slog the params with Credential replaced by [REDACTED].
func (p ConnectSourceParams) LogValue() slog.Value {
	return slog.AnyValue(p.redactedCopy())
}

// UpdateSourceConnectionParams are the parameters for updating a source's connection. Set at least
// one field; only the fields set are sent.
//
// Like ConnectSourceParams, printing the params shows Credential as [REDACTED].
type UpdateSourceConnectionParams struct {
	// Credential replaces the provider API key with one for the same provider account and
	// environment, with the permissions Connect needs. Saving a key sets the status back to active,
	// clears LastError and ConsecutiveFailures, and schedules a recovery run.
	Credential *string `json:"credential,omitempty"`
	// ReconcileEnabled turns recovery on or off. true needs a Pro or Business plan.
	ReconcileEnabled *bool `json:"reconcileEnabled,omitempty"`
}

// redactedUpdateSourceConnectionParams has UpdateSourceConnectionParams' fields without its
// methods.
type redactedUpdateSourceConnectionParams UpdateSourceConnectionParams

func (p UpdateSourceConnectionParams) redactedCopy() redactedUpdateSourceConnectionParams {
	r := redactedUpdateSourceConnectionParams(p)
	if r.Credential != nil {
		r.Credential = Ptr(redactedCredential)
	}
	return r
}

// Format prints the params with Credential replaced by [REDACTED], for every verb.
func (p UpdateSourceConnectionParams) Format(f fmt.State, verb rune) {
	fmt.Fprintf(f, fmt.FormatString(f, verb), p.redactedCopy())
}

// LogValue gives log/slog the params with Credential replaced by [REDACTED].
func (p UpdateSourceConnectionParams) LogValue() slog.Value {
	return slog.AnyValue(p.redactedCopy())
}

// ConnectSourceResult is what Connect returns.
type ConnectSourceResult struct {
	Connection SourceConnection `json:"connection"`
	// Warnings lists anything to fix at the provider or on the source: other webhooks that already
	// deliver to this source (they sign with a different secret, so their deliveries now fail
	// verification), or a Stripe source's IP allowlist, which would block recovered events.
	Warnings []string `json:"warnings"`
}

// DisconnectSourceResult is what Disconnect returns. A provider failure doesn't fail the
// disconnect; RemoteRemoved, Retrying and Message say what became of the webhook.
type DisconnectSourceResult struct {
	Success bool `json:"success"`
	// RemoteRemoved reports that the provider's webhook is gone (or was already).
	RemoteRemoved bool `json:"remoteRemoved"`
	// Retrying reports that the webhook couldn't be removed now; Hookbase keeps trying in the
	// background.
	Retrying bool `json:"retrying"`
	// Message says what happened to the webhook when it wasn't removed, e.g. that it must be
	// deleted at the provider. nil when it was removed.
	Message *string `json:"message"`
}

// ListRecoveryItemsParams are the parameters for listing a source's recovery items.
type ListRecoveryItemsParams struct {
	// Status keeps only items with this status. Omit it for all.
	Status *RecoveryItemStatus `json:"status,omitempty"`
	// Limit is the number of items, 1 to 100. Defaults to 50.
	Limit *int `json:"limit,omitempty"`
}

func (p *ListRecoveryItemsParams) toQuery() url.Values {
	if p == nil {
		return nil
	}
	q := url.Values{}
	if p.Status != nil {
		q.Set("status", string(*p.Status))
	}
	if p.Limit != nil {
		q.Set("limit", itoa(*p.Limit))
	}
	return q
}

// GetConnection returns the source's connection to its provider, or nil (and no error) when the
// source isn't connected. An unknown source is a *NotFoundError.
func (r *SourcesResource) GetConnection(ctx context.Context, id string, opts ...RequestOption) (*SourceConnection, error) {
	var resp struct {
		Connection *SourceConnection `json:"connection"`
	}
	if err := r.t.do(ctx, "GET", "/api/sources/"+url.PathEscape(id)+"/connection", nil, nil, &resp, opts...); err != nil {
		return nil, err
	}
	return resp.Connection, nil
}

// Connect connects the source to its provider (Stripe, GitHub or Paddle) with a least-privilege
// API key. Hookbase registers a webhook at the source's ingest URL, takes its signing secret, and
// sets the source up to verify it (PriorSourceSettings records what it changed). While the source
// is connected, changing its signing secret, provider or duplicate-detection settings is a 409
// (*ConflictError, Code SOURCE_CONNECTED). Admin or owner only; an API key needs the write scope.
// Attempts share a limit with key updates of 10 an hour per organization.
//
// The request is sent once unless it gets a 429: after a 5xx, a network error or a
// WithRequestTimeout deadline it is not resent, since the provider may already have registered
// the webhook. A 503 with Code CONNECT_OUTCOME_UNKNOWN (an *APIError) means Hookbase couldn't
// confirm the outcome; call GetConnection in a minute and connect again only if it is still nil.
//
// Errors carry the body's code in APIError.Code: a 400 *ValidationError is INVALID_CREDENTIAL (a
// key of the wrong shape or kind) or invalid input; a 422 *ValidationError is
// PROVIDER_CREDENTIAL_INVALID, PROVIDER_PERMISSION_DENIED, PROVIDER_NOT_FOUND or
// PROVIDER_REJECTED; a 409 *ConflictError is CONNECTION_CONFLICT; a 429 *RateLimitError is
// RATE_LIMITED or PROVIDER_RATE_LIMITED; a 502 is PROVIDER_UNAVAILABLE; a 503 is
// CONNECT_OUTCOME_UNKNOWN or RATE_LIMIT_UNAVAILABLE.
func (r *SourcesResource) Connect(ctx context.Context, id string, params *ConnectSourceParams, opts ...RequestOption) (*ConnectSourceResult, error) {
	if params == nil {
		return nil, &Error{Message: "hookbase: Sources.Connect requires params with a Provider and a Credential"}
	}
	var resp ConnectSourceResult
	opts = append([]RequestOption{withoutAmbiguousRetry()}, opts...)
	if err := r.t.do(ctx, "PUT", "/api/sources/"+url.PathEscape(id)+"/connection", nil, params, &resp, opts...); err != nil {
		return nil, err
	}
	return &resp, nil
}

// UpdateConnection replaces the connection's provider API key, turns recovery on or off, or both,
// and returns the updated connection. A source that isn't connected is a *NotFoundError. Admin or
// owner only.
//
// With a Credential it is sent once unless it gets a 429, as Connect is, and shares Connect's
// rate limit; with only ReconcileEnabled it is retried like any other update.
func (r *SourcesResource) UpdateConnection(ctx context.Context, id string, params *UpdateSourceConnectionParams, opts ...RequestOption) (*SourceConnection, error) {
	if params == nil {
		return nil, &Error{Message: "hookbase: Sources.UpdateConnection requires params with a Credential or ReconcileEnabled"}
	}
	if params.Credential != nil {
		opts = append([]RequestOption{withoutAmbiguousRetry()}, opts...)
	}
	var resp struct {
		Connection SourceConnection `json:"connection"`
	}
	if err := r.t.do(ctx, "PATCH", "/api/sources/"+url.PathEscape(id)+"/connection", nil, params, &resp, opts...); err != nil {
		return nil, err
	}
	return &resp.Connection, nil
}

// Disconnect disconnects the source from its provider: Hookbase deletes the webhook it registered
// and the stored key, and recovery stops. The source keeps its current settings, signing secret
// included. A source that isn't connected is a *NotFoundError; one with a connect in progress is
// a *ConflictError (CONNECTION_CONFLICT). Admin or owner only.
func (r *SourcesResource) Disconnect(ctx context.Context, id string, opts ...RequestOption) (*DisconnectSourceResult, error) {
	var resp DisconnectSourceResult
	if err := r.t.do(ctx, "DELETE", "/api/sources/"+url.PathEscape(id)+"/connection", nil, nil, &resp, opts...); err != nil {
		return nil, err
	}
	return &resp, nil
}

// RunRecovery queues a recovery run for the source within the next minute, instead of at the next
// scheduled one; read GetConnection's LastRun for its result. It needs a Pro or Business plan (a
// *ForbiddenError otherwise). A source that isn't connected is a *NotFoundError. A refusal is a
// *ConflictError with Code RECONCILE_REFUSED and a Reason: pending, credential_invalid, disabled,
// running or too_soon.
func (r *SourcesResource) RunRecovery(ctx context.Context, id string, opts ...RequestOption) error {
	return r.t.do(ctx, "POST", "/api/sources/"+url.PathEscape(id)+"/connection/reconcile", nil, nil, nil, opts...)
}

// ListRecoveryItems returns the source's recovery ledger, newest first: the events recovery found
// missing and what became of each. Items are kept for 35 days after their last change. The list
// is empty when the source isn't connected.
func (r *SourcesResource) ListRecoveryItems(ctx context.Context, id string, params *ListRecoveryItemsParams, opts ...RequestOption) ([]RecoveryItem, error) {
	var resp struct {
		Items []RecoveryItem `json:"items"`
	}
	if err := r.t.do(ctx, "GET", "/api/sources/"+url.PathEscape(id)+"/connection/items", params.toQuery(), nil, &resp, opts...); err != nil {
		return nil, err
	}
	if resp.Items == nil {
		resp.Items = []RecoveryItem{}
	}
	return resp.Items, nil
}

// Export exports sources as JSON.
func (r *SourcesResource) Export(ctx context.Context, ids []string, opts ...RequestOption) (interface{}, error) {
	var q url.Values
	if len(ids) > 0 {
		q = url.Values{"ids": {joinIDs(ids)}}
	}
	var resp interface{}
	if err := r.t.do(ctx, "GET", "/api/sources/export", q, nil, &resp, opts...); err != nil {
		return nil, err
	}
	return resp, nil
}

// ImportSourcesParams are the parameters for importing sources.
type ImportSourcesParams struct {
	Sources []map[string]interface{} `json:"sources"`
	// ConflictStrategy is what to do with an item whose slug already exists: skip, rename or
	// overwrite. The API requires one; Import sends skip when it is nil.
	ConflictStrategy *string `json:"conflictStrategy,omitempty"`
	// ValidateOnly reports what would happen without changing anything.
	ValidateOnly *bool `json:"validateOnly,omitempty"`
}

// defaultConflictStrategy is what the Import methods send when ConflictStrategy is nil: the API
// rejects an import without one, and skip is what the other Hookbase SDKs send.
const defaultConflictStrategy = "skip"

// ImportResult is the result of importing sources, destinations or routes.
//
// The API answers in a few shapes (the import handlers in api/src/routes/sources.ts,
// destinations.ts and routes.ts), all decoded here; a field a given call does not send is left at
// its zero value:
//
//   - sources and destinations, applied: Success, Summary (Imported, Skipped, Overwritten,
//     Failed) and Details (the names, and the failures with their error);
//   - sources and destinations with ValidateOnly: Valid, ValidationResults and Summary (Total,
//     ToCreate, ToOverwrite, ToSkip, Errors);
//   - routes, applied: Success, ImportedNames, SkippedNames, Failures and Summary (Total,
//     Imported, Skipped, Errors);
//   - routes with ValidateOnly: Success, ValidateOnly, ValidationResults and Summary (Total,
//     Valid, Skipped, Overwrite, Errors).
type ImportResult struct {
	Success bool `json:"success"`
	// Valid is set by a validate-only source or destination import: whether no item has status
	// error.
	Valid *bool `json:"valid,omitempty"`
	// ValidateOnly is true on a validate-only route import.
	ValidateOnly      bool                     `json:"validateOnly,omitempty"`
	Summary           *ImportSummary           `json:"summary,omitempty"`
	Details           *ImportDetails           `json:"details,omitempty"`
	ValidationResults []ImportValidationResult `json:"validationResults,omitempty"`
	// ImportedNames is set by a route import: the names of the routes created.
	ImportedNames []string `json:"imported,omitempty"`
	// SkippedNames is set by a route import: the names of the routes skipped.
	SkippedNames []string `json:"skipped,omitempty"`
	// Failures is set by a route import: the routes that failed, and why.
	Failures []ImportFailure `json:"errors,omitempty"`

	// The fields below name keys the API has never sent in this shape: imported, skipped and
	// errors are lists of names on a route import (an error to decode into these ints) and absent
	// on the others. They are kept, tagged json:"-", so existing code still compiles. They will go
	// in v2.

	// Deprecated: always zero. Use Summary.Imported.
	Imported int `json:"-"`
	// Deprecated: always zero. Use Summary.Skipped.
	Skipped int `json:"-"`
	// Deprecated: always zero. Use Summary.Failed (sources, destinations) or Summary.Errors
	// (routes, and every validate-only import).
	Errors int `json:"-"`
	// Deprecated: always nil. Use Details (sources, destinations), ImportedNames, SkippedNames and
	// Failures (routes), or ValidationResults (validate-only).
	Results []ImportDetail `json:"-"`
}

// ImportSummary holds the counts from an import. Which ones are set depends on the resource and on
// ValidateOnly; see ImportResult. Unset counts are nil.
type ImportSummary struct {
	Total    *int `json:"total,omitempty"`
	Imported *int `json:"imported,omitempty"`
	Skipped  *int `json:"skipped,omitempty"`
	// Overwritten is set by an applied source or destination import.
	Overwritten *int `json:"overwritten,omitempty"`
	// Failed is set by an applied source or destination import.
	Failed *int `json:"failed,omitempty"`
	// Errors is set by a route import and by every validate-only import.
	Errors      *int `json:"errors,omitempty"`
	ToCreate    *int `json:"toCreate,omitempty"`
	ToOverwrite *int `json:"toOverwrite,omitempty"`
	ToSkip      *int `json:"toSkip,omitempty"`
	// Valid is set by a validate-only route import: the routes that would be created.
	Valid *int `json:"valid,omitempty"`
	// Overwrite is set by a validate-only route import: the routes that would be overwritten.
	Overwrite *int `json:"overwrite,omitempty"`
}

// ImportDetails is the per-item outcome of an applied source or destination import, by name.
type ImportDetails struct {
	Imported    []string        `json:"imported"`
	Skipped     []string        `json:"skipped"`
	Overwritten []string        `json:"overwritten"`
	Failed      []ImportFailure `json:"failed"`
}

// ImportFailure is an imported item that failed, and why.
type ImportFailure struct {
	Name  string `json:"name"`
	Error string `json:"error"`
}

// ImportValidationResult is how one item of an import was, or would be, handled.
type ImportValidationResult struct {
	// Index is the item's position in the list sent.
	Index int    `json:"index"`
	Name  string `json:"name"`
	// Slug is set for sources and destinations only.
	Slug string `json:"slug,omitempty"`
	// Status is valid, error, skip, rename or overwrite.
	Status   string   `json:"status"`
	Errors   []string `json:"errors"`
	Warnings []string `json:"warnings"`
	// ResolvedSlug is the slug a source or destination gets under the rename strategy.
	ResolvedSlug *string `json:"resolvedSlug,omitempty"`
	// ResolvedName is the name a route gets under the rename strategy.
	ResolvedName *string `json:"resolvedName,omitempty"`
}

// ImportDetail describes the result of importing a single item.
//
// Deprecated: the API sends no per-item results in this shape; ImportResult.Results is always
// nil. See ImportDetails, ImportFailure and ImportValidationResult.
type ImportDetail struct {
	Name   string  `json:"name"`
	Status string  `json:"status"`
	Error  *string `json:"error,omitempty"`
}

// Import imports sources from JSON.
func (r *SourcesResource) Import(ctx context.Context, params *ImportSourcesParams, opts ...RequestOption) (*ImportResult, error) {
	var resp ImportResult
	body := ImportSourcesParams{}
	if params != nil {
		body = *params
	}
	if body.ConflictStrategy == nil {
		body.ConflictStrategy = Ptr(defaultConflictStrategy)
	}
	if err := r.t.do(ctx, "POST", "/api/sources/import", nil, body, &resp, opts...); err != nil {
		return nil, err
	}
	return &resp, nil
}

// BulkDeleteResult is the result of a bulk delete operation.
type BulkDeleteResult struct {
	Success bool `json:"success"`
	Deleted int  `json:"deleted"`
}

// BulkDelete deletes up to 100 sources. If any ID does not belong to the organization, nothing
// is deleted and the API answers with a 400.
func (r *SourcesResource) BulkDelete(ctx context.Context, ids []string, opts ...RequestOption) (*BulkDeleteResult, error) {
	var resp BulkDeleteResult
	body := map[string]interface{}{"ids": ids}
	if err := r.t.do(ctx, "DELETE", "/api/sources/bulk", nil, body, &resp, opts...); err != nil {
		return nil, err
	}
	return &resp, nil
}
