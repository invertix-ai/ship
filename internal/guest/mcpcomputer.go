package guest

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
)

// Inputs of the computer-use MCP tools.
type (
	noArgs struct{}
	point  struct {
		X int `json:"x" jsonschema:"x coordinate in pixels"`
		Y int `json:"y" jsonschema:"y coordinate in pixels"`
	}
	clickArgs struct {
		X      int `json:"x" jsonschema:"x coordinate in pixels"`
		Y      int `json:"y" jsonschema:"y coordinate in pixels"`
		Button int `json:"button,omitempty" jsonschema:"mouse button: 1 left (default), 2 middle, 3 right"`
	}
	dragArgs struct {
		X   int `json:"x" jsonschema:"start x"`
		Y   int `json:"y" jsonschema:"start y"`
		ToX int `json:"toX" jsonschema:"end x"`
		ToY int `json:"toY" jsonschema:"end y"`
	}
	typeArgs struct {
		Text string `json:"text" jsonschema:"text to type"`
	}
	keyArgs struct {
		Keys string `json:"keys" jsonschema:"xdotool key spec, e.g. Return, ctrl+l, ctrl+shift+t; several separated by spaces"`
	}
	scrollArgs struct {
		X      int `json:"x,omitempty" jsonschema:"x to scroll at (optional)"`
		Y      int `json:"y,omitempty" jsonschema:"y to scroll at (optional)"`
		DeltaY int `json:"deltaY" jsonschema:"wheel notches, positive scrolls down, negative up"`
	}
	waitArgs struct {
		Ms int `json:"ms" jsonschema:"milliseconds to wait (max 60000)"`
	}
	cursorOut struct {
		X int `json:"x"`
		Y int `json:"y"`
	}
)

// NewComputerMCPServer builds the stdio MCP server exposing desktop control on DISPLAY :1.
func NewComputerMCPServer(c *Computer) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "ship-computer", Version: Version}, &mcp.ServerOptions{
		Instructions: "Control the sandbox desktop (X display :1). Take a screenshot first to see the screen; coordinates are screenshot pixels.",
	})
	text := func(format string, a ...any) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf(format, a...)}}}
	}
	act := func(ctx context.Context, a agentapi.InputAction, done string) (*mcp.CallToolResult, any, error) {
		if err := c.Do(ctx, []agentapi.InputAction{a}); err != nil {
			return nil, nil, err
		}
		return text("%s", done), nil, nil
	}

	mcp.AddTool(s, &mcp.Tool{Name: "screenshot", Description: "Take a PNG screenshot of the whole desktop."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ noArgs) (*mcp.CallToolResult, any, error) {
			png, err := c.Screenshot(ctx)
			if err != nil {
				return nil, nil, err
			}
			res := &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{Data: png, MIMEType: "image/png"}}}
			if w, h, err := c.Size(ctx); err == nil {
				res.Content = append(res.Content, &mcp.TextContent{Text: fmt.Sprintf("screen %dx%d", w, h)})
			}
			return res, nil, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "click", Description: "Click at x,y."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in clickArgs) (*mcp.CallToolResult, any, error) {
			return act(ctx, agentapi.InputAction{Type: "click", X: in.X, Y: in.Y, Button: in.Button}, fmt.Sprintf("clicked at %d,%d", in.X, in.Y))
		})
	mcp.AddTool(s, &mcp.Tool{Name: "double_click", Description: "Double-click at x,y."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in point) (*mcp.CallToolResult, any, error) {
			return act(ctx, agentapi.InputAction{Type: "double_click", X: in.X, Y: in.Y}, fmt.Sprintf("double-clicked at %d,%d", in.X, in.Y))
		})
	mcp.AddTool(s, &mcp.Tool{Name: "right_click", Description: "Right-click at x,y."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in point) (*mcp.CallToolResult, any, error) {
			return act(ctx, agentapi.InputAction{Type: "right_click", X: in.X, Y: in.Y}, fmt.Sprintf("right-clicked at %d,%d", in.X, in.Y))
		})
	mcp.AddTool(s, &mcp.Tool{Name: "move", Description: "Move the mouse pointer to x,y."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in point) (*mcp.CallToolResult, any, error) {
			return act(ctx, agentapi.InputAction{Type: "move", X: in.X, Y: in.Y}, fmt.Sprintf("moved to %d,%d", in.X, in.Y))
		})
	mcp.AddTool(s, &mcp.Tool{Name: "drag", Description: "Press the left button at x,y, move to toX,toY and release."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in dragArgs) (*mcp.CallToolResult, any, error) {
			return act(ctx, agentapi.InputAction{Type: "drag", X: in.X, Y: in.Y, ToX: in.ToX, ToY: in.ToY}, "dragged")
		})
	mcp.AddTool(s, &mcp.Tool{Name: "type", Description: "Type text with the keyboard."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in typeArgs) (*mcp.CallToolResult, any, error) {
			return act(ctx, agentapi.InputAction{Type: "type", Text: in.Text}, fmt.Sprintf("typed %d characters", len([]rune(in.Text))))
		})
	mcp.AddTool(s, &mcp.Tool{Name: "key", Description: "Press a key or key combination (xdotool syntax: Return, Escape, ctrl+c, alt+Tab)."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in keyArgs) (*mcp.CallToolResult, any, error) {
			return act(ctx, agentapi.InputAction{Type: "key", Text: in.Keys}, "pressed "+in.Keys)
		})
	mcp.AddTool(s, &mcp.Tool{Name: "scroll", Description: "Scroll the mouse wheel, optionally at x,y."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in scrollArgs) (*mcp.CallToolResult, any, error) {
			return act(ctx, agentapi.InputAction{Type: "scroll", X: in.X, Y: in.Y, DeltaY: in.DeltaY}, fmt.Sprintf("scrolled %d", in.DeltaY))
		})
	mcp.AddTool(s, &mcp.Tool{Name: "wait", Description: "Wait for the screen to settle."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in waitArgs) (*mcp.CallToolResult, any, error) {
			return act(ctx, agentapi.InputAction{Type: "wait", Ms: in.Ms}, fmt.Sprintf("waited %d ms", in.Ms))
		})
	mcp.AddTool(s, &mcp.Tool{Name: "cursor_position", Description: "Return the mouse pointer position."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ noArgs) (*mcp.CallToolResult, cursorOut, error) {
			x, y, err := c.CursorPosition(ctx)
			if err != nil {
				return nil, cursorOut{}, err
			}
			return nil, cursorOut{X: x, Y: y}, nil
		})
	return s
}

// RunComputerMCP serves the computer-use tools on stdio until the client disconnects.
func RunComputerMCP(ctx context.Context) error {
	return NewComputerMCPServer(NewComputer()).Run(ctx, &mcp.StdioTransport{})
}
