# Hosting research: cheapest hardware for KVM microVM sandboxes

Date: 2026-11-27

Scope: rentable hardware for a self-hostable boat.dev clone (Ubuntu microVMs on Cloud Hypervisor/KVM, ZFS on NVMe, nested virt inside sandboxes, public HTTPS URLs, SSH). Prices are excl. VAT. "Verified" means read on the provider's own page on 2026-11-27. "Recent source" means a dated third-party page from 2026. "Unverified" means the figure could not be confirmed this session (page blocked, JS-only, or conflicting sources).

## TL;DR

| Pick | Choice | Price | Cost per 4 vCPU / 8 GB sandbox-hour |
|---|---|---|---|
| Cheapest single node to start | **Hetzner EX44** (i5-13500, 14C/20T, 64 GB, 2x512 GB NVMe) | €59/mo, €0 setup, no minimum term (verified) | ~$0.012 at 100% fill, ~$0.017 at 70% fill (8 sandboxes) |
| Best price/perf for production nodes | **Hetzner AX42** (Ryzen 7 PRO 8700GE, 8C/16T Zen 4, 64 GB DDR5 ECC, 2x DC Gen4 NVMe) | €99/mo + €49 setup (verified) | ~$0.023 at 100%, ~$0.032 at 70% (7 sandboxes) |
| Best for API-driven autoscaling | **phoenixNAP Bare Metal Cloud s1.c1.small / s2.c1.small** (E-2276G or E-2356G, 6C/12T, 64 GB, 1 TB NVMe) | $0.16 to $0.17/h, hourly, API + Terraform (hourly price verified, monthly not shown) | ~$0.032 to $0.034 (5 sandboxes) |

boat.dev reference (from brief, not re-verified): small $0.018/h, medium (4 vCPU / 8 GB) $0.036/h, large $0.072/h, xlarge $0.20/h. A Hetzner EX44 or AX42 node lands 1.1x to 3x below boat.dev's medium price before ops overhead. Hourly bare-metal clouds land near boat.dev's price, so they suit burst capacity, not the base fleet. Cloud VMs with nested virt cost 3.5x to 4x boat.dev and are fallback/dev only.

Notable runner-ups:
- **OVH Rise-S** (Ryzen 7 9700X, 64 GB DDR5, NVMe) at about €64.99/mo + equal setup would be about $0.015/sandbox-h. Price is **unverified** (OVH pages are JS-rendered; sources show $61 to $77). It includes IPv4, a /64 IPv6, and anti-DDoS. Worth checking manually; it may beat AX42 on price/perf.
- **Scaleway Elastic Metal** has hourly billing and an API, starting at €0.077/h or €27.99/mo per Scaleway's own page snippet. A third-party listing shows EM-A610R-NVMe at €39.99/mo. The pricing page returned 403, so this is **unverified**. If it holds, it is a cheaper API-driven alternative to phoenixNAP in the EU.
- **Latitude.sh m4.metal.medium** (16 cores, 128 GB, 2x1.9 TB NVMe, 2x10 Gbps) at $0.62/h is the best-hardware hourly option, about $0.041/sandbox-h (verified).

## Comparison table

KVM column: all bare metal exposes VT-x/AMD-V to you, so KVM and nested KVM (sandbox runs its own VMs) work. Cloud VM rows depend on nested virt.

