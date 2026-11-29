# Deploying Ship on bare metal

This turns one Ubuntu 24.04 server with `/dev/kvm` into a Ship host that runs every
sandbox as a Cloud Hypervisor VM. It covers Hetzner dedicated servers step by step and
any other provider (OVH, Leaseweb, your own rack) in general.

What you get:

* `shipd` on `0.0.0.0:8080` (systemd unit `shipd.service`, config `/etc/ship/shipd.yaml`)
* Caddy on :80/:443 terminating TLS for `api.<domain>` and `*.<hostDomain>`
* Cloud Hypervisor (pinned, static binary) and EFI firmware in `/opt/ship`
* a ZFS pool for sandbox disks and snapshots (`<pool>/ship/...`)
* nftables: a host baseline (`/etc/nftables.conf`, table `inet ship_host`) plus the runtime
  table `inet ship` that shipd manages
* the base VM image `ubuntu-24.04` imported as `<pool>/ship/images/ubuntu-24.04@base`

## Requirements

* x86_64 (Intel VT-x or AMD-V) or arm64 server with virtualization enabled in the BIOS
* Ubuntu 24.04 (server, minimal is fine)
* a disk or partition for ZFS (NVMe recommended); the OS can live on a small RAID1
* a domain whose DNS you control: `api.<domain>` and `*.<hostDomain>` must point at the
  server (A, and AAAA if you have IPv6)
