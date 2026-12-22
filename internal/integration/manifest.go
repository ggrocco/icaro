// Package integration is the manifest hub (ADR 0007): declarative YAML
// manifests in git-backed packs, a webhook router per integration, and an
// in-daemon HTTP action executor for `uses:` steps. Manifests execute no
// code; everything they can do is listed in the permission summary.
package integration

import "encoding/json"

// ManifestVersion is the manifest schema version this binary understands.
const ManifestVersion = 1

// Manifest is one integration.
type Manifest struct {
	Version     int                    `json:"version" yaml:"version"`
	Name        string                 `json:"name" yaml:"name"`
	Description string                 `json:"description,omitempty" yaml:"description,omitempty"`
	Hosts       []string               `json:"hosts,omitempty" yaml:"hosts,omitempty"`
	Config      map[string]ConfigField `json:"config,omitempty" yaml:"config,omitempty"`
	Auth        map[string]AuthRef     `json:"auth,omitempty" yaml:"auth,omitempty"`
	Triggers    *Triggers              `json:"triggers,omitempty" yaml:"triggers,omitempty"`
	Actions     map[string]Action      `json:"actions,omitempty" yaml:"actions,omitempty"`
	// Checks are the reporters that publish workflow runs' status to
	// this integration (ADR 0061).
	Checks map[string]Reporter `json:"checks,omitempty" yaml:"checks,omitempty"`
}

// Reporter maps a run's or a step's state to this integration's actions
// (ADR 0061). The daemon renders Inputs over the check.* root and calls
// Create for the first report and Update, when set, for later ones.
type Reporter struct {
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
	// Default makes this the reporter of a workflow checks block that
	// names none.
	Default bool `json:"default,omitempty" yaml:"default,omitempty"`
	// Target declares what the workflow's checks block gives, as
	// check.target.<field>.
	Target map[string]Input `json:"target" yaml:"target"`
	Create string           `json:"create" yaml:"create"`
	Update string           `json:"update,omitempty" yaml:"update,omitempty"`
	// Find names an action whose output checks lists the provider's
	// checks, each with id and external_id. A check that may already
	// exist on the provider (an earlier create failed, or was sent by a
	// daemon that stopped before it recorded the id) is looked up by its
	// external_id before it is created, and updated if found.
	Find string `json:"find,omitempty" yaml:"find,omitempty"`
	// Inputs are the actions' inputs, as templates over check.*.
	Inputs map[string]any `json:"inputs" yaml:"inputs"`
	// States maps every check state to check.state.
	States map[string]any  `json:"states" yaml:"states"`
	Limits *ReporterLimits `json:"limits,omitempty" yaml:"limits,omitempty"`
	// Ignore is a condition over error.status and error.message: an
	// action error it matches counts as sent.
	Ignore string `json:"ignore,omitempty" yaml:"ignore,omitempty"`
	// Fallback names the reporter a check uses instead when this one's
	// create action has no configured credential: GitHub check runs need
	// the App, so a token reports commit statuses.
	Fallback string `json:"fallback,omitempty" yaml:"fallback,omitempty"`
	// Annotations lets the reporter send file annotations, as
	// check.annotations, PerRequest at a time as repeated updates.
	Annotations *ReporterAnnotations `json:"annotations,omitempty" yaml:"annotations,omitempty"`
	// Link names an output of the create action that is the check's page
	// on the provider; the run's page links to it.
	Link string `json:"link,omitempty" yaml:"link,omitempty"`
}

// ReporterAnnotations bound the annotations a reporter sends: PerRequest
// in one call, and Max for a check in all.
type ReporterAnnotations struct {
	PerRequest int `json:"per_request" yaml:"per_request"`
	Max        int `json:"max" yaml:"max"`
}

// ReporterLimits cut a check's title and summary to a provider's maxima,
// in characters.
type ReporterLimits struct {
	Title   int `json:"title,omitempty" yaml:"title,omitempty"`
	Summary int `json:"summary,omitempty" yaml:"summary,omitempty"`
}

// Check states, the vocabulary a reporter's states map covers.
const (
	CheckQueued    = "queued"
	CheckRunning   = "running"
	CheckWaiting   = "waiting"
	CheckSucceeded = "succeeded"
	CheckFailed    = "failed"
	CheckCancelled = "cancelled"
	CheckSkipped   = "skipped"
)

// CheckStates lists every check state.
var CheckStates = []string{CheckQueued, CheckRunning, CheckWaiting, CheckSucceeded, CheckFailed, CheckCancelled, CheckSkipped}

// CheckFields are the fields of the check.* root a reporter's inputs may
// read; target holds the workflow's target fields.
var CheckFields = []string{"annotations", "details_url", "external_id", "id", "name", "state", "step", "summary", "target", "title"}

