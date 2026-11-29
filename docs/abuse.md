# Abuse protection and handling

A sandbox is a root Ubuntu machine with internet access, which is exactly what people who
mine cryptocurrency, send spam or scan networks want. Hosting providers (Hetzner, OVH) lock a
server quickly when abuse reports pile up against its IP. Ship protects your hosts in layers:

| Layer | Applies to | Default |
| - | - | - |
| Blocked outbound ports | every sandbox, every plan | SMTP (25, 465, 587, 2525) and common mining pool ports |
| New-connection rate limit | every sandbox, every plan | 20 new outbound connections per second, burst 400 |
| Restricted egress (allow list) | plans with `egress.mode: restricted` | on for `free` |
| CPU guard | plans with `cpuGuard` | on for `free`: stop at 90% of all vCPUs for 30 minutes |
| Suspension | one account, by an operator | `shipd admin suspend` |
| Terms, acceptable use, abuse contact | everyone | served at `/terms`, `/acceptable-use`, `/abuse` |

## Host network guard (all plans)

Set on the host, outside the guest, so root inside the sandbox cannot turn it off. It lives in
the driver's network options:

```yaml
driverOptions:
  network:
    blockedTcpPorts: [25, 465, 587, 2525, 3333, 4444, 5555, 7777, 14433, 14444, 45560, 45700]  # [] = none
    newConnPerSecond: 20     # -1 = no limit
    newConnBurst: 400
```

Blocked ports get a TCP reset. Connections above the rate are dropped, which turns a port scan
into a crawl while normal work (package installs, git, browsers) stays well under it. Users who
need to send email should use an email API over HTTPS (Postmark, SES, Resend).

## Restricted egress (free plan)

On a plan with `egress.mode: restricted`, sandboxes run in allow-list mode:

* They reach the default allow list: GitHub and GitLab, npm, PyPI, Go, crates.io, RubyGems,
  Maven, Ubuntu and Debian mirrors, Docker Hub, GHCR, Quay, Hugging Face and the main AI APIs
  (`config.DefaultEgressAllow`), plus this Ship service's own hosts.
* Users may add up to `maxUserDomains` (default 20) domains. They may not add IP addresses or
  ranges, and may not switch to open mode: the API answers `403 plan_egress_restricted`.
* Domains are allowed on ports 80 and 443 only (the DNS proxy learns their addresses).
* `deny` mode stays available.

```yaml
plans:
  free:
    egress:
      mode: restricted        # open | restricted
      allow: [github.com, "*.github.com", registry.npmjs.org]   # default: the built-in list
      maxUserDomains: 20
```

Your own team should not have these limits. Put every Google Workspace account of your domain
on an unrestricted plan (applied at account creation and at each sign-in, while the account is on
the default plan; it needs the Workspace `hd` claim, so a consumer account with the same address
does not qualify):

```yaml
emailDomainPlans:
  invertix.ai: unlimited
```

Move a single account with `shipd admin set-plan <login> pro`, or start everyone on another plan
with `defaults.plan`.

## CPU guard (free plan)

Every minute shipd reads the host CPU time of each sandbox (the Cloud Hypervisor process,
measured on the host, so a guest cannot hide it). When a sandbox's average over the window is at
or above the threshold, as a share of all its vCPUs, it is stopped (not deleted). The user sees
a `sandbox.cpu_guard` event and a `sandbox.archived` webhook with `reason: cpu_guard`, and can
resume it; the guard measures again from zero after a resume.

```yaml
plans:
  free:
    cpuGuard:
      threshold: 0.9   # 0 = off
      window: 30m      # at least 5m
```

Builds and tests rarely keep every vCPU busy for 30 minutes; miners do. Users with real sustained
workloads belong on a plan without the guard.

## Handling an abuse report

Providers report the **host's** public IP, a time and a destination. Every sandbox on that host
shares the IP through NAT, so first find the sandbox.

1. **Find the sandbox.** On the node named in the report:

   ```bash
   # every sandbox chain with its sandbox id, and its counters
   nft list chain inet ship forward          # iifname "shipN" jump sbN_out comment "sb_..."
   nft list chain inet ship sb7_out          # counters on the blocked-port and rate-limit rules
   conntrack -L -s 10.88.0.0/16 -d <reported destination>   # who is talking to it right now
   ```

   High counters on the reject or drop rules point at the culprit. The guest address of
   sandbox `sbN` is in `/var/lib/ship/vms/<sandbox id>/state.json` (`lease.guest4`).
2. **Stop it and suspend the account:**

   ```bash
   shipd admin suspend <login or org_id> --reason "abuse report 2026-11-29: SSH brute force"
   ```

   The running shipd stops every sandbox of the account within seconds and refuses new starts
   with `403 account_suspended`. Data stays until retention deletes it, so you can investigate.
3. **Answer the provider.** Say what you found and that the machine is stopped and the account
   suspended. Hetzner wants an answer through Robot within their deadline (usually 24 hours).
4. **Lift it** if the report was wrong: `shipd admin unsuspend <login>`.

## Terms and contact

`/terms`, `/acceptable-use` and `/abuse` are filled from the config. The landing page links
them and says that signing up means agreeing to them. Make sure the abuse address is a mailbox
someone reads, and have the texts reviewed by a lawyer for your jurisdiction before a public launch.

```yaml
legal:
  operator: Example GmbH
  contact: support@example.com
  abuseEmail: abuse@example.com     # default: abuse@<publicURL domain without api.>
  jurisdiction: Germany
  effective: 2026-12-01
```

## Not covered yet

* Payment-based gates (a card on file, credit limits).
* Automatic detection of outbound scans or spam beyond the rate limit and port blocks; the
  counters show them, but nothing suspends an account by itself.
* Content scanning of public sandbox URLs (phishing pages).
