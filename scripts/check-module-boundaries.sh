#!/bin/sh
# Providers consume the published neutral SDK without a workspace or host module.
# The SDK lives under the host's path, ptah.run, and is the only module under it
# a provider may require. The provider talks to MongoDB through the official
# driver alone.
set -eu
export GOWORK=off
modules=$(go list -m all)
printf '%s\n' "$modules" | awk '$1 ~ /^ptah[.]run($|\/)/ && $1 != "ptah.run/provider-sdk" { print "Forbidden host dependency: " $1; bad=1 } END { exit bad }'
test -z "$(go list -m -f '{{if .Replace}}{{.Path}}{{end}}' all)"
go list -m ptah.run/provider-sdk go.mongodb.org/mongo-driver/v2