| Provider / model | Monthly | Setup | CPU (C/T) | RAM | NVMe | Traffic | IPv4 / IPv6 | Locations | API / billing | Min term | KVM | Status |
|---|---|---|---|---|---|---|---|---|---|---|---|---|
| Hetzner EX44 | €59 | €0 | i5-13500, 6P+8E / 20T | 64 GB DDR4 | 2x512 GB | Unlimited, 1 Gbit/s | 1 IPv4 incl. per EX page (extra €1.70/mo); /64 IPv6 | DE, FI | Robot API (order + reset + rescue), monthly prorated | None | Yes | Verified |
| Hetzner AX41 | €59 | €0 | Ryzen 5 3600, 6/12 | 64 GB DDR4 | 2x512 GB | Unlimited | Same as above | DE, FI | Robot API | None | Yes | Verified |
| Hetzner AX42 | €99 | €49 | Ryzen 7 PRO 8700GE, 8/16 | 64 GB DDR5 ECC | 2x1.92 TB DC Gen4 (options to 2x7.68 TB) | Unlimited | Same | DE, FI | Robot API | None | Yes | Verified (one Nov 2026 blog says €97.30) |
| Hetzner AX102 | €259 | €129 | Ryzen 9 7950X3D, 16/32 | up to 128 GB DDR5 ECC | 2x1.92 TB DC | Unlimited | Same | DE, FI | Robot API | None | Yes | Verified |
| Hetzner AX162 | €614 | €304 | EPYC 9454P, 48/96 | up to 512 GB DDR5 ECC reg | DC NVMe (mapping unclear) | Unlimited | Same | DE, FI | Robot API | None | Yes | Verified |
| Hetzner EX63 | from €149 | €74 | Core Ultra 7 265 (8P+12E) | 64 to 192 GB DDR5 ECC | 2x1 TB+ | Unlimited | Same | DE, FI | Robot API | None | Yes | Verified |
| Hetzner Auction, cheapest NVMe (i7-7700) | €77 | €0 | 4/8 | 64 GB | 2x512 GB | Unlimited | IPv4 €1.70/mo | DE, FI only | Robot API | None | Yes | Recent source (16 Nov 2026 snapshot) |
| Hetzner Auction, EPYC 7401P | €254 | €0 | 24/48 | 128 GB ECC | 2x960 GB | Unlimited | IPv4 €1.70/mo | DE, FI | Robot API | None | Yes | Recent source |
| OVH Kimsufi KS-C | $13.30 | $13.30 | E5-1650v2, 6/12 | 32 GB | 1x120 GB SATA SSD (no NVMe) | Unlimited, 500 Mbit/s | IPv4 + IPv6 | EU, CA, US | OVH API | 1 mo | Yes (old Ivy Bridge) | Verified price, "soon available" (no stock) |
| OVH Kimsufi KS-B | $11.10 | $11.10 | E5-1620v2, 4/8 | 32 GB | 1x120 GB SATA | 500 Mbit/s | IPv4 + IPv6 | EU, CA, US | OVH API | 1 mo | Yes | Verified price, no stock |
| OVH So you Start SYS-2 | $33.68 first yr ($42.10 list) | $42.10 | Xeon-D 2141I, 8/16 | not shown | not shown | not shown | IPv4 + /64 | EU, CA | OVH API | 1 mo | Yes | Partly verified, "soon available" |
| OVH Rise-S | ~€64.99 (USD $61 to $77 seen) | ~= 1 month | Ryzen 7 9700X, 8/16 | 64 GB DDR5 | NVMe | Unmetered public (1 Gbit/s class) | IPv4 + /64 IPv6 incl. | EU, CA, US, APAC | OVH API, 1/12/24 mo terms | 1 mo | Yes | Unverified |
| OVH Rise-1 | $64 to $70 | ~= 1 month | Xeon-E 2386G, 6/12 | 32 to 128 GB | NVMe | Unmetered | IPv4 + /64 | Multi | OVH API | 1 mo | Yes | Unverified |
| Scaleway Elastic Metal entry | from €27.99/mo or €0.077/h | Monthly: 1-month commitment fee (refunded after 12 mo); hourly: none | EM-A range (Ryzen/Atom class) | varies | EM-A610R-NVMe has NVMe | 1 Gbit/s | IPv4 + IPv6 | PAR, AMS, WAW | Full API, hourly | None (hourly) | Yes | Unverified (page 403) |
| Scaleway EM-A610R-NVMe | €39.99 | commitment fee | Ryzen PRO 3600 class, 6/12 (assumed) | 32 GB (assumed) | 2x NVMe | 1 Gbit/s | IPv4 + IPv6 | PAR, AMS | API | None | Yes | Unverified (third party) |
| Scaleway Dedibox | not found | | | | | | | PAR, AMS | Monthly only | 1 mo | Yes | Unverified |
| Latitude.sh m4.metal.small | $296 ($0.41/h) | $0 | EPYC 4244P, 6 cores | 48 GB | 2x960 GB | 20 TB out free, inbound unlimited, 2x10 Gbps | IPv4 + IPv6 (block size unverified) | 8 sites (US, BR, EU, APAC) | Full API + Terraform, hourly; monthly 50% and yearly 65% cheaper than hourly | None | Yes | Verified |
| Latitude.sh f4.metal.small | $398 ($0.55/h) | $0 | EPYC 4484PX, 12 cores | 96 GB | 2x960 GB | 20 TB | as above | 7 sites | as above | None | Yes | Verified |
| Latitude.sh m4.metal.medium | $456 ($0.62/h) | $0 | EPYC 9124, 16 cores | 128 GB | 2x480 GB + 2x1.9 TB | 20 TB | as above | 6 sites | as above | None | Yes | Verified |
| phoenixNAP BMC s0.d1.small | ~$50.87/mo, $0.08/h | $0 | E3-1240v3, 4/8 | 16 GB | 2x240 GB SATA SSD | 15 TB free (5 TB SG) | IPv4 + IPv6 | PHX, ASH, CHI, SEA, AMS, SG (list unverified) | Full API + Terraform, hourly, reservations cheaper | None | Yes | Verified hourly |
| phoenixNAP BMC s1.c1.small | n/a, $0.16/h | $0 | E-2276G, 6/12 | 64 GB | 1x1 TB | 15 TB | as above | as above | as above | None | Yes | Verified hourly |
| phoenixNAP BMC s2.c1.small | n/a, $0.17/h | $0 | E-2356G, 6/12 | 64 GB | 1x1 TB | 15 TB | as above | as above | as above | None | Yes | Verified hourly |
| Vultr Bare Metal E-2286G | $185 ($0.275/h); a $120 2x480 GB SSD variant also reported | $0 | 6/12 | 32 GB | 2x960 GB | 5 TB | IPv4 + /64 IPv6 | 30+ regions | Full API, hourly | None | Yes | Unverified (page 403) |
| Cherry Servers | from ~$0.091/h | $0 | plan table did not load | | | | | LT, AMS, CHI, SG, STO, FRA, TYO | API + Terraform, hourly | None | Yes | Unverified |
| Hivelocity instant E-2236 | $97 | $0 | 6/12 | 16 GB | 480 GB SSD | 20 TB @ 1 Gbps | IPv4 | 40+ DCs | API + Terraform | 1 mo | Yes | Verified (too little RAM) |
| Hivelocity E-2388G | $461 | $0 | 8/16 | 128 GB | 7.68 TB NVMe | 20 TB @ 10 Gbps | IPv4 | many | API | 1 mo | Yes | Verified |
| Leaseweb | quote-based; listings ~€90 to €100+ | varies | varies | | | | | EU, US, APAC | API exists; dedicated is monthly | 1 mo+ | Yes | Unverified |
| OneProvider | entry dedicated ~$11 to $12 (Atom, SATA) | varies | | | | | | many | dedicated monthly; hourly only for cloud | 1 mo | Yes | Unverified |
| Contabo dedicated | all out of stock on 2026-11-27 | some | AMD Ryzen to EPYC | | | Unlimited fair use | | 11 locations | Monthly | 1 mo | Yes | Verified out of stock |

