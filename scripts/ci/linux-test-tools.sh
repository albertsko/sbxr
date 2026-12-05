#!/usr/bin/env bash
set -euo pipefail

sudo apt-get update
sudo apt-get install --yes dbus-daemon dbus-bin gnome-keyring tar rsync restic borgbackup
