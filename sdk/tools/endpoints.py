"""The Ship REST API endpoint table (paths are relative to /api/v1).

Request and response names refer to Go structs in pkg/api. This table drives the paths
section of api/openapi.yaml. Keep it in sync with internal/server routes.

Flags:
  idem      accepts an Idempotency-Key header (create and fork)
  confirm   needs X-Ship-Confirm-Delete equal to the target id
  ndjson    may answer with application/x-ndjson (stream of CommandStreamEvent lines)
  binary    answers with raw bytes
  accepted  answers 202
  created   answers 201
  public    no auth needed
"""

from __future__ import annotations

from dataclasses import dataclass, field
from typing import List, Optional, Tuple


@dataclass
class Q:
    name: str
    type: str = "string"  # string | integer | boolean
    desc: str = ""
    repeat: bool = False
    location: str = "query"


@dataclass
class EP:
    method: str
    path: str
    op: str
    tag: str
    summary: str
    request: Optional[str] = None
    response: Optional[str] = None
    query: List[Q] = field(default_factory=list)
    flags: Tuple[str, ...] = ()


SB = "/sandboxes/{sandboxId}"
PATH_Q = Q("path", desc="Path inside the sandbox (absolute, or relative to /home/user)")

ENDPOINTS: List[EP] = [
    # meta
    EP("GET", "/health", "getHealth", "meta", "Server health and version", response="Health", flags=("public",)),
    EP("GET", "/caller-address", "getCallerAddress", "meta", "The public IP address the server sees for the caller", response="CallerAddress"),
    # auth
    EP("POST", "/auth/login", "login", "auth", "Log in with a password: sets a session cookie (add ?apiKey=1 to also mint an API key)", request="LoginRequest", response="LoginResponse", query=[Q("apiKey", "boolean")], flags=("public",)),
    EP("POST", "/auth/signup", "signup", "auth", "Create an account (when open signup is on, or with an invite)", request="LoginRequest", response="LoginResponse", query=[Q("apiKey", "boolean")], flags=("public",)),
    EP("POST", "/auth/logout", "logout", "auth", "End the session", response="SimpleResponse"),
    EP("POST", "/agent-auth/start", "startAgentAuth", "auth", "Agent self-signup: get a claim code for a human and a poll token", request="AgentAuthRequest", response="AgentAuthStart", flags=("public", "created")),
    EP("POST", "/agent-auth/poll", "pollAgentAuth", "auth", "Poll until a human claimed the code (202 pending, 200 claimed with secret)", request="AgentAuthRequest", response="AgentAuthPoll", flags=("public",)),
    EP("POST", "/auth/password", "setPassword", "auth", "Set or change the password of the signed-in user", request="PasswordRequest", response="SimpleResponse"),
    EP("POST", "/agent-auth/claim", "claimAgentAuth", "auth", "Approve an agent claim code as the signed-in user", request="AgentAuthRequest", response="SimpleResponse"),
    # account
    EP("GET", "/me", "getMe", "account", "The caller, active org and API key", response="MeResponse"),
    EP("GET", "/limits", "getLimits", "account", "Plan limits, start windows and machine types", response="LimitsResponse"),
    EP("GET", "/usage", "getUsage", "account", "Compute usage over a period", response="UsageResponse", query=[Q("since"), Q("until")]),
    EP("GET", "/account/data-retention", "getDataRetention", "account", "Zero data retention settings", response="DataRetention"),
    EP("PATCH", "/account/data-retention", "updateDataRetention", "account", "Change data retention settings", request="DataRetentionRequest", response="DataRetention"),
    EP("GET", "/deletion-operations/{operationId}", "getDeletionOperation", "account", "Follow a deletion", response="DeletionResponse"),
    EP("POST", "/account/close", "closeAccount", "account", "Close the account", response="SimpleResponse"),
    EP("POST", "/account/reopen", "reopenAccount", "account", "Reopen a closed account", response="SimpleResponse"),
    EP("PUT", "/github", "setGithubToken", "account", "Store a GitHub token for repository access", request="GithubTokenRequest", response="SimpleResponse"),
    # orgs
    EP("GET", "/orgs", "listOrgs", "orgs", "Organizations you belong to", response="OrgList"),
    EP("POST", "/orgs", "createOrg", "orgs", "Create an organization", request="OrgRequest", response="OrgResponse", flags=("created",)),
    EP("PATCH", "/orgs/active", "setActiveOrg", "orgs", "Select the sticky active organization (null = personal)", request="OrgRequest", response="ActiveOrgResponse"),
    EP("PATCH", "/orgs/{org}", "updateOrg", "orgs", "Rename an organization or change its defaults", request="OrgRequest", response="OrgResponse"),
    EP("GET", "/orgs/{org}/members", "listOrgMembers", "orgs", "Members of an organization", response="OrgMembers"),
    EP("POST", "/orgs/{org}/invites", "inviteOrgMember", "orgs", "Create an invite code", request="InviteRequest", response="InviteResponse", flags=("created",)),
    EP("POST", "/orgs/join", "joinOrg", "orgs", "Join an organization with an invite code", request="JoinOrgRequest", response="OrgResponse"),
    EP("PUT", "/orgs/{org}/members/{userId}", "updateOrgMember", "orgs", "Change a member's role or usage cap", request="OrgMemberUpdate", response="SimpleResponse"),
    EP("DELETE", "/orgs/{org}/members/{userId}", "removeOrgMember", "orgs", "Remove a member", response="SimpleResponse"),
    # sandboxes
    EP("GET", "/sandboxes", "listSandboxes", "sandboxes", "List sandboxes (cursor paginated)", response="SandboxListResponse", query=[
        Q("state", desc="Comma-separated states"), Q("name"), Q("namePrefix"), Q("label", desc="key=value, repeatable, all must match", repeat=True),
        Q("limit", "integer"), Q("cursor"), Q("sort"), Q("all", "boolean", "Every sandbox you can see in the org")]),
    EP("POST", "/sandboxes", "createSandbox", "sandboxes", "Create a sandbox (or count copies)", request="CreateSandboxRequest", response="SandboxResponse", flags=("idem", "created")),
    EP("GET", SB, "getSandbox", "sandboxes", "Get a sandbox", response="SandboxResponse"),
    EP("PATCH", SB, "updateSandbox", "sandboxes", "Rename, relabel, change TTL or subdomain", request="UpdateSandboxRequest", response="SandboxResponse"),
    EP("DELETE", SB, "deleteSandbox", "sandboxes", "Delete a sandbox and its data", response="DeletionResponse", flags=("confirm", "accepted")),
    EP("POST", SB + "/stop", "stopSandbox", "sandboxes", "Stop (archive) a sandbox; the disk is kept", request="StopRequest", response="LifecycleResponse"),
    EP("GET", SB + "/stops/{stopId}", "getStop", "sandboxes", "Follow a stop operation", response="StopStatusResponse"),
    EP("POST", SB + "/resume", "resumeSandbox", "sandboxes", "Resume a stopped sandbox", request="ResumeRequest", response="LifecycleResponse", flags=("accepted",)),
    EP("POST", SB + "/fork", "forkSandbox", "sandboxes", "Fork a sandbox from its newest snapshot", request="ForkRequest", response="LifecycleResponse", flags=("idem", "accepted")),
    EP("POST", SB + "/share", "shareSandbox", "sandboxes", "Make the sandbox visible to the org (visibility shared)", response="SandboxResponse"),
    EP("POST", SB + "/unshare", "unshareSandbox", "sandboxes", "Make the sandbox private again", response="SandboxResponse"),
    EP("POST", SB + "/recover", "recoverSandbox", "sandboxes", "Restart a sandbox stuck in error", response="SimpleResponse"),
    EP("GET", SB + "/usage", "getSandboxUsage", "sandboxes", "Compute usage of one sandbox", response="SandboxUsageResponse", query=[Q("since"), Q("until")]),
    # commands
    EP("POST", SB + "/commands", "runCommand", "commands",
       "Run a command with bash -lc. Sync by default; detached=true returns at once; stream=true answers NDJSON",
       request="CommandRequest", response="CommandResult", flags=("ndjson",)),
    EP("GET", SB + "/commands/{processId}", "getCommand", "commands", "Status and output of a detached command", response="CommandStatus",
       query=[Q("tailBytes", "integer"), Q("stdoutOffset", "integer"), Q("stderrOffset", "integer")]),
    EP("DELETE", SB + "/commands/{processId}", "killCommand", "commands", "Kill a detached command", response="CommandStopped"),
    EP("GET", SB + "/commands/{processId}/stream", "attachCommand", "commands", "Attach to a detached command (NDJSON until exit)",
       response="CommandStreamEvent", query=[Q("stdoutOffset", "integer"), Q("stderrOffset", "integer")], flags=("ndjson_only",)),
    EP("POST", SB + "/commands/{processId}/stdin", "writeCommandStdin", "commands", "Write to the stdin of a detached command started with keepStdin",
       request="StdinRequest", response="SimpleResponse"),
    EP("GET", SB + "/command-history", "listCommandHistory", "commands", "Command history (newest first)", response="CommandHistoryResponse",
       query=[Q("mode"), Q("q"), Q("limit", "integer"), Q("cursor")]),
    EP("GET", SB + "/command-history/{commandId}", "getCommandRecord", "commands", "One command history record", response="CommandRecordResponse"),
    EP("GET", SB + "/command-history/{commandId}/logs", "getCommandLogs", "commands", "Stored output of a command", response="CommandLogs",
       query=[Q("stream", desc="stdout | stderr"), Q("offset", "integer"), Q("limit", "integer"), Q("encoding", desc="utf8 | base64")]),
    EP("GET", SB + "/processes", "listProcesses", "commands", "Processes running in the sandbox", response="ProcessList"),
    # files
    EP("GET", SB + "/files", "readFile", "files", "Read a file", response="FileContent", query=[PATH_Q, Q("encoding", desc="utf8 | base64")]),
    EP("PUT", SB + "/files", "writeFile", "files", "Write a file (parents are created)", request="WriteFileRequest", response="FileWritten"),
    EP("DELETE", SB + "/files", "deleteFile", "files", "Delete a file or directory", response="SimpleResponse", query=[PATH_Q, Q("recursive", "boolean")]),
    EP("GET", SB + "/files/list", "listFiles", "files", "List a directory", response="FileList", query=[PATH_Q]),
    EP("GET", SB + "/files/info", "fileInfo", "files", "Stat a path", response="FileInfoResponse", query=[PATH_Q]),
    EP("GET", SB + "/files/search", "searchFiles", "files", "Find files by glob", response="FileSearch", query=[PATH_Q, Q("pattern")]),
    EP("GET", SB + "/files/find", "findInFiles", "files", "Find text in files", response="FileFind", query=[PATH_Q, Q("pattern"), Q("regex", "boolean")]),
    EP("POST", SB + "/files/folder", "createFolder", "files", "Create a directory (with parents)", request="PathRequest", response="FileInfoResponse"),
    EP("POST", SB + "/files/move", "moveFile", "files", "Move or rename", request="MoveRequest", response="MoveResponse"),
    EP("POST", SB + "/files/permissions", "chmodFile", "files", "Change the mode of a path", request="PathRequest", response="FileInfoResponse"),
    EP("POST", SB + "/files/replace", "replaceInFiles", "files", "Replace literal text in files", request="ReplaceRequest", response="ReplaceResponse"),
    EP("POST", SB + "/files/download-url", "fileDownloadUrl", "files", "Signed URL to GET a file", request="SignedURLRequest", response="SignedURL"),
    EP("POST", SB + "/files/upload-url", "fileUploadUrl", "files", "Signed URL to PUT a file", request="SignedURLRequest", response="SignedURL"),
    EP("GET", SB + "/artifacts", "getArtifact", "files", "Raw bytes of a file (a folder comes back as a tar)", query=[PATH_Q], flags=("binary",)),
    EP("PUT", SB + "/artifacts", "putArtifact", "files", "Upload raw bytes to a path (extract=true: the body is a tar unpacked into path)",
       response="SimpleResponse", query=[PATH_Q, Q("extract", "boolean")], flags=("binary_body",)),
    # access
    EP("POST", SB + "/host", "hostPort", "access", "Expose a port on a URL", request="HostRequest", response="HostResponse"),
    EP("GET", SB + "/host", "listHostedPorts", "access", "Exposed ports", response="HostListResponse"),
    EP("DELETE", SB + "/host/{port}", "unhostPort", "access", "Stop exposing a port", response="SimpleResponse"),
    EP("POST", SB + "/desktop", "openDesktop", "access", "Start the desktop and get its URL", request="DesktopStreamRequest", response="DesktopStreamResponse", query=[Q("vnc", "boolean"), Q("stream", "string")]),
    EP("GET", SB + "/desktop/screenshot", "desktopScreenshot", "access", "PNG screenshot of the desktop", flags=("binary",)),
    EP("POST", SB + "/sshkey", "addSshKey", "access", "Authorize an SSH public key", request="SSHKeyRequest", response="SSHKeyResponse"),
    EP("GET", SB + "/network", "getNetwork", "access", "Network policy", response="NetworkResponse"),
    EP("PUT", SB + "/network", "setNetwork", "access", "Change the network policy", request="NetworkPolicyRequest", response="NetworkResponse"),
    # agents
    EP("POST", SB + "/prompt", "prompt", "agents", "Send a prompt to an integrated coding agent", request="PromptRequest", response="PromptResponse", flags=("accepted",)),
    EP("GET", SB + "/prompts/{promptId}", "getPrompt", "agents", "Follow a prompt run", response="PromptResponse"),
    EP("GET", SB + "/events", "listEvents", "agents", "Agent and lifecycle events (follow=1 streams NDJSON and never ends; heartbeat every 15 s)", response="EventList",
       query=[Q("type", desc="Comma list; prefix.* matches a family"), Q("conversation"), Q("prompt"), Q("after", desc="Only events after this event id or seq (pageInfo.nextCursor)"), Q("limit", "integer"),
              Q("follow", "boolean", "Stream new events as NDJSON lines")], flags=("ndjson_events",)),
    EP("GET", SB + "/conversations", "listConversations", "agents", "Agent conversations", response="ConversationList"),
    EP("POST", SB + "/steer", "steer", "agents", "Add a message to the running prompt", request="SteerRequest", response="SteerResponse"),
    EP("POST", SB + "/interrupt", "interrupt", "agents", "Interrupt the running prompt", response="LifecycleResponse", query=[Q("conversation")]),
    EP("GET", "/provider-models", "listModels", "agents", "Integrated agent providers and models", response="ProviderModels"),
    EP("GET", SB + "/ai-usage", "getSandboxAiUsage", "ai", "AI proxy usage of one sandbox", response="SandboxAIUsage", query=[Q("days", "integer")]),
    EP("PUT", SB + "/ai-access", "setSandboxAiAccess", "ai", "Block or allow AI proxy access for a sandbox", request="AIAccessRequest", response="SimpleResponse"),
    # snapshots
    EP("GET", "/snapshots", "listSnapshots", "snapshots", "Snapshots of all sandboxes", response="SnapshotList", query=[Q("limit", "integer"), Q("cursor")]),
    EP("GET", SB + "/snapshots", "listSandboxSnapshots", "snapshots", "Snapshots of a sandbox", response="SnapshotList"),
    EP("DELETE", SB + "/snapshots", "deleteSandboxSnapshots", "snapshots", "Delete every snapshot of a sandbox", response="DeletionResponse", flags=("accepted",)),
    EP("GET", SB + "/snapshots/latest", "latestSnapshot", "snapshots", "Newest snapshot of a sandbox", response="SnapshotResponse"),
    EP("DELETE", "/snapshots/{snapshotId}", "deleteSnapshot", "snapshots", "Delete one snapshot", response="DeletionResponse", flags=("accepted",)),
    EP("GET", "/snapshots/{snapshotId}/tree", "snapshotTree", "snapshots", "File tree of a snapshot", response="SnapshotTree", query=[Q("path"), Q("limit", "integer")]),
    EP("GET", "/snapshots/{snapshotId}/files", "snapshotFile", "snapshots", "Raw bytes of a file in a snapshot (a folder comes back as a tar)", query=[PATH_Q], flags=("binary",)),
    EP("GET", "/snapshots/{snapshotId}/download", "downloadSnapshot", "snapshots", "tar.gz of /home/user (whole=1: the whole filesystem)", query=[Q("whole", "boolean")], flags=("binary",)),
    EP("POST", "/snapshots/{snapshotId}/restore", "restoreSnapshot", "snapshots", "Start a new sandbox from this older snapshot", request="RestoreSnapshotRequest", response="SandboxResponse", flags=("accepted",)),
    EP("GET", "/saved-snapshots", "listSavedSnapshots", "saved-snapshots", "Saved (named) snapshots", response="SavedSnapshotList", query=[Q("name"), Q("namePrefix")]),
    EP("POST", "/saved-snapshots", "createSavedSnapshot", "saved-snapshots", "Save a sandbox as a named snapshot", request="SavedSnapshotRequest", response="SavedSnapshotResponse", flags=("accepted",)),
    EP("GET", "/saved-snapshots/{name}", "getSavedSnapshot", "saved-snapshots", "Get a saved snapshot", response="SavedSnapshotResponse"),
    EP("DELETE", "/saved-snapshots/{name}", "deleteSavedSnapshot", "saved-snapshots", "Delete a saved snapshot", response="SavedSnapshotResponse"),
    EP("GET", "/saved-snapshots/{name}/shares", "listSnapshotShares", "saved-snapshots", "Share codes of a saved snapshot", response="SnapshotShareList"),
    EP("POST", "/saved-snapshots/{name}/shares", "createSnapshotShare", "saved-snapshots", "Create a share code (shown once)", response="SnapshotShareResponse", flags=("created",)),
    EP("DELETE", "/saved-snapshots/{name}/shares/{shareId}", "revokeSnapshotShare", "saved-snapshots", "Revoke a share code", response="SnapshotShareResponse"),
    # environments
    EP("GET", "/environments", "listEnvironments", "environments", "Environments", response="EnvironmentList"),
    EP("POST", "/environments", "createEnvironment", "environments", "Create an environment", request="CreateEnvironmentRequest", response="EnvironmentResponse", flags=("created",)),
    EP("GET", "/environments/{environmentId}", "getEnvironment", "environments", "Get an environment", response="EnvironmentResponse"),
    EP("PUT", "/environments/{environmentId}", "updateEnvironment", "environments", "Update an environment (creates a new version)", request="UpdateEnvironmentRequest", response="EnvironmentResponse"),
    EP("DELETE", "/environments/{environmentId}", "deleteEnvironment", "environments", "Delete an environment", response="EnvironmentResponse"),
    EP("POST", "/environments/{environmentId}/upgrade", "upgradeEnvironment", "environments", "Move sandboxes to the latest version", request="UpgradeRequest", response="UpgradeResponse"),
    EP("PUT", "/environments/{environmentId}/vars/{key}", "setEnvironmentVar", "environments", "Set a variable", request="ValueRequest", response="EnvironmentResponse"),
    EP("DELETE", "/environments/{environmentId}/vars/{key}", "deleteEnvironmentVar", "environments", "Delete a variable", response="EnvironmentResponse"),
    EP("PUT", "/environments/{environmentId}/secret-files", "setSecretFile", "environments", "Add or replace a secret file", request="SecretFile", response="EnvironmentResponse"),
    EP("DELETE", "/environments/{environmentId}/secret-files", "deleteSecretFile", "environments", "Delete a secret file", response="EnvironmentResponse", query=[Q("path")]),
    EP("POST", "/environments/{environmentId}/repos", "addEnvironmentRepo", "environments", "Clone a repository into new sandboxes", request="EnvRepository", response="EnvironmentResponse"),
    EP("DELETE", "/environments/{environmentId}/repos/{repositoryId}", "removeEnvironmentRepo", "environments", "Remove a repository", response="EnvironmentResponse"),
    EP("PATCH", "/environments/{environmentId}", "patchEnvironment", "environments", "Same as PUT", request="UpdateEnvironmentRequest", response="EnvironmentResponse"),
    EP("GET", "/secrets", "getSecrets", "environments", "Variables and secret files of the default environment", response="EnvironmentResponse"),
    EP("POST", "/secrets", "setSecrets", "environments", "Replace variables (envContents) and secret files of the default environment", request="UpdateEnvironmentRequest", response="EnvironmentResponse"),
    EP("POST", "/repos", "addRepo", "environments", "Add a repository to the default environment", request="EnvRepository", response="EnvironmentResponse"),
    EP("GET", "/repos", "listRepos", "environments", "GitHub repositories you can add", response="RepoList", query=[Q("q"), Q("sync", "boolean")]),
    # credentials
    EP("GET", "/credential-profiles", "listCredentialProfiles", "credentials", "Credential profiles", response="CredentialProfileList"),
    EP("POST", "/credential-profiles", "createCredentialProfile", "credentials", "Create a profile", request="CreateProfileRequest", response="CredentialProfileResponse", flags=("created",)),
    EP("PUT", "/credential-profiles/{profile}", "updateCredentialProfile", "credentials", "Rename a profile or make it default", request="UpdateProfileRequest", response="CredentialProfileResponse"),
    EP("DELETE", "/credential-profiles/{profile}", "deleteCredentialProfile", "credentials", "Delete a profile", response="SimpleResponse"),
    EP("PUT", "/credential-profiles/{profile}/keys/{credential}", "setCredentialKey", "credentials", "Set a credential (for example anthropic-api-key)", request="ValueRequest", response="CredentialProfileResponse"),
    EP("DELETE", "/credential-profiles/{profile}/keys/{credential}", "deleteCredentialKey", "credentials", "Remove a credential", response="CredentialProfileResponse"),
    EP("GET", "/credential-profiles/{profile}/accounts/{credential}", "listCredentialAccounts", "credentials", "Accounts of a credential", response="CredentialAccountsResponse"),
    EP("POST", "/credential-profiles/{profile}/accounts/{credential}", "addCredentialAccount", "credentials", "Add an account", request="ValueRequest", response="CredentialAccountsResponse", flags=("created",)),
    EP("PUT", "/credential-profiles/{profile}/accounts/{credential}/{account}/active", "activateCredentialAccount", "credentials", "Make an account active", response="CredentialAccountsResponse"),
    EP("DELETE", "/credential-profiles/{profile}/accounts/{credential}/{account}", "removeCredentialAccount", "credentials", "Remove an account", response="CredentialAccountsResponse"),
    EP("PUT", "/credential-profiles/{profile}/custom-apis/{name}", "setCustomApi", "credentials", "Add an OpenAI-compatible custom API", request="ValueRequest", response="CredentialProfileResponse"),
    EP("DELETE", "/credential-profiles/{profile}/custom-apis/{name}", "deleteCustomApi", "credentials", "Remove a custom API", response="CredentialProfileResponse"),
    # ai
    EP("GET", "/ai-proxy", "getAiProxy", "ai", "AI proxy settings", response="AIProxyInfo"),
    EP("PUT", "/ai-proxy", "setAiProxy", "ai", "Turn the AI proxy on or off", request="AIProxyRequest", response="AIProxyInfo"),
    EP("GET", "/ai-usage", "getAiUsage", "ai", "AI proxy usage of the account", response="AIUsage", query=[Q("days", "integer"), Q("profile")]),
    # api keys
    EP("GET", "/api-keys", "listApiKeys", "api-keys", "API keys and the action catalog", response="APIKeyList"),
    EP("POST", "/api-keys/scoped", "createApiKey", "api-keys", "Create a scoped API key (secret shown once)", request="CreateAPIKeyRequest", response="APIKeyResponse", flags=("created",)),
    EP("DELETE", "/api-keys/{apiKeyId}", "deleteApiKey", "api-keys", "Revoke an API key", response="APIKeyResponse"),
    EP("POST", "/api-keys/{apiKeyId}/rotate", "rotateApiKey", "api-keys", "Rotate an API key", response="APIKeyResponse"),
    EP("GET", "/api-keys/{apiKeyId}/usage", "getApiKeyUsage", "api-keys", "What a key created", response="APIKeyUsage"),
    # webhooks
    EP("GET", "/webhooks", "listWebhooks", "webhooks", "Webhooks", response="WebhookList"),
    EP("POST", "/webhooks", "createWebhook", "webhooks", "Create a webhook (secret shown once)", request="WebhookRequest", response="WebhookResponse", flags=("created",)),
    EP("GET", "/webhooks/{webhookId}", "getWebhook", "webhooks", "Get a webhook", response="WebhookResponse"),
    EP("PATCH", "/webhooks/{webhookId}", "updateWebhook", "webhooks", "Update a webhook", request="WebhookRequest", response="WebhookResponse"),
    EP("DELETE", "/webhooks/{webhookId}", "deleteWebhook", "webhooks", "Delete a webhook", response="SimpleResponse"),
    EP("POST", "/webhooks/{webhookId}/rotate", "rotateWebhook", "webhooks", "Rotate the signing secret", response="WebhookResponse"),
    # telemetry
    EP("GET", "/telemetry", "getTelemetry", "telemetry", "OpenTelemetry export settings", response="TelemetryResponse"),
    EP("PUT", "/telemetry", "setTelemetry", "telemetry", "Export to an OTLP/HTTP endpoint (sends a test export)", request="TelemetryRequest", response="TelemetryResponse"),
    EP("DELETE", "/telemetry", "deleteTelemetry", "telemetry", "Stop exporting", response="TelemetryResponse"),
]

# Request bodies documented in pkg/api comments that have no Go struct (OpenAPI only).
EXTRA_SCHEMAS = {
    "GithubTokenRequest": {"type": "object", "properties": {"token": {"type": "string"}}, "required": ["token"]},
    "JoinOrgRequest": {"type": "object", "properties": {"inviteCode": {"type": "string"}}, "required": ["inviteCode"]},
    "OrgMemberUpdate": {"type": "object", "properties": {"role": {"type": "string"}, "usageCapDollars": {"type": ["number", "null"]}}},
    "PasswordRequest": {"type": "object", "properties": {"password": {"type": "string"}}, "required": ["password"]},
    "RestoreSnapshotRequest": {"type": "object", "properties": {"sandboxId": {"type": "string"}}},
}
