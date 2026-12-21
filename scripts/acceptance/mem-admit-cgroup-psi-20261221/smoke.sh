#!/usr/bin/env bash
# P0 MEM-ADMIT-CGROUP-PSI 冒烟：合成 cgroup/meminfo 夹具，真跑
# 帧（7414 语义）/ 候选集去重（7411 语义）/ 内存准入。
# 仓库里没有 7414/7411 这两个代码符号：7414 对应 SysInfo/health 帧，
# 7411 对应 buildSchedCandidates/pool 候选集。
set -uo pipefail
cd "$(dirname "$0")/../../.." || exit 2
rc=0
echo "== frame: synthetic Colab cgroup vs meminfo, Kaggle cgroup, disk UNKNOWN =="
go test ./internal/sysprobe \
  -run 'TestMemoryFrame(ColabCgroupBeatsMeminfo|MeminfoFallbackAnnotated|KaggleCgroupTrusted)|TestDiskGateUnknownIsNotHardFilter' \
  -v -count=1 || rc=$?
echo "== candidate set + admission: alias dedupe, cgroup hard limit, stale/unknown =="
go test ./internal/sched \
  -run 'TestMemAdmission|TestDedupe|TestPoolAdmissionEvaluatesAliasOnce' \
  -v -count=1 || rc=$?
echo "== lane d: weighted MB/CPU budget, waiting_token exemption, fail-open accounting, nested env =="
go test ./internal/sched \
  -run 'TestLocalWeightedMB|TestLocalCPUCore|TestLocalBudget|TestReapWaitingToken|TestAdmissionFailOpen' \
  -v -count=1 || rc=$?
go test ./internal/proto ./internal/server ./cmd/bridge ./internal/lanequeue \
  -run 'TestHelloEnv|TestSanitizeSessionEnv|TestMergeSessionEnv|TestNestedEnv|TestP0Priority' \
  -v -count=1 || rc=$?
echo "== lane d CLI: real bridge binary reads new budget config + sched why Decide path =="
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
go build -o "$tmp/bridge" ./cmd/bridge || rc=$?
mkdir -p "$tmp/home/.config/bridge"
printf '%s' '{"backends":[{"name":"local","local":true}]}' > "$tmp/home/.config/bridge/backends.json"
printf '%s' '{"mode":"enforce","local":{"max_local_mb":1,"agent_weight_mb":{"claude":300},"max_local_cpu_cores":1,"agent_cpu_cores":{"claude":1},"overflow_no_executor":false},"agents":{"claude":{"home":"local","spill":"none"}}}' > "$tmp/home/.config/bridge/sched.json"
CLI_ENV=(HOME="$tmp/home" BRIDGE_CONFIG="$tmp/home/.config/bridge/backends.json"
  BRIDGE_SCHED="$tmp/home/.config/bridge/sched.json"
  BRIDGE_AFFINITY="$tmp/home/affinity.json"
  BRIDGE_COLAB_LEASE="$tmp/home/colab-lease.json"
  BRIDGE_COLAB_CONTROL="$tmp/home/colab-control.json"
  BRIDGE_COLAB_HEALTH="$tmp/home/colab-health.json"
  BRIDGE_KAGGLE_LEASE="$tmp/home/kaggle-lease.json"
  BRIDGE_MODELSCOPE_LEASE="$tmp/home/modelscope-lease.json"
  BRIDGE_EXECUTOR_DEAD="$tmp/home/executor-dead.json")
if env "${CLI_ENV[@]}" "$tmp/bridge" sched policy -json > "$tmp/policy.out" 2>&1; then
  grep -q '"max_local_mb": 1' "$tmp/policy.out" || { echo "CLI policy missing max_local_mb"; rc=1; }
  grep -q '"max_local_cpu_cores": 1' "$tmp/policy.out" || { echo "CLI policy missing max_local_cpu_cores"; rc=1; }
  echo "CLI_POLICY_RC=0"
else
  echo "CLI_POLICY_FAILED"; cat "$tmp/policy.out"; rc=1
fi
if env "${CLI_ENV[@]}" "$tmp/bridge" sched why -config "$tmp/home/.config/bridge/backends.json" -no-affinity -agent claude sid:smoke-d > "$tmp/why.out" 2>&1; then
  grep -q 'wait_reason: resource_pressure_mem' "$tmp/why.out" || { echo "CLI why missing weighted MB wait reason"; cat "$tmp/why.out"; rc=1; }
  echo "CLI_WHY_RC=0"
else
  echo "CLI_WHY_FAILED"; cat "$tmp/why.out"; rc=1
fi
echo "SMOKE_RC=$rc"
exit "$rc"
