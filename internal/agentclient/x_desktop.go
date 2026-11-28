package agentclient

import (
	"context"
	"net/http"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
)

// DesktopStartStream starts the desktop and its streams (Selkies and noVNC) and reports
// which stream is served. An older agent answers with plain DesktopInfo; Stream is then
// empty, which callers treat as vnc.
func (c *Client) DesktopStartStream(ctx context.Context, req agentapi.DesktopStartRequest) (*agentapi.DesktopStreamInfo, error) {
	return send[agentapi.DesktopStreamInfo](c, ctx, http.MethodPost, "/v1/desktop/start", req)
}