### Cloud VM fallbacks (nested virt)

| Provider | Nested virt status (2026) | Example shape | On-demand price | Notes |
|---|---|---|---|---|
| AWS EC2 | GA Feb 2026 on C8i/M8i/R8i, expanded (per current user guide) to C8id/M8id/R8id, -flex variants, X8i, C7i/M7i/R7i, I7i. KVM and Hyper-V as L1. No extra charge. Graviton not supported at launch. | m8i.2xlarge (8 vCPU, 32 GB) | ~$0.42/h (unverified, extrapolated from m7i) | Verified feature, unverified price |
| GCP | Supported on Intel-based VMs for years (N2, C3, etc.) | n2-standard-8 (8 vCPU, 32 GB) | ~$0.39/h us-central1 (unverified) | |
| Azure | Supported on specific sizes (Dv3+/Ev3+ and newer) | D8s_v5 | ~$0.38/h (unverified) | |
| DigitalOcean | Conflicting: a 2024 staff answer says Droplets support nested KVM, older posts say no; not an advertised feature | n/a | n/a | Do not rely on it |
| Hetzner Cloud | Not supported per 2026 third-party comparison | n/a | n/a | Use Hetzner dedicated instead |
| Oracle Ampere A1 free tier | 4 OCPU / 24 GB Arm free. Nested virt on A1 VMs not available (unverified); Cloud Hypervisor does run on aarch64 but needs /dev/kvm | VM.Standard.A1.Flex | $0 | Only useful as control plane or for a non-KVM fallback |

Note on cloud VMs: sandboxes would be L2 guests, so "nested virt inside sandboxes" becomes L3. Treat that as unsupported on all cloud VM options.

## Cost math

