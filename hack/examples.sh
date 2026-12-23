#!/usr/bin/env bash
set -aeuo pipefail

function join {
  local f=${1-}
  if shift; then
    printf %s "$f" "${@/#/,}"
  fi
}

# Both the GPU cluster and its binding require GPU quota.
all=$(find ${1} -name "*.yaml" -not -path "*/mdb/*" -not -path "*/datatransfer/*" -not -path "*/ydb/*" -not -path "*/organizationmanager/*" -not -path "*/alb/*" \
  -not -path "*/compute/gpucluster.yaml" -not -path "*/compute/gpuclusteriambinding.yaml")


join $all

