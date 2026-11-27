package main

import "testing"

func TestDockerConfigKeys(t *testing.T) {
	for _, k := range []string{"agentHostIP", "agenthostip"} {
		dc, err := dockerConfig(map[string]any{k: "0.0.0.0", "images": map[string]any{"ubuntu-24.04": "ship-sandbox:slim"}})
		if err != nil || dc.AgentHostIP != "0.0.0.0" || dc.Images["ubuntu-24.04"] != "ship-sandbox:slim" {
			t.Fatalf("%s: %+v %v", k, dc, err)
		}
	}
}