Assumptions:
- Sandbox = 4 vCPU / 8 GB (boat.dev medium, $0.036/h).
- CPU overcommit 2x: sellable vCPUs = (host threads - 2 reserved for host, networking, ZFS) x 2.
- RAM overcommit 1.2x: sellable GB = (host RAM - reserve) x 1.2. Reserve = 4 GB on 16 to 48 GB hosts, 8 GB on 64 GB hosts, 12 GB on 128 GB hosts (host OS, Cloud Hypervisor overhead, ZFS ARC capped low). 1.2x RAM overcommit assumes KSM, free page reporting, or balloon reclaim on idle sandboxes.
- Sandboxes per host N = min(floor(sellable vCPU / 4), floor(sellable GB / 8)).
- 730 h/month. EUR to USD at 1.15 (assumption, not checked). Hetzner prices include €1.70/mo IPv4 for safety. Setup fees excluded (AX42 €49 over 12 months adds under 4%).
- Disk is not the bottleneck for these counts with ZFS clones from a base snapshot, except on 120 GB Kimsufi boxes.
- "70% fill" = average sold capacity on a fixed monthly fleet. Hourly providers can run closer to 85 to 90% if autoscaled.

| Node | Threads / RAM | CPU-limited | RAM-limited | N | $/sandbox-h at 100% | at 70% fill | vs boat.dev $0.036 |
|---|---|---|---|---|---|---|---|
| OVH Kimsufi KS-C ($13.30) | 12 / 32 | 5 | 4 | 4 | $0.0046 | $0.0065 | 5.5x cheaper (no NVMe, 120 GB, no stock) |
| Hetzner EX44 (€60.70) | 20 / 64 | 9 | 8 | 8 | $0.0120 | $0.0171 | 2.1x to 3x cheaper |
| OVH Rise-S (~€64.99, unverified) | 16 / 64 | 7 | 8 | 7 | $0.0146 | $0.0209 | 1.7x to 2.5x cheaper |
| Scaleway EM-A610R-NVMe (€39.99, unverified, specs assumed) | 12 / 32 | 5 | 4 | 4 | $0.0158 | $0.0225 | 1.6x to 2.3x cheaper |
| Hetzner AX41 (€60.70) | 12 / 64 | 5 | 8 | 5 | $0.0191 | $0.0273 | 1.3x to 1.9x cheaper |
| Hetzner AX42 (€100.70) | 16 / 64 | 7 | 8 | 7 | $0.0227 | $0.0324 | 1.1x to 1.6x cheaper |
| Hetzner Auction EPYC 7401P (€255.70) | 48 / 128 | 23 | 17 | 17 | $0.0237 | $0.0338 | 1.1x to 1.5x cheaper |
| Hetzner AX102 (€260.70) | 32 / 128 | 15 | 17 | 15 | $0.0274 | $0.0391 | about equal at 70% |
| phoenixNAP s1.c1.small ($0.16/h) | 12 / 64 | 5 | 8 | 5 | $0.032 | n/a (hourly) | 1.1x cheaper |
| phoenixNAP s2.c1.small ($0.17/h) | 12 / 64 | 5 | 8 | 5 | $0.034 | n/a | about equal |
| Hetzner Auction i7-7700 (€78.70) | 8 / 64 | 3 | 8 | 3 | $0.0413 | $0.059 | more expensive |
| Latitude m4.metal.medium ($0.62/h) | 32 / 128 (threads assumed 2x cores) | 15 | 17 | 15 | $0.041 | n/a | 1.15x more expensive |
| Latitude f4.metal.small ($0.55/h) | 24 / 96 | 11 | 13 | 11 | $0.050 | n/a | 1.4x more expensive |
| Vultr E-2286G ($185, unverified) | 12 / 32 | 5 | 4 | 4 | $0.063 | $0.090 | 1.8x more expensive |
| Latitude m4.metal.small ($0.41/h) | 12 / 48 | 5 | 6 | 5 | $0.082 | n/a | 2.3x more expensive |
| GCP n2-standard-8 (~$0.39/h, unverified) | 8 / 32 | 3 | 4 | 3 | ~$0.13 | n/a | 3.6x more expensive |
| AWS m8i.2xlarge (~$0.42/h, unverified) | 8 / 32 | 3 | 4 | 3 | ~$0.14 | n/a | 3.9x more expensive |
| Hivelocity E-2236 ($97) | 12 / 16 | 5 | 1 | 1 | $0.133 | n/a | not viable |

Other boat.dev tiers scale linearly on the same nodes: on an EX44, a small (2 vCPU / 4 GB) costs about $0.006/h vs boat.dev $0.018, large (8 / 16) about $0.024 to $0.034 vs $0.072. The xlarge ($0.20/h at boat.dev) needs a 128 GB host to fit more than one per box; on the EPYC 7401P auction box it costs about $0.09 to $0.14/h.

