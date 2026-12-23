#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
mkdir -p protocol
protoc --go_out=protocol --go_opt=paths=source_relative --go_opt=Msnakes.proto=snake/protocol snakes.proto

