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
sh "$(dirname "$0")/initiate-replica-set.sh" mongodb-rs "$port" rs0
