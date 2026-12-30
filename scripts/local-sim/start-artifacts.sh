#!/bin/sh
set -eu
SIM="${COORDINATOR_SIM_DIR:-/Users/lume/coordinator-sim}"
cd "$SIM/artifacts"
exec python3 -m http.server 18090 --bind 127.0.0.1
