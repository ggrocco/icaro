// Package apiclient is the Go client for the icaro HTTP API, used by the
// CLI and by the stdio MCP server. Its transport is package rest.
package apiclient

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"icaro/internal/apiclient/rest"
	"icaro/internal/workflow/issue"
)

// Client talks to an icaro server: the rest transport plus typed calls.
type Client struct {
	*rest.Client
}

// New creates a client.
func New(baseURL, token string) *Client { return &Client{rest.New(baseURL, token)} }

// NewWithHTTP creates a client over a custom transport (e.g. the daemon's
// Unix socket).
func NewWithHTTP(baseURL, token string, hc *http.Client) *Client {
	return &Client{rest.NewWithHTTP(baseURL, token, hc)}
}

// Error is an API error response.
type Error = rest.Error

// IsNotFound reports a 404.
func IsNotFound(err error) bool { return rest.IsNotFound(err) }

func (c *Client) do(ctx context.Context, method, path string, contentType string, body io.Reader, out any) error {
	return c.Send(ctx, method, path, contentType, body, out)
}

func (c *Client) doJSON(ctx context.Context, method, path string, in, out any) error {
	return c.Do(ctx, method, path, in, out)
}

// Schema returns the workflow JSON Schema.
func (c *Client) Schema(ctx context.Context) ([]byte, error) {
	var raw []byte
	err := c.do(ctx, http.MethodGet, "/api/v1/schema/workflow", "", nil, &raw)
	return raw, err
}

// ValidateResult is the validate endpoint response.
type ValidateResult struct {
	Valid  bool         `json:"valid"`
	Name   string       `json:"name,omitempty"`
	Issues issue.Issues `json:"issues"`
	// Warnings are valid but worth a second look: untrusted text in an
	// agent prompt (ADR 0037), callers a change would break (ADR 0038).
	Warnings issue.Issues `json:"warnings,omitempty"`
}

// Validate validates YAML without saving.
func (c *Client) Validate(ctx context.Context, yaml string) (*ValidateResult, error) {
	var out ValidateResult
	err := c.do(ctx, http.MethodPost, "/api/v1/workflows/validate", "application/x-yaml", strings.NewReader(yaml), &out)
	return &out, err
}

// ApplyWorkflow creates or updates a workflow.
func (c *Client) ApplyWorkflow(ctx context.Context, yaml string) (*Workflow, error) {
	var out Workflow
	err := c.do(ctx, http.MethodPost, "/api/v1/workflows", "application/x-yaml", strings.NewReader(yaml), &out)
	return &out, err
}

// ListWorkflows lists workflows.
func (c *Client) ListWorkflows(ctx context.Context) ([]*Workflow, error) {
	var out struct {
		Workflows []*Workflow `json:"workflows"`
	}
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/workflows", nil, &out)
	return out.Workflows, err
}

// GetWorkflow fetches a workflow including YAML.
func (c *Client) GetWorkflow(ctx context.Context, name string) (*Workflow, error) {
	var out Workflow
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/workflows/"+url.PathEscape(name), nil, &out)
	return &out, err
}

// DeleteWorkflow deletes a workflow.
func (c *Client) DeleteWorkflow(ctx context.Context, name string) error {
	return c.doJSON(ctx, http.MethodDelete, "/api/v1/workflows/"+url.PathEscape(name), nil, nil)
}

// SetWorkflowEnabled enables or disables a workflow.
func (c *Client) SetWorkflowEnabled(ctx context.Context, name string, enabled bool) (*Workflow, error) {
	action := "disable"
	if enabled {
		action = "enable"
	}
	var out Workflow
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/workflows/"+url.PathEscape(name)+"/"+action, nil, &out)
	return &out, err
}

// ListVersions lists workflow versions.
func (c *Client) ListVersions(ctx context.Context, name string) ([]WorkflowVersion, error) {
	var out struct {
		Versions []WorkflowVersion `json:"versions"`
	}
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/workflows/"+url.PathEscape(name)+"/versions", nil, &out)
	return out.Versions, err
}

