#!/bin/sh
# Starts a single-node replica set, a mongod started with --replSet rs0, in a
# Docker container named mongodb-rs that listens on 127.0.0.1 at the port the
# second argument names, and waits until it is the set's primary. The tests
# read it as mongodb://127.0.0.1:<port>/?replicaSet=rs0. The image is the
# first argument.
#
# A service container cannot be given a command, and mongod takes its replica
# set name only from its command line or a configuration file, so the set is
# started here and initiated with the address the tests connect to.
set -eu

image=$1
port=$2
docker run -d --name mongodb-rs -p "$port:$port" "$image" mongod --replSet rs0 --bind_ip_all --port "$port" >/dev/null
ping() {
	docker exec mongodb-rs mongosh --quiet --port "$port" --eval "$1"
}
for _ in $(seq 60); do
	if ping 'db.runCommand({ping: 1}).ok' >/dev/null 2>&1; then
		break
	fi
	sleep 2
done
ping "rs.initiate({_id: 'rs0', members: [{_id: 0, host: '127.0.0.1:$port'}]}).ok" >/dev/null
for _ in $(seq 60); do
	if [ "$(ping 'db.hello().isWritablePrimary')" = true ]; then
		exit 0
	fi
	sleep 2
done
echo "the replica set elected no primary" >&2
exit 1
