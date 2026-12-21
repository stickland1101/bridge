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
echo "SMOKE_RC=$rc"
exit "$rc"
