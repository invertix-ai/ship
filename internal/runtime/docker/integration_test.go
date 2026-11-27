package docker

import (
	"os"
	"testing"

	"github.com/VishiATChoudhary/ship/internal/runtime"
	"github.com/VishiATChoudhary/ship/internal/runtime/drivertest"
)

// TestConformance runs the shared driver suite against the local Docker daemon.
//
//	images/sandbox/build.sh --slim --tag ship-sandbox:slim   (add --stub-agent before cmd/ship-agent exists)
//	SHIP_TEST_DOCKER=1 go test ./internal/runtime/docker -run Conformance -v
//
// SHIP_TEST_DOCKER_IMAGE overrides the image (default ship-sandbox:slim).
// SHIP_TEST_DOCKER_FLATTEN=1 also runs the suite with forced snapshot flattening.
func TestConformance(t *testing.T) {
	if os.Getenv("SHIP_TEST_DOCKER") != "1" {
		t.Skip("set SHIP_TEST_DOCKER=1 to run against Docker")
	}
	image := os.Getenv("SHIP_TEST_DOCKER_IMAGE")
	if image == "" {
		image = "ship-sandbox:slim"
	}
	images := map[string]string{"ubuntu-24.04": image}
	t.Run("commit", func(t *testing.T) {
		drivertest.Run(t, func() runtime.Driver { return New(Config{Images: images}) }, drivertest.Options{})
	})
	// FlattenLayers=1 forces every snapshot through docker export | docker import (slow:
	// about 40 s per snapshot with the slim image).
	t.Run("flatten", func(t *testing.T) {
		if os.Getenv("SHIP_TEST_DOCKER_FLATTEN") != "1" {
			t.Skip("set SHIP_TEST_DOCKER_FLATTEN=1")
		}
		drivertest.Run(t, func() runtime.Driver {
			return New(Config{Images: images, FlattenLayers: 1})
		}, drivertest.Options{SkipNetwork: true})
	})
}
