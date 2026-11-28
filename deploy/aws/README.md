# Ship on AWS EC2

Ship's production driver runs every sandbox as a Cloud Hypervisor microVM, which needs KVM.
EC2 exposes `/dev/kvm` inside regular instances when nested virtualization is enabled at
launch. That works on 8th generation Intel types only: c8i, m8i, r8i and their flex variants.
`*.metal` instances also work, at a much higher price.

Trade-off: sandboxes on EC2 are second-level VMs, so they cannot run their own VMs
(KVM, Firecracker, the Android emulator) at useful speed. Everything else works.

## Launch

```bash
deploy/aws/launch.sh --region us-east-1 --type m8i.xlarge --spot --public-key ~/.ssh/id_ed25519.pub
```

It uses the default VPC and the latest Ubuntu 24.04 AMI. It creates a `ship-host` security group: SSH and the sandbox SSH and raw ports are open only to your IP, and 80/443 are open to the internet for TLS. It adds a 200 GB gp3 volume for the ZFS pool and turns on nested virtualization.

## Install

```bash
scp -r . ubuntu@$IP:ship && ssh ubuntu@$IP
cd ship
lsblk -o NAME,SERIAL,SIZE           # the 200G volume, serial vol0123...
sudo deploy/install.sh --domain $IP.sslip.io --tls ondemand \
  --zfs-device /dev/disk/by-id/nvme-Amazon_Elastic_Block_Store_vol0123... --build-image
```

`sslip.io` names resolve to the IP inside them, so `api.<ip>.sslip.io` and the sandbox
URLs under `sb.<ip>.sslip.io` work without a DNS setup. Caddy gets a certificate per name on
demand. For real use, point your own domain at the instance (an Elastic IP) instead.

## Sizing and cost

A sandbox of 4 vCPU / 8 GB fits about 2 to 3 times on an m8i.2xlarge with CPU overcommit.
EC2 costs several times more per sandbox-hour than bare metal (see
docs/research/bare-metal.md). Use EC2 for elastic capacity or when you already run there, and use spot
instances for tests.

## Clean up

```bash
aws ec2 terminate-instances --region us-east-1 --instance-ids <id>
```

Both volumes are deleted with the instance.

## Several AWS accounts

Give each account its own named profile in `~/.aws/credentials` (create an IAM user with
`deploy/aws/iam-policy.json` in each account):

```ini
[ship-dev]
aws_access_key_id = AKIA...
aws_secret_access_key = ...

[ship-prod]
aws_access_key_id = AKIA...
aws_secret_access_key = ...
```

Pick one per run: `deploy/aws/launch.sh --profile ship-dev ...` (or `export AWS_PROFILE=ship-dev`).
Instances are tagged `app=ship`, and the policy only lets the key stop or terminate tagged instances.