Takeaway: with 2x CPU overcommit, consumer 64 GB boxes are balanced between CPU and RAM. Bigger boxes become RAM-bound under the 1.2x RAM limit, so 128 GB is the right size for a 32-thread host and the large EPYC boxes need 256 GB+ to pay off.

## Provider notes

- **Hetzner dedicated (AX/EX):** Cheapest verified NVMe boxes with unlimited traffic and no minimum term. Hetzner raised prices three times in 2026 (setup fees in Feb, monthly on 1 Apr, new orders on 15 Jun). Sources disagree on the exact new-order prices; the matrix pages on 2026-11-27 show AX41 €59, AX42 €99 (+€49 setup), EX44 €59. Re-check at order time. The Robot API covers server ordering (including auction), reset, rescue, and IPs, so it can provision, but delivery of new (non-auction) servers can take hours to days. Hetzner dedicated uses MAC filtering on the switch port: run a routed setup (host routes the /64 and any extra IPs to VMs) rather than bridging guest MACs. Expect abuse handling around public sandboxes (outbound scanning, crypto mining) to be your problem; Hetzner sends netscan abuse notices and can lock the server.
- **Hetzner Server Auction:** No setup fee, prices fall over time, DE/FI only. Nov 2026 snapshot: cheapest €77 (i7-7700, 64 GB, 2x512 NVMe), median €105, IPv4 €1.70. It was €57 cheapest on 1 Oct 2026, so prices move a lot. After June 2026 new AX servers are often cheaper than equivalent auction boxes; the auction mostly pays off for high-RAM EPYC/Xeon boxes. Auction stock changes constantly, so verify on hetzner.com/sb.
- **OVHcloud:** Kimsufi (KS-B $11.10, KS-C $13.30) is the cheapest KVM-capable hardware anywhere, but it is SATA, 120 GB, 500 Mbit/s, old Ivy Bridge Xeons, and listed "soon available" (out of stock). Rise-S (Ryzen 7 9700X, 64 GB DDR5) is the interesting one: if €64.99 holds it beats Hetzner AX42 per sandbox, and OVH includes IPv4, a /64 IPv6, and anti-DDoS. OVH says Kimsufi, So you Start, and Rise are not affected by its H2 2026 dedicated price changes. OVH's API can order and reinstall. Setup fees usually equal one month on non-commit terms. Eco pages are JS-rendered, so prices here are unverified.
- **Scaleway:** Elastic Metal is the EU's API-first, hourly bare metal. Monthly billing charges a one-month commitment fee, refunded after 12 months; hourly has no commitment. A promo that waived fees on EM-A610R-NVMe has ended. A June 2026 price increase hit some EM-I/EM-L models. Dedibox is monthly only. Pricing page blocked automated fetch, so verify manually.
- **Latitude.sh:** Modern EPYC 4004/9004 hardware, 2x10 Gbps, 20 TB egress, full API and Terraform, hourly billing, many locations including LATAM. Too expensive per sandbox on hourly, but monthly (50% off hourly per their page) or yearly (65% off) drops m4.metal.medium to about $0.021 or $0.015 per sandbox-hour. Note the monthly prices on the page ($456 for m4.metal.medium) look like hourly x 730, so the discount claim needs checking.
- **phoenixNAP Bare Metal Cloud:** Cheapest hourly bare metal with 64 GB and NVMe ($0.16/h), full API, Terraform, Pulumi, and reservations for discounts. Hardware is older Xeon E-2200/E-2300 (6 cores), so per-core speed is fine but density is low. 15 TB free bandwidth. Good burst tier for autoscaling.
- **Vultr Bare Metal:** Full API and hourly, many regions, but 32 GB RAM on the entry plan makes it RAM-bound and expensive per sandbox. Pricing page blocked; figures unverified.
- **Cherry Servers:** Hourly and API-driven, from ~$0.091/h, EU-heavy. Plan table did not render; unverified.
- **Leaseweb:** Mostly quote-based for dedicated, monthly contracts. Not a fit for a cheap start.
- **Hivelocity:** API and Terraform, no setup fees, but instant inventory is either 16 GB (useless here) or $461 for 128 GB.
- **OneProvider:** Cheap reseller dedicated boxes (Atom, SATA). Hourly only on its cloud line. Not recommended.
- **Contabo dedicated:** All out of stock on 2026-11-27.

## Caveats

