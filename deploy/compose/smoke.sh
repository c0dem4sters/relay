#!/usr/bin/env bash
# End-to-end smoke test for the local Relay stack (deploy/compose/docker-compose.yml).
#
# Proves the whole pipeline:
#   register an endpoint -> POST an event -> the worker delivers the webhook to
#   the in-network receiver -> the delivery reaches status=success AND the
#   receiver recorded the request.
#
# Requires a running stack (`make up`) plus curl and jq. Exits non-zero, with
# recent stack logs, on any failure.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"

API="${RELAY_API_URL:-http://localhost:8080}"
RECEIVER="${RELAY_RECEIVER_URL:-http://localhost:8090}"
# Demo key seeded by seed.sql (only its SHA-256 hash is stored server-side).
API_KEY="${RELAY_DEMO_KEY:-relay_demo_key_local_only}"
EVENT_TYPE="user.created"
TIMEOUT_SECS="${SMOKE_TIMEOUT:-30}"
COMPOSE=(docker compose -f "${HERE}/docker-compose.yml")

log()  { printf '\033[1;34m[smoke]\033[0m %s\n' "$*"; }
ok()   { printf '\033[1;32m[ ok ]\033[0m %s\n' "$*"; }
fail() {
  printf '\033[1;31m[fail]\033[0m %s\n' "$*" >&2
  echo "----- recent stack logs (api, worker, receiver) -----" >&2
  "${COMPOSE[@]}" logs --tail=40 api worker receiver 2>&1 | sed 's/^/  /' >&2 || true
  exit 1
}

auth=(-H "Authorization: Bearer ${API_KEY}")

# 0. API reachable.
log "waiting for api at ${API}/healthz"
for _ in $(seq 1 30); do
  if curl -fsS "${API}/healthz" >/dev/null 2>&1; then break; fi
  sleep 1
done
curl -fsS "${API}/healthz" >/dev/null || fail "api /healthz never came up"
ok "api is up"

# 1. Register an endpoint pointing at the in-network receiver.
log "registering endpoint -> http://receiver:8090/hook (event: ${EVENT_TYPE})"
ep_resp="$(curl -fsS -X POST "${API}/v1/endpoints" "${auth[@]}" \
  -H 'Content-Type: application/json' \
  -d "{\"url\":\"http://receiver:8090/hook\",\"event_types\":[\"${EVENT_TYPE}\"]}")" \
  || fail "create endpoint request failed"
ep_id="$(jq -r '.id' <<<"$ep_resp")"
[ -n "$ep_id" ] && [ "$ep_id" != "null" ] || fail "no endpoint id in response: $ep_resp"
ok "endpoint created: $ep_id"

# 2. Publish an event (safe-to-replay via Idempotency-Key).
idem="smoke-$(date +%s)-${RANDOM}"
log "POST /v1/events (Idempotency-Key: ${idem})"
ev_resp="$(curl -fsS -X POST "${API}/v1/events" "${auth[@]}" \
  -H 'Content-Type: application/json' \
  -H "Idempotency-Key: ${idem}" \
  -d "{\"event_type\":\"${EVENT_TYPE}\",\"payload\":{\"hello\":\"world\",\"idem\":\"${idem}\"}}")" \
  || fail "create event request failed"
ev_id="$(jq -r '.event_id' <<<"$ev_resp")"
del_id="$(jq -r '.deliveries[0].id' <<<"$ev_resp")"
[ -n "$ev_id" ] && [ "$ev_id" != "null" ] || fail "no event_id in response: $ev_resp"
[ -n "$del_id" ] && [ "$del_id" != "null" ] \
  || fail "event created no deliveries (endpoint/event-type mismatch?): $ev_resp"
ok "event ${ev_id} accepted; delivery ${del_id} created (pending)"

# 3. Poll until the delivery reaches a terminal state.
log "polling GET /v1/deliveries/${del_id} for status=success (timeout ${TIMEOUT_SECS}s)"
deadline=$(( $(date +%s) + TIMEOUT_SECS ))
status=""
while [ "$(date +%s)" -lt "$deadline" ]; do
  del="$(curl -fsS "${API}/v1/deliveries/${del_id}" "${auth[@]}")" || fail "get delivery failed"
  status="$(jq -r '.status' <<<"$del")"
  case "$status" in
    success)
      ok "delivery reached status=success (attempts=$(jq -r '.attempt_count' <<<"$del"))"
      break ;;
    exhausted)
      fail "delivery exhausted without success: $del" ;;
  esac
  sleep 1
done
[ "$status" = "success" ] \
  || fail "delivery did not reach success within ${TIMEOUT_SECS}s (last status: ${status:-none})"

# 4. Confirm the receiver actually recorded the webhook we just sent.
log "verifying the receiver recorded the delivery"
last="$(curl -fsS "${RECEIVER}/last")" || fail "receiver /last query failed"
count="$(jq -r '.count' <<<"$last")"
[ "${count:-0}" -ge 1 ] || fail "receiver recorded no requests: $last"
body="$(jq -r '.last_body' <<<"$last")"
jq -e --arg i "$idem" '.idem == $i' <<<"$body" >/dev/null \
  || fail "receiver's last body did not match the sent payload: $body"
ok "receiver recorded ${count} request(s); last payload matches this event"

echo
ok "END-TO-END SMOKE PASSED: event accepted -> worker delivered -> receiver received -> status=success"
