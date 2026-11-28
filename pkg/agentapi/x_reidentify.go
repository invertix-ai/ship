package agentapi

// Live fork: a guest restored from another machine's memory still has that machine's
// identity (agent token, hostname, addresses, machine-id, SSH host keys, random state and
// clock). The host gives it its own with:
//
//	POST /v1/reidentify  <- ReidentifyRequest -> ReidentifyResult
//
// authenticated with the token of the machine it was copied from. After a successful call
// only the new token is accepted.

type ReidentifyRequest struct {
	// Token is the new agent token.
	Token     string       `json:"token"`
	SandboxID string       `json:"sandboxId,omitempty"` // written to /etc/ship/sandbox-id
	Hostname  string       `json:"hostname,omitempty"`
	Network   GuestNetwork `json:"network"`
	// NetworkdUnit, when set, replaces the systemd-networkd unit of the guest interface
	// before the network is reconfigured (cloud-hypervisor guests).
	NetworkdUnit string `json:"networkdUnit,omitempty"`
	// UnixNano is the host clock; the guest clock is set to it (it stopped at the capture).
	UnixNano int64 `json:"unixNano"`
	// Entropy is mixed into the kernel random pool, which is then reseeded, so the copies
	// do not produce the same random numbers.
	Entropy []byte `json:"entropy"`
	// NewHostKeys regenerates the SSH host keys.
	NewHostKeys bool `json:"newHostKeys,omitempty"`
}

type ReidentifyResult struct {
	OK bool `json:"ok"`
	// Errors lists steps that failed ("step: error"); the token is switched regardless.
	Errors []string `json:"errors,omitempty"`
	// Timings lists how long each step took ("step=12ms"), for the host's logs.
	Timings []string `json:"timings,omitempty"`
}
