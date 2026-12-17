#!/bin/sh
# Starts the single member of a shard's replica set, a mongod started with
# --shardsvr --replSet sh0, in a Docker container named mongodb-shard that
# listens on 127.0.0.1:27018, and waits until it is the set's primary. The
# live tests read it from PTAH_MONGODB_TEST_SHARD_URI as
# mongodb://127.0.0.1:27018/?replicaSet=sh0. The image is the first argument.
set -eu

image=$1
docker run -d --name mongodb-shard -p 27018:27018 "$image" mongod --shardsvr --replSet sh0 --bind_ip_all >/dev/null
ping() {
	docker exec mongodb-shard mongosh --quiet --port 27018 --eval "$1"
}
for _ in $(seq 60); do
	if ping 'db.runCommand({ping: 1}).ok' >/dev/null 2>&1; then
		break
	fi
	sleep 2
done
ping 'rs.initiate({_id: "sh0", members: [{_id: 0, host: "127.0.0.1:27018"}]}).ok' >/dev/null
for _ in $(seq 60); do
	if [ "$(ping 'db.hello().isWritablePrimary')" = true ]; then
		exit 0
	fi
	sleep 2
done
echo "the shard's replica set elected no primary" >&2
exit 1
