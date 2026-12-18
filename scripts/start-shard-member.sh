#!/bin/sh
# Starts the single member of a shard's replica set, a mongod started with
# --shardsvr --replSet sh0, in a Docker container named mongodb-shard that
# listens on 127.0.0.1:27018, and waits until it is the set's primary. The
# live tests read it from PTAH_MONGODB_TEST_SHARD_URI as
# mongodb://127.0.0.1:27018/?replicaSet=sh0. The image is the first argument.
set -eu

image=$1
docker run -d --name mongodb-shard -p 27018:27018 "$image" mongod --shardsvr --replSet sh0 --bind_ip_all >/dev/null
sh "$(dirname "$0")/initiate-replica-set.sh" mongodb-shard 27018 sh0
