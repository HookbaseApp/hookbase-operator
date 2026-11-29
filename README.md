# Hookbase Kubernetes Operator

A Kubernetes operator for managing [Hookbase](https://hookbase.app) webhook resources declaratively using Custom Resource Definitions (CRDs).

## Features

- **Declarative webhook management** — Define sources, destinations, routes, and tunnels as Kubernetes resources
- **Connected sources** — Connect a Stripe, GitHub or Paddle source with a least-privilege API key: Hookbase registers the provider's webhook, takes its signing secret, and recovers missed events
- **Automatic reconciliation** — Operator syncs CRD state with the Hookbase API, with drift detection
- **Agent sidecar** — WebSocket-based tunnel agent for forwarding webhooks to in-cluster services
- **Admission webhooks** — Optional validation for CIDR ranges, slug immutability, and filter mutual exclusion
- **Prometheus metrics** — Built-in metrics endpoint with optional ServiceMonitor

## Prerequisites

- Kubernetes 1.28+
- Helm 3.x
- A [Hookbase](https://hookbase.app) account and API key

## Installation

### 1. Create a Hookbase API key

Log in to [hookbase.app](https://hookbase.app), go to **Settings > API Keys**, and create a key with full access. The key will start with `whr_`.

### 2. Install with Helm

```bash
# Create namespace and API key secret
kubectl create namespace hookbase-system
kubectl create secret generic hookbase-api-key \
  -n hookbase-system \
  --from-literal=apiKey="whr_your_api_key_here"

# Install the operator from a release tag (the chart is not published to a Helm repo)
git clone --branch v0.6.0 https://github.com/HookbaseApp/hookbase-operator.git
cd hookbase-operator

helm install hookbase-operator ./chart \
  -n hookbase-system \
  --set hookbase.apiKeySecretRef.name=hookbase-api-key
```

### 3. Verify

```bash
kubectl get pods -n hookbase-system
kubectl get crds | grep hookbase
```

## Usage

### WebhookSource

```yaml
apiVersion: hookbase.io/v1alpha1
kind: WebhookSource
metadata:
  name: github-webhooks
spec:
  name: GitHub Webhooks
  slug: github-webhooks
  provider: github
  rejectInvalidSignatures: true
  signingSecretRef:
    name: github-webhook-secret
    key: secret
```

Signing secrets and verify tokens:

- `spec.signingSecretRef` (default key `signingSecret`) is read and sent to Hookbase on create, and
  again whenever that Secret changes. The operator never writes to a Secret you reference.
- Without `signingSecretRef`, a secret Hookbase generates is stored in the operator-owned Secret
  `<metadata.name>-signing-secret` under key `signingSecret`. Providers with no secret (wise,
  wise-sandbox, aws-sns) or whose secret arrives after registration (asana, notion) store nothing at create
  (`status.verifiesWithoutSecret` / `status.awaitingSigningSecret` report those states); once an
  asana/notion secret is set it is copied into the operator-owned Secret on a later reconcile.
- WhatsApp: `spec.verifyTokenRef` (default key `verifyToken`) supplies the Meta verify token.
  Without it, the generated token is stored in `<metadata.name>-signing-secret` under key
  `verifyToken`.
- `verifySignature` is a deprecated alias for `rejectInvalidSignatures`.

Other fields:

- `spec.catalogProvider` names the provider-catalog entry the source is made from (e.g. `stripe`),
  so Hookbase applies that vendor's published sender IPs. It is sent on create only and cannot be
  added, changed or removed afterwards.
- Removing `ipAllowlist`, `ipDenylist` or `allowedMethods` from the manifest clears them in
  Hookbase.

While the source is connected to its provider (see `WebhookSourceConnection` below), Hookbase holds
its signing secret, provider and duplicate detection, and refuses changes to them. The operator
then leaves `signingSecretRef`, `rejectInvalidSignatures` / `verifySignature`, `dedupWindowHours`,
a `dedupStrategy` other than `auto`, and a `provider` other than the source's out of its updates;
everything else is still applied. The `Connected` condition names the spec fields that are not
applied, and `status.connection` shows the connection's provider, status and environment. The
operator-owned `<metadata.name>-signing-secret` is not filled in or updated while connected.
Disconnecting leaves the connected settings in place; the next reconcile applies the spec again,
`signingSecretRef` included.

### WebhookSourceConnection

Connects a WebhookSource to Stripe, GitHub or Paddle. Hookbase registers a webhook at the source's
ingest URL with the API key you give it, takes the webhook's signing secret, and (on Pro and
Business plans) recovers events the provider failed to deliver. The source's `provider` must be the
connection's provider.

```yaml
apiVersion: hookbase.io/v1alpha1
kind: WebhookSourceConnection
metadata:
  name: stripe-payments
spec:
  sourceRef: stripe-payments        # a WebhookSource with provider: stripe
  provider: stripe                  # stripe, github or paddle
  credentialSecretRef:
    name: stripe-connection-key     # default key: credential
  events:                           # omit for every event
    - checkout.session.completed
    - invoice.paid
  reconcileEnabled: true            # recovery of missed events; unset keeps the current setting
```

```bash
kubectl create secret generic stripe-connection-key --from-literal=credential=rk_live_...
kubectl get webhooksourceconnections   # or: kubectl get wsconn
```

- The key is least-privilege: a Stripe restricted key (`rk_live_` / `rk_test_`) with Webhook
  Endpoints: Write and Events: Read; a GitHub fine-grained token (`github_pat_`) limited to the
  repository or organization, with Webhooks: Read and write; a Paddle API key with
  `notification_setting.write` and `notification.write`.
- The key is read from the Secret on each reconcile and sent to Hookbase only on connect and when the
  Secret changes. The operator never logs it or puts it in an event, condition or status;
  `status.credentialHint` shows its prefix and last 4 characters. To send the same key again (after
  fixing its permissions at the provider, say), change the Secret in any way, such as an annotation.
- GitHub needs `github: {owner: acme, repo: api}` for one repository or `github: {org: acme}` for
  every repository of an organization; other providers take no `github`.
- `sourceRef`, `provider`, `events` and `github` cannot change after creation; delete and recreate the
  connection to change them.
- A source that is already connected (from the dashboard, say) is adopted rather than connected
  again, and deleting the resource then disconnects it.
- The connection is owned by its WebhookSource. Deleting the resource disconnects the source:
  Hookbase deletes the provider webhook and the stored key, and the source keeps its current
  settings, signing secret included. If Hookbase can't delete the provider webhook, a
  `DisconnectIncomplete` warning event says so and the resource is removed anyway.
- Connects and key updates share a limit of 10 an hour per organization. A 429 is retried after its
  `Retry-After`; a key or connect the API refuses (`Ready` reason `ConnectFailed` or
  `CredentialRejected`) is retried after 30 minutes, or at once when the Secret or the resource
  changes. A connect whose outcome Hookbase couldn't confirm is never resent blind: the operator
  reads the connection back, and connects again only if it is still missing a minute later.
- `status.status` is `pending`, `active`, `error` (the last recovery run failed) or
  `credential_invalid` (the provider refused the key); `Ready` is `True` only when `active`.

### WebhookDestination

```yaml
apiVersion: hookbase.io/v1alpha1
kind: WebhookDestination
metadata:
  name: my-api
spec:
  name: My API
  slug: my-api
  url: https://api.example.com/webhooks
  method: POST
  timeoutMs: 30000
```

`spec.type` is `http` (the default); a queue or event-bus type (`sqs`, `eventbridge`, `servicebus`,
`pubsub`, `oci_queue`); a storage type (`s3`, `r2`, `gcs`, `azure_blob`); or `bridge`. Queue and
storage destinations read their configuration from the Secret named by `spec.configSecretRef`; the
keys for each type are listed on `ConfigSecretRef` in
[`api/v1alpha1/webhookdestination_types.go`](api/v1alpha1/webhookdestination_types.go).

Every http destination signs its deliveries. Hookbase returns the signing secret once, at create;
the operator stores it in the operator-owned Secret `<metadata.name>-signing-secret` under key
`signingSecret`, and `status.hasSigningSecret` is true. Give that Secret to the receiver to verify
deliveries. A destination created before v0.5.0 has its secret copied into the Secret on the next
reconcile. A Secret of that name the destination does not own is never overwritten; the secret is
not stored then. A WebhookSource and a WebhookDestination with the same `metadata.name` in one
namespace would both use that Secret name, so give them different names.

A bridge destination publishes each delivery as an outbound event. Its configuration holds no
secrets and is set inline; it takes no `url`, `headers`, `authType` or `useStaticIp`, and its API
key needs the `events:send` permission:

```yaml
apiVersion: hookbase.io/v1alpha1
kind: WebhookDestination
metadata:
  name: stripe-bridge
spec:
  name: Stripe bridge
  type: bridge
  bridge:
    eventTypeSource: field     # or "fixed", with eventType
    eventTypeField: type
    eventTypePrefix: stripe.
```

### WebhookRoute

```yaml
apiVersion: hookbase.io/v1alpha1
kind: WebhookRoute
metadata:
  name: github-to-api
spec:
  name: GitHub to API
  sourceRef:
    name: github-webhooks
  destinationRef:
    name: my-api
  priority: 1
  isActive: true
```

- `spec.holdOnCircuitOpen` holds deliveries while the route's circuit breaker is open and sends
  them once it recovers; `false` dead-letters them instead. Left unset, the operator doesn't send
  it: the route keeps its current setting, and a new route gets the API's default, `true`.
- Removing every `failoverDestinationRefs` entry clears the route's failover destinations in
  Hookbase.

### WebhookTunnel

```yaml
apiVersion: hookbase.io/v1alpha1
kind: WebhookTunnel
metadata:
  name: dev-tunnel
spec:
  name: Dev Tunnel
  localPort: 8080
  targetService:
    name: my-service
    port: 8080
```

### HookbaseAPIKey

```yaml
apiVersion: hookbase.io/v1alpha1
kind: HookbaseAPIKey
metadata:
  name: team-ci-key
spec:
  name: CI/CD Pipeline
  scopes:
    - sources:read
    - events:read
    - deliveries:read
  secretRef:
    name: hookbase-ci-key
```

## Configuration

Key Helm values:

| Value | Default | Description |
|-------|---------|-------------|
| `hookbase.apiKey` | `""` | API key (use `apiKeySecretRef` for production) |
| `hookbase.apiKeySecretRef.name` | `""` | K8s Secret containing the API key |
| `hookbase.baseURL` | `https://api.hookbase.app` | Hookbase API URL |
| `agent.image` | `ghcr.io/hookbaseapp/hookbase-agent:latest` | Agent sidecar image |
| `controller.reconcileInterval` | `5m` | Drift detection interval |
| `controller.leaderElect` | `false` | Enable for HA deployments |
| `webhook.enabled` | `false` | Enable admission webhooks |
| `metrics.enabled` | `true` | Expose Prometheus metrics |
| `metrics.serviceMonitor.enabled` | `false` | Create ServiceMonitor CR |

See [`chart/values.yaml`](chart/values.yaml) for all options.

## CRDs

| CRD | Description |
|-----|-------------|
| `WebhookSource` | Webhook ingestion endpoint (e.g., GitHub, Stripe) |
| `WebhookSourceConnection` | A source's connection to Stripe, GitHub or Paddle, made with a provider API key |
| `WebhookDestination` | Where webhooks are delivered: an HTTP URL, a queue, object storage, or a bridge to outbound events |
| `WebhookRoute` | Routes events from source to destination |
| `WebhookTunnel` | Tunnel for forwarding to in-cluster services |
| `WebhookFilter` | Filter conditions for routing |
| `WebhookTransform` | Payload transforms (JSONata, JavaScript, TypeScript, Liquid, XSLT, JMESPath, JSON Logic, jq) |
| `WebhookSchema` | JSON Schema validation for events |
| `HookbaseAPIKey` | Managed API keys stored as K8s Secrets |
| `HookbaseConfig` | Organization-level configuration |
| `HookbaseCronJob` | Scheduled webhook deliveries |

## Development

```bash
# Run tests
go test ./... -v

# Build binaries
make build

# Build Docker images
make docker-build
make docker-build-agent

# Render Helm templates
make helm-template

# Lint
make vet
make helm-lint
```

## License

Proprietary - Copyright Hookbase
