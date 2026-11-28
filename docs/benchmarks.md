# Benchmarks: Ship vs Boat

Script: [`bench/sandbox_bench.py`](../bench/sandbox_bench.py). It drives any Boat-compatible
API (same paths for Ship and Boat), creates only sandboxes labelled `bench=ship-vs-boat` and
deletes or stops them at the end. Every workload runs 3 times in the same sandbox and the
median is reported; installs start from an empty package cache every time.

## Latest run (2026-11-28)

* Client: one EC2 host in us-west-2 for both providers, both runs at the same time.
* Ship: `c8a.metal-24xl` (AMD EPYC 9R45, Zen 5 at 4.5 GHz, 96 cores, bare metal, so no nested
  virtualization), Cloud Hypervisor v55, warm templates on, `default` type (4 vCPU, 8 GB).
* Boat: boat.dev, `default` type (4 vCPU, 8 GB), with an API key that may create, run commands
  and stop (not fork or delete).
* Raw results: `bench/results-ship-c8a.json`, `bench/results-boat-run4.json`.

| Metric | Ship | Boat | Ship faster by |
|---|---|---|---|
| Create until ready (3 runs) | **0.26 / 0.28 / 0.29 s** | 1.15 / 1.41 / 1.21 s | 4.5x |
| 3 creates at once, all ready | **0.34 s** | 1.33 s | 3.9x |
| First command after ready | **0.01 s** | 0.24 to 0.27 s | 20x |
| API round trip (p50) ¹ | **5 ms** | 359 ms | |
| Command round trip `true` (p50 / p95) ¹ | **8 / 9 ms** | 227 / 253 ms | |
| CPU, one thread (Python loop) | **0.84 s** | 1.26 s | 1.5x |
| CPU, 4 processes | **0.91 s** | 1.43 s | 1.6x |
| Disk write, 1 GiB + fdatasync | **1408 MB/s** | 387 MB/s | 3.6x |
| 10,000 small files | **0.22 s** | 0.63 s | 2.9x |
| Download, 100 MB from a CDN (PyPI, Fastly) | **1447 Mbit/s** | 876 Mbit/s | 1.7x |
| Download, 100 MB from France (OVH) ² | 231 Mbit/s | **879 Mbit/s** | |
| `git clone` expressjs/express | **0.41 s** | 0.94 s | 2.3x |
| `npm install`, empty cache | **5.48 s** | 10.92 s | 2.0x |
| `uv pip install requests numpy`, empty cache | **0.33 s** | 0.59 s | 1.8x |
| Agent job: clone, install, run express tests (all pass) | **7.90 s** | 15.71 s | 2.0x |
| Fork a running sandbox (memory and processes kept) | **1.23 s** | not allowed for the key | |
| Stop | **0.62 s** | 4.85 s | 7.8x |
| Resume (disk kept) | **0.06 s** | 0.86 s | 14x |
| Price per hour, `default` | **$0.030** | $0.036 | |

¹ The client ran in the same AWS region as the Ship host. From a laptop far from the region, the Ship
round trips were about 105 ms (API) and 115 ms (command) in an earlier run.
² Distance, not speed: proof.ovh.net is in France and Boat's hosts are in or near Europe (the
Ship host itself gets about 180 Mbit/s from there). The CDN row is the like-for-like test.

## Boat varies by placement

Boat's CPU results changed with the host a sandbox landed on: one-thread Python took 0.75 to
0.86 s in the first run and in a probe, 1.64 s in the third run and 1.26 s in the fourth. Its
fastest hosts report `AMD EPYC` model 0x44 with 32 MB L3 (Zen 5 desktop class, EPYC 4005 /
Ryzen 9000, up to about 5.7 GHz). On those hosts Boat is about 10% ahead of Ship on
one-thread CPU (0.75 to 0.83 s against 0.84 s); Ship is ahead on every other metric. Matching
that last 10% needs the same desktop-class Zen 5 hosts (EC2 tops out at 4.5 GHz).

## What made Ship fast

* Warm templates: creates are copy-on-write restores of a booted, settled template, not boots
  (10 s on nested EC2, 0.65 to 0.8 s there with templates, 0.25 s on bare metal).
* Fast re-identification: Ed25519/ECDSA host keys first (RSA in the background), networkd
  applied synchronously with kernel state polled directly instead of extra processes.
* Huge-page tmpfs for captures (fewer, cheaper first-touch faults in copies).
* virtio-net checksum and segmentation offloads, multi-queue virtio-blk.
* Guest TCP tuning: BBR, fq, large socket buffers.
* Bare metal: no nested virtualization (about 7% CPU on EC2 `m8i`).

## Earlier runs

* `bench/results-main.json`, `bench/boat2.json`: first run, Ship on nested EC2 `m8i.2xlarge`
  without warm templates (create 10 s), fewer repetitions.
* `bench/results-boat-run3.json`: Boat with the earlier script, whose repeated npm and pip
  installs reused a warm cache (fixed since).
