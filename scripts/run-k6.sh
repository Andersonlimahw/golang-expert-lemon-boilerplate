#!/usr/bin/env bash
# Runs the four required load scenarios, each on a fresh isolated local Compose
# project with disposable volumes and a pinned k6 container.
set -euo pipefail

cd "$(dirname "$0")/.."
bash scripts/setup-local-secrets.sh >/dev/null
# shellcheck source=scripts/compose-cmd.sh
. scripts/compose-cmd.sh

overall=0
work=""
monitor_pid=""
compose=()
k6_image="grafana/k6:2.4.0"

cleanup_current() {
  if [ -n "$monitor_pid" ]; then
    rtk proxy kill "$monitor_pid" >/dev/null 2>&1 || true
    monitor_pid=""
  fi
  if [ "${#compose[@]}" -gt 0 ]; then
    PAYMENTS_HOST_PORT="${port:-18130}" "${compose[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
    compose=()
  fi
  if [ -n "$work" ]; then
    rtk proxy rm -rf "$work"
    work=""
  fi
}
trap cleanup_current EXIT

report_metrics() {
  local summary="$1" stats="$2" scenario="$3" rc="$4"
  SCENARIO="$scenario" EXIT_CODE="$rc" SUMMARY="$summary" STATS="$stats" rtk proxy python3 -c '
import json, os, pathlib, re
path=pathlib.Path(os.environ["SUMMARY"])
if not path.exists():
    print("FAIL k6 summary was not exported for", os.environ["SCENARIO"])
    raise SystemExit(1)
data=json.loads(path.read_text())
metrics=data.get("metrics", {})
def value(metric, key, fallback="n/a"):
    # k6 2.x --summary-export writes stats directly under the metric; older
    # summaries nested them under "values". Rate metrics use "value".
    entry=metrics.get(metric, {})
    stats=entry.get("values", entry)
    if key in stats: return stats[key]
    if key=="rate" and "value" in stats and "count" not in stats: return stats["value"]
    return fallback
scenario=os.environ["SCENARIO"]
rc=os.environ["EXIT_CODE"]
p95=value("http_req_duration", "p(95)")
if p95 != "n/a": p95=round(float(p95),2)
throughput=round(float(value("http_reqs", "rate", 0)),2)
failed=round(float(value("http_req_failed", "rate", 0)),4)
passed=value("checks", "passes", 0)
failed_checks=value("checks", "fails", 0)
print(f"RESULT {scenario} exit={rc} p95_ms={p95} throughput_req_s={throughput} failed_rate={failed} checks_passed={passed} checks_failed={failed_checks}")
samples=[]
for line in pathlib.Path(os.environ["STATS"]).read_text().splitlines() if pathlib.Path(os.environ["STATS"]).exists() else []:
    match=re.search(r"([0-9.]+)%\s+([0-9.]+)(KiB|MiB|GiB)\s*/", line)
    if match:
        scale={"KiB":1/1024,"MiB":1,"GiB":1024}[match.group(3)]
        samples.append((float(match.group(1)), float(match.group(2))*scale))
if samples:
    print(f"CONTAINER_API peak_cpu_pct={max(x[0] for x in samples):.2f} peak_memory_mib={max(x[1] for x in samples):.1f} samples={len(samples)}")
else:
    print("CONTAINER_API samples=0")
'
}

