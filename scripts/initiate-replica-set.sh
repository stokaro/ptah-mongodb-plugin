#!/bin/sh
# Waits until the mongod in the Docker container the first argument names
# answers on the port the second argument names, initiates the replica set the
# third argument names with the single member 127.0.0.1:<port>, and waits
# until that member is the set's primary. scripts/start-replica-set.sh and
# scripts/start-shard-member.sh start the container.
#
# When the mongod stops or never becomes primary, the script prints the
# container's state and the end of its log before it fails, so the reason
# reaches the job log rather than staying in a container nobody reads.
set -eu

name=$1
port=$2
set_name=$3

fail() {
	echo "$1" >&2
	docker inspect -f 'container {{.Name}}: {{.State.Status}}, exit code {{.State.ExitCode}}, killed for memory: {{.State.OOMKilled}}' "$name" >&2 || true
	docker logs --tail 100 "$name" >&2 || true
	exit 1
}
running() {
	[ "$(docker inspect -f '{{.State.Running}}' "$name" 2>/dev/null)" = true ]
}
ping() {
	docker exec "$name" mongosh --quiet --port "$port" --eval "$1"
}

answered=false
for _ in $(seq 60); do
	running || fail "the mongod in $name stopped before it answered"
	if ping 'db.runCommand({ping: 1}).ok' >/dev/null 2>&1; then
		answered=true
		break
	fi
	sleep 2
done
[ "$answered" = true ] || fail "the mongod in $name did not answer on port $port"
ping "rs.initiate({_id: '$set_name', members: [{_id: 0, host: '127.0.0.1:$port'}]}).ok" >/dev/null ||
	fail "the mongod in $name refused to initiate the replica set $set_name"
for _ in $(seq 60); do
	running || fail "the mongod in $name stopped before the replica set $set_name elected a primary"
	if [ "$(ping 'db.hello().isWritablePrimary')" = true ]; then
		exit 0
	fi
	sleep 2
done
fail "the replica set $set_name elected no primary"
