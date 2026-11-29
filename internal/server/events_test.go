package server_test

import (
	"testing"

	"github.com/invertix-ai/ship/pkg/api"
)

func TestCommandEventsOnStream(t *testing.T) {
	c := setup(t)
	sb := c.create(api.CreateSandboxRequest{})
	c.json("POST", "/sandboxes/"+sb.ID+"/commands", api.CommandRequest{Command: "echo hi"}, 200, nil)
	var evs struct {
		Events []api.Event `json:"events"`
	}
	c.json("GET", "/sandboxes/"+sb.ID+"/events", nil, 200, &evs)
	var started, finished bool
	for _, e := range evs.Events {
		switch e.Type {
		case "command.started":
			started = e.Data["command"] == "echo hi" && e.Data["by"] != ""
		case "command.finished":
			finished = e.Data["command"] == "echo hi" && e.Data["commandId"] != ""
		}
	}
	if !started || !finished {
		t.Fatalf("command events missing: %+v", evs.Events)
	}
}