// GetVersion fetches one version with YAML.
func (c *Client) GetVersion(ctx context.Context, name string, version int) (*WorkflowVersion, error) {
	var out WorkflowVersion
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/workflows/"+url.PathEscape(name)+"/versions/"+strconv.Itoa(version), nil, &out)
	return &out, err
}

// Run starts a manual run with a trigger payload.
func (c *Client) Run(ctx context.Context, name string, trigger map[string]any) (*Run, error) {
	var out Run
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/workflows/"+url.PathEscape(name)+"/runs", map[string]any{"trigger": trigger}, &out)
	return &out, err
}

// GetRun fetches a run with steps.
func (c *Client) GetRun(ctx context.Context, id string) (*Run, error) {
	var out Run
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/runs/"+url.PathEscape(id), nil, &out)
	return &out, err
}

// ListRuns lists runs.
func (c *Client) ListRuns(ctx context.Context, workflowName, status string, limit int) ([]*Run, error) {
	return c.ListRunsQuery(ctx, RunQuery{Workflow: workflowName, Status: status, Limit: limit})
}

// ListRunsQuery lists runs; Root lists one run tree (ADR 0038).
func (c *Client) ListRunsQuery(ctx context.Context, rq RunQuery) ([]*Run, error) {
	q := url.Values{}
	if rq.Workflow != "" {
		q.Set("workflow", rq.Workflow)
	}
	if rq.Status != "" {
		q.Set("status", rq.Status)
	}
	if rq.Root != "" {
		q.Set("root", rq.Root)
	}
	if rq.Key != "" {
		q.Set("key", rq.Key)
	}
	if rq.Limit > 0 {
		q.Set("limit", strconv.Itoa(rq.Limit))
	}
	var out struct {
		Runs []*Run `json:"runs"`
	}
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/runs?"+q.Encode(), nil, &out)
	return out.Runs, err
}

// Rerun starts a run again on the same workflow version and trigger.
func (c *Client) Rerun(ctx context.Context, id string) (*Run, error) {
	var out Run
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/runs/"+url.PathEscape(id)+"/rerun", nil, &out)
	return &out, err
}

// CancelRun requests cancellation.
func (c *Client) CancelRun(ctx context.Context, id string) (*Run, error) {
	var out Run
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/runs/"+url.PathEscape(id)+"/cancel", nil, &out)
	return &out, err
}

// DecideApproval approves or rejects a run's waiting approval step.
func (c *Client) DecideApproval(ctx context.Context, id, step string, approve bool, comment string) (*Run, error) {
	verb := "reject"
	if approve {
		verb = "approve"
	}
	var out Run
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/runs/"+url.PathEscape(id)+"/steps/"+url.PathEscape(step)+"/"+verb,
		map[string]string{"comment": comment}, &out)
	return &out, err
}

// DeliverAwait resolves a run's waiting await step with an event payload.
func (c *Client) DeliverAwait(ctx context.Context, id, step string, payload map[string]any) (*Run, error) {
	var out Run
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/runs/"+url.PathEscape(id)+"/steps/"+url.PathEscape(step)+"/deliver",
		map[string]any{"payload": payload}, &out)
	return &out, err
}

// StepLogs fetches a step's log: attempt 0 is the latest; tailBytes > 0
// returns only the end.
func (c *Client) StepLogs(ctx context.Context, id, step string, attempt, tailBytes int) ([]byte, error) {
	q := url.Values{}
	if attempt > 0 {
		q.Set("attempt", strconv.Itoa(attempt))
	}
	if tailBytes > 0 {
		q.Set("tail", strconv.Itoa(tailBytes))
	}
	path := fmt.Sprintf("/api/v1/runs/%s/steps/%s/logs?%s", url.PathEscape(id), url.PathEscape(step), q.Encode())
	var raw []byte
	err := c.do(ctx, http.MethodGet, path, "", nil, &raw)
	return raw, err
}

