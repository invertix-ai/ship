# Multi-node: one control plane, many sandbox hosts

One Ship server holds about 8 to 10 fast sandboxes (a Hetzner EX44). To grow past that,
add hosts as **nodes**. One `shipd` stays the control plane (API, dashboard, auth, billing,
scheduler, edge proxy); every other host runs `shipd node`, which drives its own
Cloud Hypervisor VMs and serves them to the control plane over HTTPS.

```
clients --HTTPS--> Caddy --> shipd (control plane)  --HTTPS, pinned cert-->  shipd node (host 2)
                               |  local VMs (optional)                     \->  shipd node (host 3)
sandboxes on host 2 --ship.internal:8080--> shipd node guest proxy --> control plane API
```

Nothing changes for API clients, SDKs, the CLI or MCP. Each sandbox reports its `node`.

## What runs where

| | Control plane | Node |
| - | - | - |
| Command | `shipd serve` | `shipd node` |
| Database, API keys, master key | yes | no (a node holds no user data besides disks) |
| VMs, disks, snapshots, network policy | optional (`driver: none` turns it off) | yes |
| Public URLs, desktop, SSH tunnel, exec, files | served here, tunnelled to the node | |
| Direct SSH and raw ports | | on the node's own public IP |

## Add a node

On the new host (same requirements as a single server: KVM, ZFS, the sandbox image):

1. Install shipd as for a single server, but use `deploy/shipd-node.service` and a config
   like `deploy/shipd-node.yaml.example`. The `driver` and `driverOptions` blocks are the
   same as on a single server. Set `driverOptions.publicHost` to the node's public IP so
   direct SSH and raw ports point at it.
2. Start it: `systemctl enable --now shipd-node`. On first start it creates
   `/var/lib/ship/node.token` and a self-signed TLS certificate.
3. Print the entry for the control plane:

   ```bash
   shipd node info --config /etc/ship/shipd-node.yaml --host 203.0.113.20
   ```

   ```yaml
   nodes:
     - name: fsn1-node2
       url: https://203.0.113.20:7070
       token: shipnode_...
       fingerprint: sha256:...
   ```

4. Open port 7070 on the node **only to the control plane's IP** (see Firewall below).
5. Add the entry to `nodes:` in the control plane's `/etc/ship/shipd.yaml` (or keep the
   token in a file and use `tokenFile:`), then `shipd doctor` and `systemctl restart shipd`.
   Running sandboxes keep running across the restart.

`shipd doctor` on the control plane checks every node: reachable, token accepted,
certificate fingerprint matches, free capacity.

## Placement

```yaml
placement: pack   # or spread (default)
```

* `spread` puts a new sandbox on the node with the most free memory. Neighbours are
  quieter, so it is the better choice while you have spare hosts.
* `pack` puts it on the fullest node that still fits. Lightly used hosts empty out, so
  you can drain them and cancel them. This is what keeps the cost per sandbox-hour down
  as you grow (see [pricing.md](pricing.md)).

Ties (and drivers without a memory limit) break on the number of machines.

A sandbox stays on the node that holds its disk: resume, recover, forks and starts from
a saved snapshot all go to that node. If it is full, those calls answer `503
no_ready_machine` like a full single server.

## When a node goes down

* The control plane keeps running. It retries the node every 5 seconds and logs
  `node unreachable` and `node back`.
* New sandboxes go to the other nodes. The scheduler skips a dead node at once, so creates
  never wait on it.
* Its sandboxes turn `degraded` (the guest agent does not answer) and recover by themselves
  when the node returns. They are not marked as errors, because the machines are probably
  still running.
* A node that is down when the control plane starts does not stop it from starting.

## On-demand nodes: pay only while sandboxes run

A node can be powered off while it has nothing to do. The control plane powers it on when
a sandbox needs it and off again after `idleAfter` without machines:

