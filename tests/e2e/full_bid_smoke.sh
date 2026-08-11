#!/usr/bin/env bash
# Smoke E2E for the full-bid pipeline.
# Prereqs (provided by CI / local script):
#   - `backend/scripts/start-stack.sh start` has populated PG / Redis / MinIO
#   - the 11 Go services are running and reachable via `api-gateway:7080`
#     (override with API_GATEWAY_URL).
#
# This script is intentionally minimal and never writes test artifacts outside
# `$TMPDIR`. It asserts the happy path:
#   1. /healthz 200
#   2. /api/v1/auth/login with the seed admin (password123) returns 200 + token
#   3. POST /api/v1/projects creates a project
#   4. POST /api/v1/bids creates a workflow
#   5. POST /api/v1/bids/{id}/transition -> outlining works
#   6. POST /api/v1/bids/{id}/transition -> facts works (new fact_filling stage)
#
# On any failure, exit non-zero so the workflow step fails the job.

set -euo pipefail

API_GATEWAY_URL=${API_GATEWAY_URL:-http://127.0.0.1:7080}
ADMIN_EMAIL=${ADMIN_EMAIL:-admin@demo-a.test}
ADMIN_PASSWORD=${ADMIN_PASSWORD:-password123}

red()   { printf '\033[31m%s\033[0m\n' "$*"; }
green() { printf '\033[32m%s\033[0m\n' "$*"; }
step()  { printf '\n=== %s ===\n' "$*"; }

curl_json() {
    local method=$1 path=$2 body=${3:-} tok=${4:-}
    local args=(-fsS -X "$method" "$API_GATEWAY_URL$path" -H "Content-Type: application/json")
    [[ -n "$tok" ]] && args+=(-H "Authorization: Bearer $tok")
    [[ -n "$body" ]] && args+=(-d "$body")
    curl "${args[@]}"
}

step "1. healthz"
status=$(curl -sS -o /dev/null -w '%{http_code}' "$API_GATEWAY_URL/healthz")
[[ "$status" == "200" ]] || { red "healthz $status"; exit 1; }
green "healthz OK"

step "2. login"
login_resp=$(curl_json POST /api/v1/auth/login "{\"email\":\"$ADMIN_EMAIL\",\"password\":\"$ADMIN_PASSWORD\"}")
token=$(printf '%s' "$login_resp" | python3 -c "import json,sys; print(json.load(sys.stdin)['data']['access_token'])")
[[ -n "$token" ]] || { red "no token"; exit 1; }
green "login OK (token len=${#token})"

step "3. create project"
proj_resp=$(curl_json POST /api/v1/projects '{"name":"E2E Smoke Project"}' "$token")
proj_id=$(printf '%s' "$proj_resp" | python3 -c "import json,sys; print(json.load(sys.stdin)['data']['id'])")
green "project=$proj_id"

step "4. create bid workflow"
bid_resp=$(curl_json POST /api/v1/bids "{\"project_id\":\"$proj_id\"}" "$token")
bid_id=$(printf '%s' "$bid_resp" | python3 -c "import json,sys; print(json.load(sys.stdin)['data']['id'])")
green "bid=$bid_id"

step "5. transition -> outlining"
curl_json POST "/api/v1/bids/$bid_id/transition" '{"to":"outlining"}' "$token" >/dev/null
green "outlining OK"

step "6. transition -> facts (new fact_filling stage)"
curl_json POST "/api/v1/bids/$bid_id/transition" '{"to":"facts"}' "$token" >/dev/null
green "facts OK — fact_filling worker enqueued"

step "all smoke checks passed"