// Event is one Server-Sent Event from a run stream.
type Event struct {
	Name string          // snapshot, step, log, resync, end
	Data json.RawMessage // RunInfo for snapshot/end, events.Event otherwise
}

// Events follows a run's SSE stream, calling fn per event until the run
// ends (event "end"), fn returns false, or ctx ends. withLogs includes log
// lines.
func (c *Client) Events(ctx context.Context, id string, withLogs bool, fn func(Event) bool) error {
	path := "/api/v1/runs/" + url.PathEscape(id) + "/events"
	if withLogs {
		path += "?logs=1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return err
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	req.Header.Set("Accept", "text/event-stream")
	hc := *c.HTTP
	hc.Timeout = 0 // streams outlive request timeouts
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return rest.DecodeError(resp.StatusCode, data)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	var ev Event
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if ev.Name != "" {
				if !fn(ev) || ev.Name == "end" {
					return nil
				}
			}
			ev = Event{}
		case strings.HasPrefix(line, "event: "):
			ev.Name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			ev.Data = json.RawMessage(strings.TrimPrefix(line, "data: "))
		}
	}
	if err := sc.Err(); err != nil && ctx.Err() == nil {
		return err
	}
	return ctx.Err()
}

// WaitRun polls until the run reaches a terminal state or ctx ends.
func (c *Client) WaitRun(ctx context.Context, id string, interval time.Duration) (*Run, error) {
	if interval <= 0 {
		interval = time.Second
	}
	for {
		run, err := c.GetRun(ctx, id)
		if err != nil {
			return nil, err
		}
		if Terminal(run.Status) {
			return run, nil
		}
		select {
		case <-ctx.Done():
			return run, ctx.Err()
		case <-time.After(interval):
		}
	}
}

// Usage returns the usage report for a window ("Nd" or YYYY-MM-DD; empty
// is the server's default), as `icaro usage --json` prints it.
func (c *Client) Usage(ctx context.Context, since string) (*UsageReport, error) {
	var out UsageReport
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/usage?since="+url.QueryEscape(since), nil, &out)
	return &out, err
}

// Me returns who the client's token signs in as.
func (c *Client) Me(ctx context.Context) (*UIPrincipal, error) {
	var out UIPrincipal
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/ui/me", nil, &out)
	return &out, err
}

// UILink mints a one-time sign-in link to the web UI. The daemon serves
// it to the local user only, over its socket.
func (c *Client) UILink(ctx context.Context) (*UILink, error) { return c.UILinkFor(ctx, "") }

// UILinkFor is UILink for a user account (auth.mode accounts, ADR 0062):
// the link carries a 2-minute login code the user completes with their
// authenticator code. An empty user is UILink.
func (c *Client) UILinkFor(ctx context.Context, user string) (*UILink, error) {
	var in any
	if user != "" {
		in = map[string]string{"user": user}
	}
	var out UILink
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/ui/link", in, &out)
	return &out, err
}

// ListHosts lists the local host and every signed-in remote host.
func (c *Client) ListHosts(ctx context.Context) ([]Host, error) {
	var out struct {
		Hosts []Host `json:"hosts"`
	}
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/hosts", nil, &out)
	return out.Hosts, err
}

// LoginHost signs the daemon in to a remote host.
func (c *Client) LoginHost(ctx context.Context, in HostLogin) (*Host, error) {
	var out Host
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/hosts", in, &out)
	return &out, err
}

// LogoutHost signs the daemon out of a remote host.
func (c *Client) LogoutHost(ctx context.Context, alias string) error {
	return c.doJSON(ctx, http.MethodDelete, "/api/v1/hosts/"+url.PathEscape(alias), nil, nil)
}

// HostWorkflows lists the workflows of every host, or of one when alias
// is not empty.
func (c *Client) HostWorkflows(ctx context.Context, alias string) (*HostListing, error) {
	path := "/api/v1/hosts/workflows"
	if alias != "" {
		path += "?host=" + url.QueryEscape(alias)
	}
	var out HostListing
	err := c.doJSON(ctx, http.MethodGet, path, nil, &out)
	return &out, err
}