```yaml
nodes:
  - name: use1-node1
    url: https://172.31.20.15:7070     # EC2: the private IP, which survives stop and start
    tokenFile: /etc/ship/use1-node1.token
    fingerprint: sha256:...
    onDemand:
      provider: ec2                    # or command (powerOn / powerOff run with sh -c)
      instanceId: i-0123456789abcdef0
      region: us-east-1
      idleAfter: 15m                   # default 15m
      startTimeout: 5m                 # default 5m
```

* **Create** with no room on an awake node: the control plane powers a sleeping node on,
  waits until its shipd answers (60 to 90 seconds on EC2), then boots the sandbox there. The
  sandbox stays `starting` meanwhile; `failFast` counts a sleeping node as capacity.
* **Resume**, forks and starts from a saved snapshot wake the node that holds the disk.
  Deleting a sandbox or a snapshot (and retention) wakes it to remove the data.
* **Power off** happens when the node had no machines (warm paused ones count) and no boot
  in flight for `idleAfter`. Stopped sandboxes keep their disks on the node's volumes. A
  stopped sandbox stays paused in memory for `defaults.keepWarm` (10m) first, so a node goes
  off about `keepWarm + idleAfter` after its last sandbox stops.
* The host must start `shipd node` at boot and keep its disks across a power cycle: an EBS
  volume for the ZFS pool on EC2 (`deploy/aws/launch.sh` does both with `install.sh`).
* Credentials for `provider: ec2` come from the usual AWS chain. On an EC2 control plane,
  attach an instance role with [`deploy/aws/node-power-policy.json`](../deploy/aws/node-power-policy.json)
  (start and stop only instances tagged `app=ship`).
* `shipd doctor` reports a sleeping on-demand node as asleep, not as an error.

With one small always-on control plane (`driver: none`) and one on-demand node, the cost
follows use: a team that keeps sandboxes running 4 hours a day pays for about 4 hours of the
big host, plus the control plane.

## Security

* The control plane authenticates with the node token (32 random bytes, compared in
  constant time). Keep it as secret as an admin API key: with it, anyone can start and
  stop machines on the node.
* TLS 1.3 only. The control plane pins the node's certificate by SHA-256 fingerprint,
  so a self-signed certificate is safe and no CA is needed. Without `fingerprint` it
  verifies the certificate against the system roots instead (use a real certificate then).
* Plain `http://` is refused unless the entry sets `insecure: true`. Use that only on a
  private, encrypted network such as WireGuard, because agent tokens are part of every
  machine spec.
* A node never sees user API keys, AI provider keys or the master key. Sandboxes on a node
  get the same sandbox-bound keys and AI proxy tokens as on a single server; the node's guest
  proxy forwards their calls to the control plane.

## Firewall

On a node, in addition to the single-server rules:

| Port | Who | Notes |
| - | - | - |
| 7070/tcp | `shipd node` | control plane only: `ip saddr <control plane IP> tcp dport 7070 accept` |
| 8080/tcp | guest proxy | sandboxes only (their gateway); closed to the outside like on a single server |
| 22000 + i, 40000-49999 | direct SSH, raw ports | as on a single server |

80 and 443 are not needed on a node: public URLs, the desktop and the SSH tunnel are served
by the control plane and tunnelled to the node.

## Limits of this version

* **Disks are node-local.** A stopped sandbox can only resume on its node, and a saved
  snapshot (template) can only start sandboxes on the node where it was saved. Moving
  stopped disks to object storage, so they can resume anywhere, is the next step.
* **Traffic through the control plane.** Public URLs, the desktop stream and the web
  terminal pass through the control plane on their way to the node. Desktop streams take
  1 to 4 GB per hour each, so give the control plane a host with an unmetered 1 Gbit/s
  (or faster) uplink, or plan for a per-node edge.
* **Nodes are listed in the config.** Adding or removing a node is a config change and a
  restart of the control plane (sandboxes keep running). On-demand nodes power existing
  hosts on and off; the control plane does not create new hosts.
* **One control plane.** The database is SQLite on the control plane host. Back it up
  (for example with Litestream) and keep the host's disk on RAID 1.
