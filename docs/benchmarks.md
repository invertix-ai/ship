# Benchmarks: Ship vs Boat

Script: [`bench/sandbox_bench.py`](../bench/sandbox_bench.py). It drives any Boat-compatible
API (same paths for Ship and Boat), creates only sandboxes labelled `bench=ship-vs-boat` and
deletes or stops them at the end. Every workload runs 3 times in the same sandbox and the
median is reported; installs start from an empty package cache every time.

## Neutral client in Europe (2026-11-28, headline)

Boat's sandboxes run in OVH data centres in Gravelines and Roubaix (France). For this run Ship
ran on `c8a.metal-24xl` in Frankfurt (AWS eu-central-1, bare metal Zen 5) and the client was a
separate machine in Paris (eu-west-3): 2.4 ms TCP connect to Boat's API, 10 ms to Ship's, so any
latency bias favours Boat. Both providers ran at the same time, 3 creates, every workload 3
times (median), installs from an empty cache. Raw: `bench/results-ship-fra-par.json`,
`bench/results-boat-par.json`, `bench/netrep-par.txt`.

| Metric | Ship | Boat |
|---|---|---|
| Create until ready | **0.31 / 0.31 / 0.32 s** | 0.65 / 0.71 / 0.72 s |
| 3 creates at once, all ready | **0.38 s** | 0.73 s |
| First command after ready | **0.04 s** | 0.10 to 0.12 s |
| API round trip (p50) | **33 ms** | 194 ms |
| Command round trip `true` (p50 / p95) | **36 / 43 ms** | 62 / 85 ms |
| CPU, one thread | **0.82 s** | 1.67 s |
| CPU, 4 processes | **0.87 s** | 1.85 s |
| Disk write, 1 GiB + fdatasync | **1428 MB/s** | 665 MB/s |
| 10,000 small files | **0.22 s** | 0.90 s |
| Download, 100 MB from France (OVH) | **2475 Mbit/s** | 1549 Mbit/s |
| `npm install`, empty cache | **6.06 s** | 9.98 s |
| `uv pip install requests numpy`, empty cache | **0.26 s** | 0.77 s |
| Agent job: clone, install, run express tests | **8.34 s** | 13.96 s |
| Fork a running sandbox | **1.27 s** | not allowed for the key |
| Stop | **0.67 s** | 6.63 s |
| Resume | **0.11 s** | 0.51 s |
| Download, 100 MB from a CDN (PyPI, Fastly), 9 samples | 673 Mbit/s (537 to 1058) | 762 Mbit/s (556 to 1615) |
| `git clone` expressjs/express, 9 samples | 0.503 s (0.46 to 0.57) | 0.494 s (0.47 to 0.71) |

The last two rows are limited by the third-party server, not by either sandbox: the Ship host
itself (no VM) gets the same 0.6 to 1.0 Gbit/s from that Fastly edge, and the spreads of the
two providers overlap completely. In the US run below Ship led both (1447 against 876 Mbit/s,
0.41 against 0.94 s).

## US run (2026-11-28)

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

Boat's CPU results changed with the host a sandbox landed on: one-thread Python took 0.74 to
1.27 s across 9 sandboxes created in a row (median 0.87 s), 1.64 s, 1.26 s and 1.67 s in the
full runs. Ship took 0.82 to 0.86 s every time. Its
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