* for wildcard certificates: an API token of a DNS provider supported by
  [caddy-dns](https://github.com/caddy-dns) (Cloudflare, Hetzner DNS, Route53, ...)

## Hetzner dedicated server

1. **Order** an AX (AMD) or EX (Intel) server. Both have VT-x/AMD-V enabled.
2. **Rescue system**: in Robot, activate the Linux rescue system, reset the server and SSH
   in as root.
3. **installimage**: run `installimage`, choose Ubuntu 24.04. In the editor:
   * keep software RAID for the OS but make it small, and leave the rest of the disks for
     ZFS. With two NVMe disks a good layout is:

     ```
     SWRAID 1
     SWRAIDLEVEL 1
     PART /boot/efi esp 256M
     PART /boot ext4 1G
     PART / ext4 60G
     ```

     installimage puts the remaining space nowhere; afterwards create one partition per
     disk for ZFS (`sgdisk -n 0:0:0 -t 0:bf01 /dev/nvme0n1`, same for `nvme1n1`).
   * set `HOSTNAME`.
   Save, confirm, `reboot`.
4. **IPv6**: Hetzner gives every server a `/64` (Robot, "IPs"). installimage configures
   `<prefix>::2/64` on the uplink with gateway `fe80::1`. Ship gives sandbox *i* the address
   `<prefix>::1000+i` (as `/128`, gateway `fe80::1` on its TAP) and answers neighbor
   discovery for it on the uplink (`proxy_ndp`), so it works whether the `/64` is routed or
   on-link. Pass the prefix as `--ipv6-prefix <prefix>::/64`. Keep `::1` to `::fff` for the
   host.
5. **Firewall in Robot**: either disable the Hetzner stateless firewall or allow TCP 22,
   80, 443, 22000-38383 (sandbox SSH) and 40000-49999 (raw ports), plus ICMP.
6. **Install Ship**:

   ```bash
   git clone https://github.com/invertix-ai/ship && cd ship
   # a mirror of two partitions:
   zpool create -o ashift=12 -o autotrim=on -O compression=lz4 -O atime=off \
     tank mirror /dev/nvme0n1p5 /dev/nvme1n1p5
   export HETZNER_API_TOKEN=...   # Hetzner DNS API token, for the wildcard certificate
   ./deploy/install.sh --domain ship.example.com --email you@example.com \
     --dns-provider hetzner --dns-env HETZNER_API_TOKEN \
     --ipv6-prefix 2a01:4f8:abcd:1234::/64 \
     --shipd-url https://github.com/invertix-ai/ship/releases/latest/download/shipd-linux-amd64.tar.gz \
     --build-image
   ```

   `install.sh` imports an existing pool named `tank`. To let it create one on a single
   device instead, pass `--zfs-device /dev/nvme1n1` (this erases the device).
7. **DNS**: `api.ship.example.com` and `*.sb.ship.example.com` A/AAAA records to the server.
8. **Check**: `systemctl status shipd caddy`, `curl https://api.ship.example.com/api/v1/health`,
   then create a sandbox with the CLI.

Note: if the caddy-dns plugin needs a differently named variable inside the Caddyfile,
edit `/etc/caddy/Caddyfile` (the `dns <provider> {env.VAR}` line) and
`/etc/systemd/system/caddy.service.d/dns.conf`.

## Generic host (OVH, Scaleway, own hardware)

1. Install Ubuntu 24.04 and check `ls /dev/kvm`. If it is missing, enable VT-x/AMD-V (or
   SVM) in the BIOS.
2. Create a ZFS pool yourself or let the script do it:
   * `--zfs-device /dev/sdb` for a whole spare disk, or
   * `--zfs-file 100G` for a sparse file-backed pool (testing only, slower; a unit
     `ship-zpool-import.service` imports it at boot).
3. Run `./deploy/install.sh --domain <domain> ... --build-image`.
4. Without a DNS API, use on-demand TLS: `--tls ondemand`. Caddy then requests a
   certificate for each sandbox hostname on its first request, after asking shipd
   (`/internal/tls-ask`) whether the name is valid. Mind Let's Encrypt rate limits with
   many short-lived sandboxes; DNS-01 with one wildcard is preferred.
5. IPv6 is optional. If the provider routes a `/64` to you, pass `--ipv6-prefix`.
   OVH: the `/64` is on-link, which is what `proxy_ndp` handles.

## Sign-in and who can join

Users sign in with a password, an API key or Google. Google sign-in needs an OAuth client
(Google Cloud console, APIs and services, Credentials, "OAuth client ID", type "Web
application") with the redirect URI `<publicURL>/api/v1/auth/google/callback`:

```yaml
google:
  clientID: "...apps.googleusercontent.com"
  clientSecretFile: /etc/ship/google-client-secret   # or clientSecret, or SHIP_GOOGLE_CLIENT_SECRET
allowedEmailDomains: [example.com]                   # or SHIP_ALLOWED_EMAIL_DOMAINS=example.com
```

With `allowedEmailDomains`, only Google Workspace accounts of those domains get in (the
token's `hd` claim and the email domain must both match), and they get an account on first
sign-in. Without it, any verified Google account may sign in, and new accounts need
`openSignup: true`. Accounts are matched by email among Google accounts only, so a password
account that claims the same email is never taken over. To open a private beta to
everyone, remove `allowedEmailDomains` and set `openSignup: true`.

## Upgrades and restarts

* `systemctl restart shipd` does not stop sandboxes. `shipd.service` uses
  `KillMode=process`, Cloud Hypervisor runs in its own process group, and the driver
  rediscovers running VMs from `/var/lib/ship/vms/<id>/state.json` (it checks
  `/proc/<pid>/cmdline` against the API socket path, so a reused pid is never mistaken
  for a VM).
* Rebuilding the base image: `images/sandbox/vm/build-vm-image.sh --replace`. The old
  image is renamed, so sandboxes cloned from it keep working.
* A host reboot stops all VMs. On the next start shipd forgets them and sandboxes resume
  from their latest snapshot as usual.

## Ports and firewall

| Port | Who | Notes |
| - | - | - |
| 22/tcp | host SSH | |
| 80, 443/tcp, 443/udp | Caddy | ACME, API, sandbox URLs, desktop |
| 8080/tcp | shipd | reachable only from sandboxes (their gateway) and localhost |
| 10053/udp+tcp | DNS proxy | guest port 53 is redirected here; closed to the outside |
| 22000 + i | sandbox *i* SSH | DNAT to guest :22, `inbound: ship-only` limits sources |
| 40000-49999 | raw ports | DNAT to guest ports (`ExposeRawPort`) |
| 7070/tcp | `shipd node` | extra hosts only; open to the control plane's IP only ([multi-node.md](multi-node.md)) |

Do not install Docker on the host: it sets the iptables FORWARD policy to drop and breaks
sandbox NAT. Nested Docker inside sandboxes is fine.

## Config keys used by the cloudhypervisor driver

shipd passes `driverOptions` unchanged to the driver
(`cloudhypervisor.ConfigFromOptions`). All keys are optional. The defaults are in
parentheses.

```yaml
driver: cloudhypervisor
driverOptions:
  binary: /opt/ship/bin/cloud-hypervisor           # Cloud Hypervisor executable
  firmware: /opt/ship/firmware/CLOUDHV.fd          # CLOUDHV_EFI.fd on arm64
  stateDir: /var/lib/ship/vms                      # one directory per sandbox
  storage: zfs                                     # zfs | reflink
  zfsDataset: tank/ship                            # images/, sb/, saved/, browse/, trash/ below it
  reflinkDir: /var/lib/ship/disks                  # for storage: reflink (XFS reflink=1 or Btrfs)
  defaultImage: ubuntu-24.04                       # used when a start names no image
  keepAutoSnapshots: 30                            # auto snapshots kept per sandbox; stop snapshots are always kept
  publicHost: ""                                   # host name/IP in SSH and raw port endpoints (first uplink IPv4)
  nested: auto                                     # auto | on | off (auto: on for x86_64 when kvm nested=1)
  reserveMemoryMB: 2048                            # memory kept for the host
  reserveVCPU: 1                                   # host threads kept for the host
  cpuOvercommit: 2                                 # guest vCPUs per host thread
  memoryOvercommit: 1.0                            # guest MB per host MB
  maxMachines: 0                                   # 0 = limited by the address pool
  disableKSM: false                                # true: no mergeable memory / host KSM
  disableBalloon: false                            # true: no virtio-balloon (free page reporting)
  shutdownTimeoutSeconds: 20                       # ACPI power button grace before kill
  network:
    pool: 10.88.0.0/16                             # one /30 per sandbox: host .1, guest .2
    uplink: ""                                     # interface of the default route
    ipv6Prefix: ""                                 # public /64 for sandboxes (address ::1000+i)
    apiPort: 8080                                  # shipd port reachable by guests in every mode
    dnsPort: 10053                                 # local DNS proxy port
    upstreamDns: []                                # default: /run/systemd/resolve/resolv.conf
    sshPortBase: 22000                             # sandbox i: host port base+i -> guest :22
    rawPortMin: 40000                              # raw port DNAT range
    rawPortMax: 49999
    blocked: [169.254.0.0/16]                      # always unreachable from guests (the pool is added)
    mtu: 1500
```

Values shipd should take from the driver:

* `Driver.GuestNetwork(id)` returns the `agentapi.GuestNetwork` for `/v1/configure`.
  Optional: the guest already applies the same values at boot from the config disk.
* `Driver.HostAddress(id)` returns the sandbox's gateway address, for a `ship.internal`
  entry in `Config.Hosts` (the API port and DNS are always reachable there).
* `Machine.SSHEndpoint` is `<publicHost>:<22000+i>`.

## How a VM is assembled

For a sandbox with id `sb_x` the driver:

1. clones the disk from `tank/ship/images/<image>@base` (or a snapshot, for forks and
   restores) to `tank/ship/sb/sb_x` and grows it to the size's disk;
2. allocates `10.88.x.y/30`, creates TAP `ship<i>`, and adds the sandbox's chains to the
   `inet ship` nftables table;
3. writes `/var/lib/ship/vms/sb_x/config.img`, a 4 MB ext4 disk labelled `SHIPCFG` with
   the agent token, hostname and a systemd-networkd unit. `ship-config.service` in the
   guest copies these into place before networkd and ship-agent start;
4. runs `cloud-hypervisor --api-socket ... --cpus boot=N[,nested=on] --memory size=..M
   --firmware ... --disk path=<zvol>,image_type=raw,direct=on path=config.img,readonly=on
   --net tap=ship<i>,mac=02:53:48:.. --vsock cid=..,socket=vsock.sock --serial file=serial.log
   --console off --rng src=/dev/urandom`.

shipd reaches the agent through `vsock.sock` (`CONNECT 1024`). The serial console is in
`serial.log` in the sandbox's state directory.

## Troubleshooting

* `journalctl -u shipd`, `/var/lib/ship/vms/<id>/ch.log` (hypervisor) and `serial.log` (guest).
* `nft list table inet ship` shows the per-sandbox rules (`sb<i>_out`, `sb<i>_in`, the
  `sb<i>_dns4` sets filled by the DNS proxy).
* `zfs list -t all -r tank/ship` shows disks, snapshots and saved copies.
* No egress from a guest: check `sysctl net.ipv4.ip_forward`, that Docker is not installed,
  and `nft list ruleset | grep masquerade`.
