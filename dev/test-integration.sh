#!/usr/bin/env bash
set -euo pipefail

# Both versions share a Docker subnet. Tear one fixture down before starting the next.
if [[ -z "${PDNS_VERSION:-}" ]]; then
  status=0
  for version in 5.0 5.1; do
    PDNS_VERSION="$version" bash "$0" "$@" || status=1
  done
  exit "$status"
fi

case "$PDNS_VERSION" in
  5.0) image=powerdns/pdns-auth-50@sha256:400bbb64be946974c174a07fb439f234cc12ff65c5d807f2f1c2884d89436a8c ;;
  5.1) image=powerdns/pdns-auth-51@sha256:c0de11726bc54014f8df855ec4cadc988443280804ddd733f982b9c0eb9884dc ;;
  *) echo 'PDNS_VERSION must be 5.0 or 5.1' >&2; exit 2 ;;
esac

echo "Testing PowerDNS $PDNS_VERSION"
export IZENA_PDNS_IMAGE="$image"
export IZENA_PDNS_DB_PASSWORD="$(openssl rand -hex 24)"
export IZENA_PDNS_API_KEY="$(openssl rand -hex 24)"
export IZENA_PDNS_PRIMARY_IP="${IZENA_PDNS_PRIMARY_IP:-10.253.57.10}"
compose=(docker compose -f dev/docker-compose.yaml -p "izena-pdns-test-$(openssl rand -hex 8)")

cleanup() {
  "${compose[@]}" down --volumes
}
trap cleanup EXIT

"${compose[@]}" up -d --wait store
# The pinned server image supplies its own matching schema.
docker run --rm --network none --platform linux/amd64 --entrypoint cat "$image" /usr/local/share/doc/pdns/schema.pgsql.sql |
  "${compose[@]}" exec -T store psql -v ON_ERROR_STOP=1 -q -U pdns -d pdns
"${compose[@]}" up -d --wait
export IZENA_PDNS_MEMBER_A_URL="http://$("${compose[@]}" port member-a 8081)"
export IZENA_PDNS_MEMBER_B_URL="http://$("${compose[@]}" port member-b 8081)"
export IZENA_PDNS_MEMBER_A_DNS="$("${compose[@]}" port --protocol udp member-a 5353)"
export IZENA_PDNS_MEMBER_B_DNS="$("${compose[@]}" port --protocol udp member-b 5353)"
export IZENA_PDNS_BIND_URL="http://$("${compose[@]}" port bind 8081)"
export IZENA_PDNS_URL="http://$("${compose[@]}" port pdns 8081)"
export IZENA_PDNS_PRIMARY_URL="http://$("${compose[@]}" port primary 8081)"
export IZENA_PDNS_SECONDARY_URL="http://$("${compose[@]}" port secondary 8081)"
"$@"
