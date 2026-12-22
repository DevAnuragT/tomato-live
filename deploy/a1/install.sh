#!/bin/bash
# Install Docker Engine on a fresh Ubuntu ARM64 server. No cloud provisioning.
set -euo pipefail
cd "$(dirname "$0")"
. /etc/os-release
[[ $EUID == 0 && $ID == ubuntu && $(dpkg --print-architecture) == arm64 ]] || {
    echo "Requires root on Ubuntu ARM64" >&2
    exit 1
}
if ! command -v docker >/dev/null; then
    apt-get update
    apt-get install -y ca-certificates curl
    install -m 0755 -d /etc/apt/keyrings
    curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc
    chmod a+r /etc/apt/keyrings/docker.asc
    cat >/etc/apt/sources.list.d/docker.sources <<SOURCES
Types: deb
URIs: https://download.docker.com/linux/ubuntu
Suites: ${UBUNTU_CODENAME:-$VERSION_CODENAME}
Components: stable
Architectures: arm64
Signed-By: /etc/apt/keyrings/docker.asc
SOURCES
    apt-get update
    apt-get install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
fi
apt-get install -y python3 curl ca-certificates
systemctl enable --now docker
docker compose version
docker buildx version
./init-env.py
