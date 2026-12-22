#!/usr/bin/env bash
set -euo pipefail

resource=certificate.cm.yandex-cloud.m.jet.crossplane.io/example-certificate-ns
timeout=${UPTEST_DEFAULT_TIMEOUT:-3600s}

# CM returns both DNS records. Changing the selected one must refresh status
# in place and preserve the certificate used by the IAM examples.
wait_for_record() {
  "${KUBECTL}" -n default wait "$resource" \
    --for="jsonpath={.status.atProvider.challenges[0].dnsType}=$1" --timeout="$timeout"
}

wait_for_record CNAME
id=$("${KUBECTL}" -n default get "$resource" -o jsonpath='{.status.atProvider.id}')
"${KUBECTL}" -n default patch "$resource" --type=merge \
  -p '{"spec":{"forProvider":{"managed":[{"challengeType":"DNS_TXT"}]}}}'
wait_for_record TXT
test -n "$id" && test "$id" = "$("${KUBECTL}" -n default get "$resource" -o jsonpath='{.status.atProvider.id}')"
