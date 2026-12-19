#!/usr/bin/env bash
set -euo pipefail

project_name="grom-production-smoke-${RANDOM}-${RANDOM}"
image_tag="grom-registry:smoke-${project_name}"
maintenance_image_tag="grom-registry-maintenance:smoke-${project_name}"
compose_file="deploy/compose/docker-compose.yml"
bootstrap_password="smoke-production-password"
metrics_token="smoke-metrics-$(od -An -tx1 -N24 /dev/urandom | tr -d ' \n')"

compose() {
  GROM_IMAGE="${image_tag}" \
  GROM_REGISTRY_MAINTENANCE_IMAGE="${maintenance_image_tag}" \
  GROM_HTTP_PORT=0 \
  GROM_BOOTSTRAP_ADMIN_PASSWORD="${bootstrap_password}" \
  GROM_METRICS_ENABLED=true \
  GROM_METRICS_AUTH_TOKEN="${metrics_token}" \
  docker compose --project-name "${project_name}" -f "${compose_file}" "$@"
}

cleanup() {
  compose down --volumes --remove-orphans >/dev/null 2>&1 || true
  docker image rm --force "${image_tag}" >/dev/null 2>&1 || true
  docker image rm --force "${maintenance_image_tag}" >/dev/null 2>&1 || true
}
trap cleanup EXIT

docker build --build-arg GROM_VERSION=smoke -t "${image_tag}" .
docker build --target registry-maintenance -t "${maintenance_image_tag}" .

image_user="$(docker image inspect --format '{{.Config.User}}' "${image_tag}")"
if [[ "${image_user}" != "grom" ]]; then
  echo "production image must run as grom; got ${image_user:-<empty>}" >&2
  exit 1
fi

compose up --detach --no-build

endpoint=""
for _ in $(seq 1 60); do
  endpoint="$(compose port grom 8080 2>/dev/null || true)"
  if [[ -n "${endpoint}" ]] && curl --fail --silent --show-error "http://${endpoint}/readyz" >/dev/null; then
    break
  fi
  sleep 1
done

if [[ -z "${endpoint}" ]] || ! curl --fail --silent --show-error "http://${endpoint}/readyz" >/dev/null; then
  echo "Grom did not become ready" >&2
  compose logs >&2 || true
  exit 1
fi

curl --fail --silent --show-error "http://${endpoint}/healthz" >/dev/null
curl --fail --silent --show-error "http://${endpoint}/api/docs" >/dev/null

registry_headers="$(curl --silent --show-error --dump-header - --output /dev/null "http://${endpoint}/v2/")"
if ! grep --quiet --extended-regexp '^HTTP/[0-9.]+ 401([[:space:]]|$)' <<<"${registry_headers}" || \
  ! grep --ignore-case --quiet '^www-authenticate: Bearer ' <<<"${registry_headers}"; then
  echo "registry endpoint did not return a bearer challenge" >&2
  exit 1
fi

mcp_headers="$(curl --silent --show-error --dump-header - --output /dev/null \
  --request POST --header 'Content-Type: application/json' \
  --header 'Accept: application/json, text/event-stream' \
  --data '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"smoke","version":"1"}}}' \
  "http://${endpoint}/mcp")"
if ! grep --quiet --extended-regexp '^HTTP/[0-9.]+ 401([[:space:]]|$)' <<<"${mcp_headers}" || \
  ! grep --ignore-case --quiet '^www-authenticate: Bearer ' <<<"${mcp_headers}"; then
  echo "MCP endpoint did not require a bearer access key" >&2
  exit 1
fi

metrics_status="$(curl --silent --output /dev/null --write-out '%{http_code}' "http://${endpoint}/metrics")"
if [[ "${metrics_status}" != "404" ]]; then
  echo "the public listener must not serve /metrics; got HTTP ${metrics_status}" >&2
  exit 1
fi

if compose exec -T grom wget -q -O /dev/null "http://127.0.0.1:9464/metrics" >/dev/null 2>&1; then
  echo "metrics endpoint accepted a scrape without the bearer token" >&2
  exit 1
fi

scrape_metrics() {
  compose exec -T grom wget -q -O - \
    --header "Authorization: Bearer ${metrics_token}" "http://127.0.0.1:9464/metrics"
}

# Readiness does not wait for the background storage refresh, so poll until
# its first measurement is exposed.
metrics_body=""
for _ in $(seq 1 45); do
  metrics_body="$(scrape_metrics)"
  if grep --quiet '^grom_storage_accounted_measured_timestamp_seconds' <<<"${metrics_body}"; then
    break
  fi
  sleep 2
done
for metric in grom_build_info grom_database_info grom_database_migrations_applied go_sql_open_connections \
  grom_storage_accounted_measured_timestamp_seconds grom_pull_through_imports_in_flight; do
  if ! grep --quiet "^${metric}" <<<"${metrics_body}"; then
    echo "metrics endpoint did not expose ${metric}" >&2
    exit 1
  fi
done
for secret in "${metrics_token}" "${bootstrap_password}"; do
  if grep --quiet --fixed-strings "${secret}" <<<"${metrics_body}"; then
    echo "metrics exposition contains a secret" >&2
    exit 1
  fi
done
