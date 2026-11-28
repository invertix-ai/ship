#!/bin/bash
# launch.sh: start an EC2 instance that can run Ship (Cloud Hypervisor microVMs need
# nested virtualization, which EC2 offers on 8th generation Intel types: c8i, m8i, r8i
# and their flex variants). Prints the instance id and public IP.
#
#   deploy/aws/launch.sh --region us-east-1 --type m8i.xlarge --spot --key-name mykey
#
# Then on the instance (see deploy/aws/README.md):
#   sudo deploy/install.sh --domain <ip>.sslip.io --tls ondemand \
#        --zfs-device /dev/disk/by-id/nvme-Amazon_Elastic_Block_Store_<vol> --build-image
#
# Options:
#   --profile P       AWS CLI profile (account) to use (default: AWS_PROFILE or default)
#   --region R        AWS region (default us-east-1)
#   --type T          instance type (default m8i.xlarge: 4 vCPU, 16 GiB)
#   --spot            use a one-time spot instance (much cheaper, can be reclaimed)
#   --key-name K      existing EC2 key pair name, or
#   --public-key F    import this public key as key pair "ship-deploy"
#   --root-gb N       root volume size (default 60)
#   --data-gb N       extra gp3 volume for the ZFS pool (default 200)
#   --allow-cidr C    who may SSH and reach sandbox SSH/raw ports (default: your IP/32)
#   --name N          Name tag (default ship-host)
set -euo pipefail

REGION=us-east-1 TYPE=m8i.xlarge SPOT=0 KEY_NAME="" PUBKEY="" ROOT_GB=60 DATA_GB=200 CIDR="" NAME=ship-host
while [ $# -gt 0 ]; do
  case "$1" in
  --profile) export AWS_PROFILE="$2"; shift ;;
  --region) REGION="$2"; shift ;;
  --type) TYPE="$2"; shift ;;
  --spot) SPOT=1 ;;
  --key-name) KEY_NAME="$2"; shift ;;
  --public-key) PUBKEY="$2"; shift ;;
  --root-gb) ROOT_GB="$2"; shift ;;
  --data-gb) DATA_GB="$2"; shift ;;
  --allow-cidr) CIDR="$2"; shift ;;
  --name) NAME="$2"; shift ;;
  -h | --help) sed -n '2,22p' "$0"; exit 0 ;;
  *) echo "unknown option $1" >&2; exit 2 ;;
  esac
  shift
done
export AWS_DEFAULT_REGION="$REGION"
case "$TYPE" in c8i* | m8i* | r8i*) ;; *) echo "warning: $TYPE may not support nested virtualization" >&2 ;; esac

[ -n "$CIDR" ] || CIDR="$(curl -fsS https://checkip.amazonaws.com | tr -d '[:space:]')/32"
if [ -z "$KEY_NAME" ]; then
  [ -n "$PUBKEY" ] || { echo "need --key-name or --public-key" >&2; exit 2; }
  KEY_NAME=ship-deploy
  aws ec2 describe-key-pairs --key-names "$KEY_NAME" >/dev/null 2>&1 ||
    aws ec2 import-key-pair --key-name "$KEY_NAME" --public-key-material "fileb://$PUBKEY" >/dev/null
fi

AMI="$(aws ssm get-parameter --name /aws/service/canonical/ubuntu/server/24.04/stable/current/amd64/hvm/ebs-gp3/ami-id --query Parameter.Value --output text)"
VPC="$(aws ec2 describe-vpcs --filters Name=is-default,Values=true --query 'Vpcs[0].VpcId' --output text)"

SG="$(aws ec2 describe-security-groups --filters Name=group-name,Values=ship-host Name=vpc-id,Values="$VPC" --query 'SecurityGroups[0].GroupId' --output text)"
if [ "$SG" = None ]; then
  SG="$(aws ec2 create-security-group --group-name ship-host --description "Ship host" --vpc-id "$VPC" --query GroupId --output text)"
  aws ec2 authorize-security-group-ingress --group-id "$SG" --ip-permissions \
    "IpProtocol=tcp,FromPort=22,ToPort=22,IpRanges=[{CidrIp=$CIDR}]" \
    "IpProtocol=tcp,FromPort=80,ToPort=80,IpRanges=[{CidrIp=0.0.0.0/0}]" \
    "IpProtocol=tcp,FromPort=443,ToPort=443,IpRanges=[{CidrIp=0.0.0.0/0}]" \
    "IpProtocol=tcp,FromPort=22000,ToPort=22999,IpRanges=[{CidrIp=$CIDR}]" \
    "IpProtocol=tcp,FromPort=40000,ToPort=49999,IpRanges=[{CidrIp=$CIDR}]" >/dev/null
fi

MARKET=()
[ "$SPOT" = 1 ] && MARKET=(--instance-market-options 'MarketType=spot,SpotOptions={SpotInstanceType=one-time,InstanceInterruptionBehavior=terminate}')

ID="$(aws ec2 run-instances --image-id "$AMI" --instance-type "$TYPE" --key-name "$KEY_NAME" \
  --security-group-ids "$SG" --cpu-options NestedVirtualization=enabled "${MARKET[@]}" \
  --block-device-mappings \
  "DeviceName=/dev/sda1,Ebs={VolumeSize=$ROOT_GB,VolumeType=gp3,DeleteOnTermination=true}" \
  "DeviceName=/dev/sdf,Ebs={VolumeSize=$DATA_GB,VolumeType=gp3,DeleteOnTermination=true}" \
  --metadata-options HttpTokens=required \
  --tag-specifications "ResourceType=instance,Tags=[{Key=Name,Value=$NAME},{Key=app,Value=ship}]" \
  --query 'Instances[0].InstanceId' --output text)"
aws ec2 wait instance-running --instance-ids "$ID"
IP="$(aws ec2 describe-instances --instance-ids "$ID" --query 'Reservations[0].Instances[0].PublicIpAddress' --output text)"
echo "instance $ID running at $IP (ssh ubuntu@$IP)"
echo "terminate with: aws ec2 terminate-instances ${AWS_PROFILE:+--profile $AWS_PROFILE }--region $REGION --instance-ids $ID"
