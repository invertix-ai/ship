# Pricing and unit economics

These are the defaults that ship with shipd (`internal/config/config.go`). Operators change them in
`shipd.yaml` under `sizes` and `plans`.

## Default plans

| Plan | Price | Included | Past the allowance | Concurrency | Saved snapshots |
|---|---|---|---|---|---|
| `free` | $0 | nothing (pay per hour) | type price | 5 | 10 |
| `pro` | $10/month | 200 hours of `default` | type price | 10 | 50 |
| `unlimited` | operator | everything | none | none | none |

The allowance counts in hours of the `default` type. Other types count by their price
multiplier: one hour of `large` uses two included hours. `GET /api/v1/limits` reports
`includedSeconds`, `usedSeconds`, `pricePerMonth` and `overageDollars` for the current month.

## Default machine types

| Type | vCPU | Memory | Disk | Price per hour |
|---|---|---|---|---|
| small | 2 | 4 GB | 51 GB | $0.015 |
| default | 4 | 8 GB | 51 GB | $0.03 |
| large | 8 | 16 GB | 111 GB | $0.06 |
| xlarge | 16 | 32 GB | 251 GB | $0.12 |

Only running time is billed, per second. Stopped and paused sandboxes cost nothing.

## Host settings that keep sandboxes fast

The Cloud Hypervisor driver defaults are tuned for interactive speed first, density second:

| Setting | Default | Why |
|---|---|---|
| `cpuOvercommit` | 2 | Guest vCPUs per host thread. Above about 2, typing and desktop frames stall when neighbours are busy. |
| `memoryOvercommit` | 1.0 | Never promise more memory than the host has; no swap. |
| KSM (`disableKSM: false`) | on | Guest memory is mergeable and the driver turns on host KSM. Guests booted from one image share identical pages. |
| Balloon (`disableBalloon: false`) | on, size 0, free page reporting | Memory a guest frees goes back to the host. The balloon never inflates on its own, so guests keep their full size. |

## Unit economics (estimates, November 2026)

Assumptions: one `default` sandbox, a typical user active about 4 hours a day (120 hours a month),
hosts about 60% full on average (warm buffer for fast starts, peaks, three regions).

| Item | Per user per month |
|---|---|
| Compute: Hetzner EX44 (EUR 59/month, EU) or OVH Rise (US), about 10 fast sandboxes per host | $1.90 |
| Storage: 20 GB of snapshots plus backup in object storage | $0.40 |
| Control plane, monitoring, logs (at 500+ users) | $0.30 |
| Card fees on $10 | $0.60 |
| Total | about $3.20 |

At $10/month the gross margin is about 65% for a typical user. A heavy user (300 hours) costs
about $6.50 and pays the overage. The fixed floor is about $250 to $300 a month (one host in each of
three regions plus the control plane), so about 50 paying users cover it.

Clouds with nested virtualization (EC2 m8i, for example) cost 5 to 8 times more per sandbox-hour
and charge for egress, which matters for desktop streaming (about 1 to 4 GB per hour at 1080p).
Use them for development and burst capacity, not the base fleet.

With several hosts, `placement: pack` (see [multi-node.md](multi-node.md)) keeps hosts full
and lets lightly used ones drain, which is how the 60% fill above rises towards 75%: at that fill
compute drops from $1.90 to about $1.50 per typical user.

Not measured yet: real density at `cpuOvercommit: 2` with several active desktops, and KSM savings
on a full host. Prices of hosts come from [research/bare-metal.md](research/bare-metal.md).
