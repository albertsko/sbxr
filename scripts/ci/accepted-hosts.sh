#!/usr/bin/env bash
set -euo pipefail

proof=$1
shift
export ACCEPTED_DARWIN_ARM64_SHA256 ACCEPTED_LINUX_ARM64_SHA256 ACCEPTED_LINUX_AMD64_SHA256
ACCEPTED_DARWIN_ARM64_SHA256=$(awk '$2=="sbxr-darwin-arm64.tar.gz" {print $1}' "$proof/accepted.sha256")
ACCEPTED_LINUX_ARM64_SHA256=$(awk '$2=="sbxr-linux-arm64.tar.gz" {print $1}' "$proof/accepted.sha256")
ACCEPTED_LINUX_AMD64_SHA256=$(awk '$2=="sbxr-linux-amd64.tar.gz" {print $1}' "$proof/accepted.sha256")
go run ./cmd/sbxr-release "$@"
