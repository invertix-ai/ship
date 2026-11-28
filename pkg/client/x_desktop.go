package client

import (
	"context"
	"net/http"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// DesktopStream starts the desktop and returns the URL of the chosen stream: Selkies
// (H.264, the default when req.Stream is empty) or noVNC ("vnc"). With vnc, the answer
// also carries a websocket URL for your own noVNC client.
func (c *Client) DesktopStream(ctx context.Context, id string, req *api.DesktopStreamRequest, vnc bool) (*api.DesktopStreamResponse, error) {
	if req == nil {
		req = &api.DesktopStreamRequest{}
	}
	var out api.DesktopStreamResponse
	return &out, c.do(ctx, &request{method: http.MethodPost, path: sbPath(id, "desktop"), query: query("vnc", boolq(vnc)), body: req}, &out)
}
