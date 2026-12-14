#!/bin/sh
# Create the PostgreSQL password Secret once, with a random value. The
# password never appears in the repository.
set -eu
if kubectl -n nexus-system get secret nexus-records >/dev/null 2>&1; then
  echo "secret nexus-system/nexus-records exists"
  exit 0
fi
pw=$(head -c 32 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 24)
kubectl -n nexus-system create secret generic nexus-records --from-literal=password="$pw"
