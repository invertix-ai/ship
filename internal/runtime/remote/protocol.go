// Package remote runs a runtime.Driver on another machine.
//
// A node host runs `shipd node`, which serves its local driver (cloudhypervisor or docker)
// over HTTPS with Server. The control plane talks to it with Client, which implements
// runtime.Driver (and the optional LiveForker, Prewarmer, GuestNetworker and HostAddresser
// interfaces), so core schedules sandboxes on remote nodes exactly like on the local one.
//
// Wire protocol (all requests carry "Authorization: Bearer <node token>"):
//
//	GET  /node/v1/info                      node name, driver name, capabilities, capacity
//	POST /node/v1/call/<Method>             JSON callRequest -> JSON callResponse
//	GET  /node/v1/snapshot?ref=&path=       file or tar stream (X-Ship-Tar: 1)
//	GET  /node/v1/dial?sandbox=             HTTP Upgrade to a raw stream to the guest agent
//
// Errors are {"error":{"code","message"}}; the runtime sentinel errors travel as codes so
// errors.Is keeps working on the control plane.
//
// Transport security: the node serves TLS with a self-signed certificate created on first
// start. The control plane pins its SHA-256 fingerprint, so no PKI is needed.
package remote

import (
	"errors"

	"github.com/invertix-ai/ship/internal/runtime"
	"github.com/invertix-ai/ship/pkg/agentapi"
	"github.com/invertix-ai/ship/pkg/api"
)

const (
	pathInfo     = "/node/v1/info"
	pathCall     = "/node/v1/call/"
	pathSnapshot = "/node/v1/snapshot"
	pathDial     = "/node/v1/dial"

	// UpgradeProto is the Upgrade token of the agent tunnel.
	UpgradeProto = "ship-node-agent"

	// ProtocolVersion is bumped on incompatible wire changes.
	ProtocolVersion = 1
)

// Info describes a node.
type Info struct {
	Protocol     int                  `json:"protocol"`
	Name         string               `json:"name"`
	Driver       string               `json:"driver"`
	Version      string               `json:"version"`
	Capabilities runtime.Capabilities `json:"capabilities"`
	Capacity     runtime.Capacity     `json:"capacity"`
	LiveFork     bool                 `json:"liveFork"`
	Prewarm      bool                 `json:"prewarm"`
	CPUTime      bool                 `json:"cpuTime"`
}

// callRequest carries the arguments of every method; each uses a few fields.
type callRequest struct {
	SandboxID string               `json:"sandboxId,omitempty"`
	Spec      *runtime.MachineSpec `json:"spec,omitempty"`
	Kind      string               `json:"kind,omitempty"`
	Ref       string               `json:"ref,omitempty"`
	Name      string               `json:"name,omitempty"`
	Root      string               `json:"root,omitempty"`
	Max       int                  `json:"max,omitempty"`
	Policy    *api.NetworkPolicy   `json:"policy,omitempty"`
	GuestPort int                  `json:"guestPort,omitempty"`
	Proto     string               `json:"proto,omitempty"`
	Image     string               `json:"image,omitempty"`
	Size      *runtime.Size        `json:"size,omitempty"`
	Live      *runtime.LiveImage   `json:"live,omitempty"`
}

type callResponse struct {
	Machine      *runtime.Machine       `json:"machine,omitempty"`
	Snapshot     *runtime.SnapshotRef   `json:"snapshot,omitempty"`
	Snapshots    []runtime.SnapshotRef  `json:"snapshots,omitempty"`
	Tree         []api.TreeEntry        `json:"tree,omitempty"`
	Truncated    bool                   `json:"truncated,omitempty"`
	Status       string                 `json:"status,omitempty"`
	Endpoint     string                 `json:"endpoint,omitempty"`
	Capacity     *runtime.Capacity      `json:"capacity,omitempty"`
	Live         *runtime.LiveImage     `json:"live,omitempty"`
	GuestNetwork *agentapi.GuestNetwork `json:"guestNetwork,omitempty"`
	HostAddress  string                 `json:"hostAddress,omitempty"`
	OK           bool                   `json:"ok,omitempty"`
	CPUNanos     int64                  `json:"cpuNanos,omitempty"`
}

type wireError struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

var codes = []struct {
	code string
	err  error
}{
	{"not_found", runtime.ErrNotFound},
	{"no_capacity", runtime.ErrNoCapacity},
	{"not_running", runtime.ErrNotRunning},
	{"unsupported", runtime.ErrUnsupported},
}

func errorCode(err error) string {
	for _, c := range codes {
		if errors.Is(err, c.err) {
			return c.code
		}
	}
	return "internal"
}

// remoteError keeps the node's message and unwraps to the matching runtime sentinel.
type remoteError struct {
	code, msg string
}

func (e *remoteError) Error() string { return e.msg }

func (e *remoteError) Unwrap() error {
	for _, c := range codes {
		if c.code == e.code {
			return c.err
		}
	}
	return nil
}
