package apiclient

import (
	"time"
)

// CreateSessionRequest describes a new agent session.
// It mirrors the JSON of session.CreateRequest.
type CreateSessionRequest struct {
	// RepoPath is any path inside the project's git checkout.
	RepoPath string `json:"repo_path"`
	// Name names the session, its branch (icaro/<name>) and worktree.
	Name    string `json:"name,omitempty"`
	Profile string `json:"profile,omitempty"`
	// Base is the commit-ish a new branch starts from (default HEAD).
	Base string `json:"base,omitempty"`
}

// SessionExec tells a CLI how to exec into a session.
// It mirrors the JSON of session.ExecInfo.
type SessionExec struct {
	SessionID   string   `json:"session_id"`
	ContainerID string   `json:"container_id"`
	User        string   `json:"user"`
	Workdir     string   `json:"workdir"`
	Agent       string   `json:"agent"`
	AgentCmd    []string `json:"agent_cmd,omitempty"`
}

// PushRequest asks the daemon to push a session's branch from the host,
// so agent containers never hold git credentials.
// It mirrors the JSON of session.PushRequest.
type PushRequest struct {
	// Remote is the name of a remote configured in the repository
	// (default origin); URLs and paths are refused.
	Remote string `json:"remote,omitempty"`
	// ForceWithLease overwrites the remote branch only while it still
	// points where the repository's remote-tracking ref says it does. A
	// plain force push is never done.
	ForceWithLease bool `json:"force_with_lease,omitempty"`
}

// PushResult reports a push.
// It mirrors the JSON of session.PushResult.
type PushResult struct {
	SessionID string `json:"session_id"`
	Remote    string `json:"remote"`
	Branch    string `json:"branch"`
	Commit    string `json:"commit"`
	Forced    bool   `json:"forced"`
	Output    string `json:"output,omitempty"`
}

// Session is the persisted parent row (ADR 0006).
// It mirrors the JSON of session.Session.
type Session struct {
	ID                string     `json:"id"`
	Kind              string     `json:"kind"`
	ProjectID         string     `json:"project_id"`
	Profile           string     `json:"profile"`
	Branch            string     `json:"branch,omitempty"`
	WorktreePath      string     `json:"worktree_path"`
	ContainerID       string     `json:"container_id,omitempty"`
	PreviewInstanceID string     `json:"preview_instance_id,omitempty"`
	RunID             string     `json:"run_id,omitempty"`
	BotID             string     `json:"bot_id,omitempty"`
	Status            string     `json:"status"`
	Error             string     `json:"error,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	LastHeartbeat     *time.Time `json:"last_heartbeat,omitempty"`
}

// Attachment confines a container to a profile's egress allowlist: the
// container joins Network (an internal network with no route out) and
// reaches the allowlisted hosts only through the proxy named in Env.
// It mirrors the JSON of container.Attachment.
type Attachment struct {
	Network string
	Env     []string
	// Inject is the base URL of the proxy's credential injection relay
	// (http://icaro-egress:3129), set only when the profile injects
	// credentials (ADR 0028).
	Inject string `json:"Inject,omitempty"`
	// Hosts maps the proxy's name to its address on Network (host:ip, for
	// /etc/hosts). Docker's DNS answers through iptables rules in the
	// container's network namespace, which gVisor's network stack does not
	// go through, so containers on a runtime other than Docker's default
	// find the proxy here (ADR 0029).
	Hosts []string `json:"Hosts,omitempty"`
}
