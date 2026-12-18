#!/bin/sh
# test-store.sh starts a throwaway Garage (S3-compatible) server in Docker
# with one bucket, and prints its TEST_STORAGE_URL. The tests need none:
# storagetest starts a store of its own. Use it for a store of your own, by
# hand:
#
#	export TEST_STORAGE_URL=$(./scripts/test-store.sh)
#
# Docker picks a free host port, so another Garage or S3 server already on
# 3900 does not get in the way; PORT names one instead. Remove it with:
# docker rm -f trellis-test-store
set -eu

name=trellis-test-store
port=${PORT:-}
image=dxflrs/garage:v2.5.0
key_id=GK000000000000000000000001
secret=0000000000000000000000000000000000000000000000000000000000000001
bucket=test

docker rm -f "$name" >/dev/null 2>&1 || true
config=$(mktemp)
cat >"$config" <<EOF
metadata_dir = "/var/lib/garage/meta"
data_dir = "/var/lib/garage/data"
db_engine = "lmdb"
replication_factor = 1
rpc_bind_addr = "[::]:3901"
rpc_public_addr = "127.0.0.1:3901"
rpc_secret = "$(od -An -tx1 -N32 /dev/urandom | tr -d ' \n')"

[s3_api]
s3_region = "garage"
api_bind_addr = "[::]:3900"
EOF
# On any failure from here on, the container goes too.
trap 'status=$?; rm -f "$config.log"; [ "$status" -eq 0 ] || docker rm -f "$name" >/dev/null 2>&1' EXIT
docker run -d --name "$name" -p "127.0.0.1:$port:3900" -v "$config:/etc/garage.toml:ro" "$image" >/dev/null
port=$(docker port "$name" 3900/tcp | head -n1 | sed 's/.*://')

# garage runs the CLI in the container; its log goes to stderr, shown only on failure.
garage() {
	if ! out=$(docker exec "$name" /garage "$@" 2>"$config.log"); then
		cat "$config.log" >&2
		return 1
	fi
	printf '%s\n' "$out"
}
i=0
until garage status >/dev/null 2>&1; do
	i=$((i + 1))
	[ "$i" -lt 30 ] || { echo "test-store: garage did not start" >&2; docker logs "$name" >&2; exit 1; }
	sleep 1
done
node=$(garage node id -q | cut -d@ -f1)
garage layout assign -z local -c 1G "$node" >/dev/null
garage layout apply --version 1 >/dev/null
garage bucket create "$bucket" >/dev/null
garage key import --yes -n test "$key_id" "$secret" >/dev/null
garage bucket allow --read --write --owner "$bucket" --key "$key_id" >/dev/null

echo "s3+http://$key_id:$secret@127.0.0.1:$port/$bucket?region=garage"
