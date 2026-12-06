#!/usr/bin/env bash
set -euo pipefail
sudo apt-get -o APT::Update::Error-Mode=any update
sudo apt-get install -y --no-install-recommends build-essential clang lld llvm bc bison flex \
	libelf-dev libssl-dev pkg-config xz-utils gpgv curl
