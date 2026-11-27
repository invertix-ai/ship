package api

// Additions requested by the CLI / Go client / MCP builder. These are response shapes for
// endpoints that pkg/api documents but has no typed response for, plus one new endpoint.

// ActiveOrgResponse: PATCH /orgs/active {org}. type org.active
type ActiveOrgResponse struct {
	Envelope
	Active OrgRef `json:"active"`
}

// OrgResponse: POST /orgs {name} and PATCH /orgs/{org}. type org.info | org.updated
type OrgResponse struct {
	Envelope
	Success bool `json:"success"`
	Org     Org  `json:"org"`
}

// PromptRunResponse is an alias kept for clarity: GET /sandboxes/{id}/prompts/{promptId}
// answers with PromptResponse (type prompt.info).

// GET /sandboxes/{id}/desktop/screenshot -> image/png (raw bytes). Proxies the guest agent's
// GET /v1/desktop/screenshot. Needs a running desktop (POST /sandboxes/{id}/desktop).
const DesktopScreenshotPath = "/desktop/screenshot"

// Header names used by the Go client.
const (
	// HeaderIdempotencyKey makes POST /sandboxes and POST /sandboxes/{id}/fork safe to retry.
	HeaderIdempotencyKey = "Idempotency-Key"
	// HeaderConfirmDelete must equal the sandbox id on DELETE /sandboxes/{id}.
	HeaderConfirmDelete = "X-Ship-Confirm-Delete"
	// HeaderOrg selects the organization (id or name) a request acts for, like the CLI's
	// --org flag, without changing the sticky active org. "personal" = the caller's own account.
	HeaderOrg = "X-Ship-Org"
)
