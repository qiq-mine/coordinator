#!/bin/sh
# Prepare a macOS local simulation: SSH key, inventory git repo, artifacts, portal processes.
set -eu

ROOT="$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)"
SIM="${COORDINATOR_SIM_DIR:-/Users/lume/coordinator-sim}"
INV_SRC="$ROOT/scripts/local-sim/inventory"

mkdir -p "$SIM/keys" "$SIM/bin" "$SIM/artifacts/portal" "$SIM/srv/portal-canary/releases" "$SIM/srv/portal-prod/releases" "$SIM/data"

if [ ! -f "$SIM/keys/localhost" ]; then
  ssh-keygen -t ed25519 -N "" -f "$SIM/keys/localhost" >/dev/null
fi
chmod 600 "$SIM/keys/localhost"
mkdir -p "$HOME/.ssh"
chmod 700 "$HOME/.ssh"
touch "$HOME/.ssh/authorized_keys"
chmod 600 "$HOME/.ssh/authorized_keys"
pubkey="$(cat "$SIM/keys/localhost.pub")"
if ! grep -qxF "$pubkey" "$HOME/.ssh/authorized_keys"; then
  printf '%s\n' "$pubkey" >>"$HOME/.ssh/authorized_keys"
fi

cp "$ROOT/scripts/local-sim/portal_server.py" "$SIM/bin/portal_server.py"
cp "$ROOT/scripts/local-sim/portalctl" "$SIM/bin/portalctl"
chmod 755 "$SIM/bin/portal_server.py" "$SIM/bin/portalctl"

# Inventory git repo with a local origin so coordinator can clone and push knowledge.
if [ ! -d "$SIM/inventory.git" ]; then
  git init --bare -b main "$SIM/inventory.git" >/dev/null
fi
rm -rf "$SIM/inventory-src"
mkdir -p "$SIM/inventory-src/runbooks" "$SIM/inventory-src/knowledge/projects" "$SIM/inventory-src/knowledge/servers"
cp "$INV_SRC/inventory.yaml" "$SIM/inventory-src/inventory.yaml"
cp "$INV_SRC/runbooks/portal.md" "$SIM/inventory-src/runbooks/portal.md"
(
  cd "$SIM/inventory-src"
  git init -b main >/dev/null
  git add inventory.yaml runbooks/portal.md
  git -c user.email=sim@local -c user.name=sim commit -m "seed local inventory" >/dev/null
  git remote add origin "$SIM/inventory.git"
  git push -f origin main >/dev/null
)

pack_version() {
  ver="$1"
  work="$SIM/artifacts/work-$ver"
  rm -rf "$work"
  mkdir -p "$work"
  printf '%s\n' "$ver" >"$work/VERSION"
  printf 'portal %s\n' "$ver" >"$work/index.txt"
  tar -czf "$SIM/artifacts/portal/${ver}.tar.gz" -C "$work" .
  shasum -a 256 "$SIM/artifacts/portal/${ver}.tar.gz" | awk '{print $1}' >"$SIM/artifacts/portal/${ver}.tar.gz.sha256"
}

pack_version v1.0.0
pack_version v1.2.3

seed_cell() {
  dir="$1"
  port="$2"
  mkdir -p "$dir/releases/v1.0.0"
  tar -xzf "$SIM/artifacts/portal/v1.0.0.tar.gz" -C "$dir/releases/v1.0.0"
  ln -sfn releases/v1.0.0 "$dir/current"
  "$SIM/bin/portalctl" "$dir" "$port" restart
}

seed_cell "$SIM/srv/portal-canary" 18080
seed_cell "$SIM/srv/portal-prod" 18081

if ! curl -fsS -o /dev/null --max-time 1 http://127.0.0.1:18090/portal/v1.2.3.tar.gz; then
  echo "artifact server is not running on 18090; start it with scripts/local-sim/start-artifacts.sh" >&2
fi

echo "local sim ready at $SIM"
