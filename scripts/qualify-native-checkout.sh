#!/bin/sh
# Sandbox qualification of native checkout against Stripe TEST mode.
#
# Needs only the three values at orgs/carbon/stripe/ in KMS, exported under the same
# names; read them with your KMS client, never write them to a file or a command line:
#
#   STRIPE_TEST_ACCESS_TOKEN  STRIPE_TEST_PUBLISHABLE_KEY  STRIPE_TEST_WEBHOOK_SECRET
#
# Covers success, decline, duplicate and delayed webhooks, expired reservation, refund
# and crash recovery with Stripe test payment methods. A key that is not a test key is
# refused. Nothing is sent to a customer and no live account is touched.
set -eu
for v in STRIPE_TEST_ACCESS_TOKEN STRIPE_TEST_PUBLISHABLE_KEY STRIPE_TEST_WEBHOOK_SECRET; do
  eval "[ -n \"\${$v:-}\" ]" || { echo "missing $v (orgs/carbon/stripe/$v in KMS)" >&2; exit 2; }
done
cd "$(dirname "$0")/.."
exec go test ./api/store -run 'TestQualify_StripeSandbox' -count=1 -race -v