// Default reporter limits.
const (
	DefaultTitleLimit   = 1000
	DefaultSummaryLimit = 65535
)

// ConfigField is a setting with a default. Only `base_url` can be
// overridden by the user (config integrations.<name>.base_url).
type ConfigField struct {
	Default     string `json:"default,omitempty" yaml:"default,omitempty"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
}

// Auth kinds.
const (
	AuthBearer = "bearer"
	AuthHeader = "header"
	AuthBasic  = "basic"
	AuthQuery  = "query"
	AuthNone   = "none"
	// AuthGitHubApp authenticates as a GitHub App (ADR 0041): the daemon's
	// provider mints an installation token from the integration's own
	// app_id and app_private_key credentials. It names no credential.
	AuthGitHubApp = "github-app"
)

// App credential names (ADR 0041), under the manifest's own integration.
const (
	CredAppID         = "app_id"
	CredAppPrivateKey = "app_private_key"
)

// AuthRef says how a stored credential is attached to a request. The
// credential is the secret `<integration>.<credential>`; it is attached
// only when the request host is inside the secret's host binding.
type AuthRef struct {
	Kind       string `json:"kind" yaml:"kind"`
	Credential string `json:"credential,omitempty" yaml:"credential,omitempty"`
	// Header names the header for kind=header (e.g. X-Api-Key) and may
	// carry a prefix (e.g. "token ") via Prefix.
	Header string `json:"header,omitempty" yaml:"header,omitempty"`
	Prefix string `json:"prefix,omitempty" yaml:"prefix,omitempty"`
	// Param names the query parameter for kind=query.
	Param string `json:"param,omitempty" yaml:"param,omitempty"`
	// Username is a template for kind=basic (the credential is the password);
	// empty means the credential holds "user:password".
	Username string `json:"username,omitempty" yaml:"username,omitempty"`
}

// Triggers is the inbound side of a manifest.
type Triggers struct {
	Verify     Verify           `json:"verify" yaml:"verify"`
	Timestamp  *Timestamp       `json:"timestamp,omitempty" yaml:"timestamp,omitempty"`
	DeliveryID string           `json:"delivery_id,omitempty" yaml:"delivery_id,omitempty"`
	Challenges []Challenge      `json:"challenges,omitempty" yaml:"challenges,omitempty"`
	Events     map[string]Event `json:"events" yaml:"events"`
}

// Verification kinds.
const (
	VerifyHMACSHA256   = "hmac-sha256"
	VerifyHMACSHA1     = "hmac-sha1"
	VerifySharedSecret = "shared-secret"
	VerifyURLToken     = "url-token"
)

// Verify declares how an inbound request is authenticated.
type Verify struct {
	Kind string `json:"kind" yaml:"kind"`
	// Header carries the signature or shared secret.
	Header string `json:"header,omitempty" yaml:"header,omitempty"`
	// Prefix is stripped from the header value (e.g. "sha256=").
	Prefix string `json:"prefix,omitempty" yaml:"prefix,omitempty"`
	// Encoding of the signature: hex (default) or base64.
	Encoding string `json:"encoding,omitempty" yaml:"encoding,omitempty"`
	// Message is the signed string as a template over headers/raw_body/query
	// (default "${{ raw_body }}").
	Message string `json:"message,omitempty" yaml:"message,omitempty"`
	// Credential names the secret `<integration>.<credential>` (default webhook_secret).
	Credential string `json:"credential,omitempty" yaml:"credential,omitempty"`
}

// Timestamp rejects a request whose timestamp header is further than the
// skew from now. It only protects against replays when verify.message
// signs that header (Slack); a replay with a fresh unsigned header is
// caught by deduplicating the signed material instead.
type Timestamp struct {
	Header string `json:"header" yaml:"header"`
	// Format is unix (seconds, default), unix_ms or rfc3339.
	Format string `json:"format,omitempty" yaml:"format,omitempty"`
	// MaxSkew overrides webhooks.max_skew (Go duration).
	MaxSkew string `json:"max_skew,omitempty" yaml:"max_skew,omitempty"`
}

// Challenge answers a provider handshake (e.g. Slack url_verification)
// after verification, without starting any workflow.
type Challenge struct {
	Match       string `json:"match" yaml:"match"`
	Body        string `json:"body" yaml:"body"`
	ContentType string `json:"content_type,omitempty" yaml:"content_type,omitempty"`
}

// Event is one subscribable trigger event.
type Event struct {
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
	// Match is a condition over headers/body/query selecting this event.
	Match string `json:"match" yaml:"match"`
	// Payload normalizes the raw request into ${{ trigger.* }}.
	Payload map[string]string `json:"payload" yaml:"payload"`
}

// Action is one outbound HTTP call usable as `uses: <integration>.<action>`.
type Action struct {
	Description  string            `json:"description,omitempty" yaml:"description,omitempty"`
	Inputs       map[string]Input  `json:"inputs,omitempty" yaml:"inputs,omitempty"`
	Request      Request           `json:"request" yaml:"request"`
	Outputs      map[string]string `json:"outputs,omitempty" yaml:"outputs,omitempty"`
	ExpectStatus []int             `json:"expect_status,omitempty" yaml:"expect_status,omitempty"`
	// Success is an optional condition over response that must also hold
	// (for APIs that answer 200 with {"ok": false}).
	Success string `json:"success,omitempty" yaml:"success,omitempty"`
	// App says what installation token a github-app auth mints for this
	// action (ADR 0041).
	App *ActionApp `json:"app,omitempty" yaml:"app,omitempty"`
}

// ActionApp is an action's GitHub App token request: one repository and
// the least permissions the call needs.
type ActionApp struct {
	// Repository is a template over input and config giving owner/name.
	Repository string `json:"repository" yaml:"repository"`
	// Permissions maps GitHub permission names to read or write.
	Permissions map[string]string `json:"permissions" yaml:"permissions"`
}

// GitHubPermissions are the GitHub App permission names an action's app
// block may ask for (repository and organization permissions).
var GitHubPermissions = map[string]bool{
	"actions": true, "administration": true, "attestations": true, "checks": true, "codespaces": true,
	"contents": true, "custom_properties": true, "dependabot_secrets": true, "deployments": true,
	"discussions": true, "environments": true, "issues": true, "members": true, "merge_queues": true,
	"metadata": true, "organization_administration": true, "organization_custom_roles": true,
	"organization_hooks": true, "organization_packages": true, "organization_plan": true,
	"organization_projects": true, "organization_secrets": true, "organization_self_hosted_runners": true,
	"organization_user_blocking": true, "packages": true, "pages": true, "pull_requests": true,
	"repository_hooks": true, "repository_projects": true, "secret_scanning_alerts": true, "secrets": true,
	"security_events": true, "single_file": true, "statuses": true, "team_discussions": true,
	"vulnerability_alerts": true, "workflows": true,
}

// AuthList names the auths an action may use, in order of preference: the
// executor uses the first whose credentials are configured (ADR 0041). It
// is written as one name or a list.
type AuthList []string

// UnmarshalJSON accepts a string or a list of strings.
func (l *AuthList) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*l = nil
		if one != "" {
			*l = AuthList{one}
		}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return err
	}
	*l = many
	return nil
}

// MarshalJSON writes one name as a string, several as a list.
func (l AuthList) MarshalJSON() ([]byte, error) {
	if len(l) == 1 {
		return json.Marshal(l[0])
	}
	return json.Marshal([]string(l))
}

// Input is a typed action input.
type Input struct {
	Type        string `json:"type" yaml:"type"`
	Required    bool   `json:"required,omitempty" yaml:"required,omitempty"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
	Default     any    `json:"default,omitempty" yaml:"default,omitempty"`
}

