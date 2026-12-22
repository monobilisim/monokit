#!/bin/sh
set -e

sudo apt-get update
sudo apt-get install -y redis-server
sudo systemctl enable --now redis-server
