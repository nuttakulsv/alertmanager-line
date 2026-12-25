#!/bin/sh
# Fires one alert through the real Alertmanager and waits for it, and for one from Grafana, to reach "LINE".
set -eu
cd "$(dirname "$0")"
trap 'docker compose logs --tail 40; docker compose down -v' EXIT
docker compose up -d --build --wait --wait-timeout 90

curl -fsS --retry 10 --retry-connrefused --retry-delay 1 http://localhost:9093/api/v2/alerts -H 'Content-Type: application/json' \
  -d '[{"labels":{"alertname":"FromAlertmanager","severity":"critical"},"annotations":{"summary":"ทดสอบ"}}]'
curl -fsS http://localhost:8080/api/notify -H 'Authorization: Bearer 0123456789abcdef' -F 'message=FromScript'

for want in FromAlertmanager FromScript AlwaysFiring; do
  for i in $(seq 90); do
    if docker compose logs fake-line | grep -q "accepted.*$want"; then echo "ok $want"; continue 2; fi
    sleep 1
  done
  echo "never arrived: $want"; exit 1
done