// Request is an HTTP request template over input/config.
type Request struct {
	Method  string            `json:"method" yaml:"method"`
	URL     string            `json:"url" yaml:"url"`
	Headers map[string]string `json:"headers,omitempty" yaml:"headers,omitempty"`
	Query   map[string]string `json:"query,omitempty" yaml:"query,omitempty"`
	Body    *Body             `json:"body,omitempty" yaml:"body,omitempty"`
	Auth    AuthList          `json:"auth,omitempty" yaml:"auth,omitempty"`
}

// Body is exactly one of JSON, Form or Raw.
type Body struct {
	JSON        any               `json:"json,omitempty" yaml:"json,omitempty"`
	Form        map[string]string `json:"form,omitempty" yaml:"form,omitempty"`
	Raw         string            `json:"raw,omitempty" yaml:"raw,omitempty"`
	ContentType string            `json:"content_type,omitempty" yaml:"content_type,omitempty"`
}

// Expression roots per manifest section (ADR 0009).
var (
	RootsTrigger = []string{"headers", "body", "query", "raw_body"}
	RootsRequest = []string{"input", "config"}
	RootsOutput  = []string{"input", "config", "response"}
	// RootsCheck are the names a reporter's inputs may reference, and
	// RootsIgnore the names its ignore condition may.
	RootsCheck  = []string{"check"}
	RootsIgnore = []string{"error"}
)

// reporter returns the named reporter, or with an empty name the default
// one (the only one when there is just one).
func (m *Manifest) reporter(name string) (string, Reporter, bool) {
	if name != "" {
		r, ok := m.Checks[name]
		return name, r, ok
	}
	for _, n := range sortedKeys(m.Checks) {
		if m.Checks[n].Default || len(m.Checks) == 1 {
			return n, m.Checks[n], true
		}
	}
	return "", Reporter{}, false
}