- Many prices could not be verified on the provider page (OVH, Scaleway, Vultr, Cherry, Leaseweb, OneProvider were JS-rendered or blocked). Everything marked unverified must be checked before committing.
- Hetzner new-order pricing changed in April and June 2026 and sources disagree; the matrix pages fetched today are the best reference, but VAT, IPv4, and location surcharges are not fully clear.
- Overcommit math assumes bursty agent workloads. CPU-heavy tenants (builds, test suites) make 2x CPU overcommit visible as steal time. Use cgroup CPU weights and per-sandbox quotas.
- 1.2x RAM overcommit requires memory reclaim (balloon device, free page reporting, or KSM). Without it, plan for 1.0x, which cuts EX44 to 7 sandboxes ($0.014/h).
- Nested virt inside sandboxes needs `kvm_intel nested=1` or `kvm_amd nested=1` on the host and Cloud Hypervisor's nested support; it is reliable on bare metal but not on cloud VMs (L3).
- Intel hybrid CPUs (EX44 E-cores) give uneven per-vCPU speed. Pin or group vCPUs if users notice.
- Consumer boards (AX41, EX44, auction i7) lack ECC, which matters for ZFS integrity. AX42/AX102 and EPYC boxes have ECC.
- Public HTTPS URLs and SSH: a single IPv4 per host is enough if a reverse proxy (wildcard DNS + wildcard TLS) fronts sandbox HTTP and an SSH gateway multiplexes by user/host key. Per-sandbox IPv6 from the /64 is free on Hetzner and OVH.
- Exchange rate (€1 = $1.15) and cloud VM prices are assumptions.
- boat.dev prices come from the brief and were not re-verified.

## Sources

- https://www.hetzner.com/dedicated-rootserver/matrix-ax/
- https://www.hetzner.com/dedicated-rootserver/matrix-ex/
- https://docs.hetzner.com/robot/general/server-auction-faqs
- https://ployz.dev/blog/hetzner-server-auction
- https://docs.hetzner.com/general/infrastructure-and-availability/price-adjustment/
- https://www.tomshardware.com/tech-industry/hetzner-to-raise-prices-by-up-to-37-percent-from-april-1
- https://heise.de/-11333037
- https://webhosting.today/hetzner-has-now-raised-prices-three-times-in-2026/
- https://news.ycombinator.com/item?id=47120145
- https://eco.ovhcloud.com/en/kimsufi/
- https://eco.ovhcloud.com/en/
- https://eco.us.ovhcloud.com/rise/
- https://www.ovhcloud.com/en/bare-metal/rise
- https://www.ovhcloud.com/en-ie/bare-metal/rise/rise-le-1/
- https://us.ovhcloud.com/resources/blog/dedicated-servers-price-change-for-the-second-half-of-2026/
- https://valebyte.com/en/providers/ovh/
- https://www.scaleway.com/en/pricing/elastic-metal
- https://www.scaleway.com/en/elastic-metal
- https://www.scaleway.com/elastic-metal-signup
- https://www.scaleway.com/en/blog/a-transparent-update-on-scaleway-pricing/
- https://www.whtop.com/plans/scaleway.com/146079
- https://www.latitude.sh/pricing
- https://phoenixnap.com/bare-metal-cloud/instances
- https://blogs.vultr.com/Introducing-a-New-Vultr-Bare-Metal-Plan-for-185-per-Month
- https://onedollarvps-com.pages.dev/pricing/vultr-pricing
- https://www.cherryservers.com/pricing/dedicated-servers
- https://www.hivelocity.net/dedicated-servers/
- https://getdeploying.com/leaseweb
- https://oneprovider.com/onecloud/pricing
- https://contabo.com/en/dedicated-servers/
- https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/amazon-ec2-nested-virtualization.html
- https://aws.amazon.com/about-aws/whats-new/2026/02/amazon-ec2-nested-virtualization-on-virtual
- https://aws.amazon.com/about-aws/whats-new/2026/06/nested-virtualization-intel-us-gov-cloud/
- https://www.infoq.com/news/2026/03/aws-ec2-nested-virtualization/
- https://www.theregister.com/2026/02/17/nested_virtualization_aws_ec2/
- https://cloud.google.com/compute/docs/instances/nested-virtualization/overview
- https://oneuptime.com/blog/post/2026-02-16-how-to-enable-nested-virtualization-on-an-azure-virtual-machine/view
- https://www.digitalocean.com/community/questions/does-digitalocean-support-nested-kvm-now
- https://www.ssdnodes.com/blog/hetzner-alternatives-2026/
