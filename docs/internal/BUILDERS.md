# Rules for builders working on Ship in parallel

Several builders edit this repo at the same time. Follow these rules exactly.

1. Repo: /Users/vishi/.synapse/workspaces/ship. Go module `github.com/VishiATChoudhary/ship`, Go 1.26.
   Read ARCHITECTURE.md, pkg/api (public REST types, endpoint list in comments),
   pkg/agentapi (guest agent protocol) and internal/runtime/driver.go (driver interface) first.
2. Only create or edit files inside the directories you own (given in your task). Never edit
   another builder's directories. Contracts (pkg/api, pkg/agentapi, internal/runtime/driver.go)
   are shared: do not change existing fields or signatures. If you truly need an addition, put
   it in a NEW file named after you (for example pkg/api/x_guest.go) and list it in your report.
3. Dependencies: go.mod already has sqlite (modernc.org/sqlite), coder/websocket, cobra,
   x/crypto, mdlayher/vsock, creack/pty, miekg/dns, modelcontextprotocol/go-sdk, yaml.v3, x/term.
   Prefer the standard library. Never run `go mod tidy`. Only `go get pkg@version` when essential.
4. Build and test only your own packages (`go build ./your/dir/...`, `go test ./your/dir/...`),
   never `./...` (other builders' code may be mid-edit). Also check `GOOS=linux go build` for code
   that runs on Linux.
5. Do not commit, push, or touch git state. The lead integrates and commits.
6. Reference material on the product we are matching (boat.dev docs, read-only, do not copy text):
   /tmp/boat-research/docs.boat.dev_llms.txt (index), /tmp/boat-research/docs.boat.dev_llms-full.txt
   (all pages, ~950 KB: grep it, do not read it whole), /tmp/boat-research/openapi/summary.txt
   (compact list of every boat API operation with request/response fields).
7. Never use the em dash character anywhere (code, comments, docs). Use commas, colons, parentheses.
8. Write tests for your logic. Keep code idiomatic, small files, clear names, comments for non-obvious parts.
9. Local machine: macOS arm64 (Apple M5), Docker Desktop (no /dev/kvm). A Lima Ubuntu 24.04 arm64
   VM named `shipdev` has nested KVM: run commands with `limactl shell shipdev -- <cmd>`; the repo is
   mounted at the same path inside it (writable). Only the cloud-hypervisor builder may install
   packages in that VM.
10. Finish with a short report: what you built, what is tested and how, what is missing, and
    any shared-contract additions.