index=0
rtk proxy mkdir -p .local/k6-work
for scenario in scenario-01-create.js scenario-02-idempotency-race.js scenario-03-auth-rate-limit.js scenario-04-outbox-soak.js; do
  index=$((index + 1))
  project="golang-payments-k6-${index}-$$"
  port=$((18130 + index))
  # Docker bind mounts need an absolute source path.
  work="$PWD/$(rtk proxy mktemp -d .local/k6-work/run.XXXXXX)"
  compose=("${COMPOSE[@]}" -p "$project" -f deploy/compose.yaml)
  export PAYMENTS_HOST_PORT="$port"
  echo "== k6 ${scenario}; project=${project}; API host port=${port}; image=${k6_image} =="
  "${compose[@]}" build --quiet migrate
  "${compose[@]}" up -d --wait api >/dev/null
  api_id="$("${compose[@]}" ps -q api)"
  stats="$work/api-docker-stats.txt"
  (
    while :; do
      rtk proxy docker stats --no-stream --format '{{.CPUPerc}} {{.MemUsage}}' "$api_id" >> "$stats" 2>/dev/null || break
      rtk proxy sleep 1
    done
  ) &
  monitor_pid=$!

  case "$scenario" in
    scenario-01-create.js) vus=8 ;;
    scenario-02-idempotency-race.js) vus=20 ;;
    scenario-03-auth-rate-limit.js) vus=1 ;;
    scenario-04-outbox-soak.js) vus=5 ;;
  esac
  echo "COMMAND rtk proxy docker run --rm --network ${project}_default --mount type=bind,src=$PWD/perf,dst=/perf,readonly --mount type=bind,src=$work,dst=/out -e BASE_URL=http://api:18080 -e LOAD_VUS=$vus ${k6_image} run --summary-export /out/summary.json /perf/${scenario}"
  set +e
  rtk proxy docker run --rm --network "${project}_default" \
    --mount "type=bind,src=$PWD/perf,dst=/perf,readonly" \
    --mount "type=bind,src=$work,dst=/out" \
    -e BASE_URL=http://api:18080 -e "LOAD_VUS=$vus" \
    "$k6_image" run --summary-export /out/summary.json "/perf/$scenario" > "$work/k6.log" 2>&1
  scenario_rc=$?
  set -e
  rtk proxy cat "$work/k6.log"

  if [ "$scenario" = scenario-04-outbox-soak.js ]; then
    for _ in $(seq 1 30); do
      pending="$("${compose[@]}" exec -T postgres psql -U payments -d payments -Atc 'SELECT count(*) FROM outbox_events WHERE published_at IS NULL' 2>/dev/null || echo unavailable)"
      queues="$("${compose[@]}" exec -T rabbitmq rabbitmqctl list_queues name messages_ready messages_unacknowledged 2>/dev/null || true)"
      queue_values="$(rtk proxy python3 -c '
import sys
rows={}
for line in sys.argv[1].splitlines():
    parts=line.split()
    if len(parts)==3:
        try: rows[parts[0]]=(int(parts[1]),int(parts[2]))
        except ValueError: pass
main=rows.get("payments.created.notifications",(0,0))
dlq=rows.get("payments.created.notifications.dlq",(0,0))
print(f"ready={main[0]} unacked={main[1]} dlq_ready={dlq[0]} dlq_unacked={dlq[1]}")
' "$queues")"
      if [ "$pending" = 0 ] && [[ "$queue_values" == "ready=0 unacked=0 dlq_ready=0 dlq_unacked=0" ]]; then
        break
      fi
      rtk proxy sleep 1
    done
    echo "OUTBOX pending=${pending} ${queue_values}"
    if [ "$pending" != 0 ] || [[ "$queue_values" != "ready=0 unacked=0 dlq_ready=0 dlq_unacked=0" ]]; then
      echo "FAIL outbox did not drain cleanly"
      scenario_rc=1
    else
      echo "PASS outbox and RabbitMQ ready/unacked/DLQ drained to zero"
    fi
  fi

  rtk proxy kill "$monitor_pid" >/dev/null 2>&1 || true
  monitor_pid=""
  report_metrics "$work/summary.json" "$stats" "$scenario" "$scenario_rc" || scenario_rc=1
  if [ "$scenario_rc" -ne 0 ]; then overall=1; fi
  cleanup_current
done

if [ "$overall" -ne 0 ]; then
  echo "run-k6: FAIL"
  exit 1
fi
echo "run-k6: PASS"
