BIN     := bridge
VERSION ?= 1.0.0
DOCKER_VERSION ?= $(VERSION)
LDFLAGS := -s -w -X main.Version=$(VERSION)
DIST    := dist/bridge-$(VERSION)
# acp-remote 分发：tarball 是 sha 的唯一事实源，b64 必须与它逐字节一致。
ACP_TAR := dist/acp-remote.tar.gz
ACP_B64 := dist/acp-remote.b64
# 9 个 codeg remote spec 的持久化目录，可用 make specs SPEC_DIR=... 覆盖。
SPEC_DIR ?= $(HOME)/.local/state/bridge

# e2e 端口：默认避开线上 18880/18881/19001/19002。
RELAY_PORT   ?= 18891
BACKEND_PORT ?= 19012
# agent shell 常常导出 BRIDGE_AGENT=claude；回归脚本按 pi 语义测试，必须清掉。
TEST_ENV := env -u BRIDGE_AGENT
REGRESS_ENV := $(TEST_ENV) RELAY_PORT=$(RELAY_PORT) BACKEND_PORT=$(BACKEND_PORT)

.PHONY: all build test regress e2e realtest vet bundle clean \
	docker-build docker-relay docker-executor docker-lane docker-control \
	docker-smoke docker-smoke-lane docker-smoke-control-cred \
	lint vuln dist specs sec-check test-lane-notify test-lane-image test-control-image test-transcript-retention \
	test-session-backups-retention test-session-archive-retention test-disk-watermark-governor test-image-retention \
	test-disk-retention test-disk-retention-cron test-disk-retention-wiring \
	test-disk-retention-apply-gate test-retention-apply-r2 test-retention-enable-r2 \
	disk-retention-cron-install disk-retention-cron-check \
	disk-retention-cron-apply-install disk-retention-cron-apply-check \
	test-mcp-relay-override test-provider-status-retention test-disk-memory-governance \
	test-disk-memory-audit \
	test-relay-streamdrop-backtest test-wip-checkpoint test-live-shape-gate \
	test-collect-cron collect-cron-install collect-cron-check collect-cron-verify \
	collect-cron-ensure collect-cron-systemd collect-cron-adopt \
	test-channel-health-probe channel-health-probe-install channel-health-probe-check \
	channel-health-probe-ensure channel-health-probe-status channel-health-probe-disable \
	test-deploy-agent test-deploy-agent-wiring test-deploy-cleanup docker-smoke-deploy-agent \
	windows-dist

all: build

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/bridge

vet:
	go vet ./...

# lint 基线（.golangci.yml，只记录不阻塞）与漏洞扫描。
# 两个工具需在 PATH 中：本机在 ~/.local/bin（go install 装的）。
lint:
	golangci-lint run ./...

vuln:
	govulncheck ./...

test:
	go test ./...

# collect-dash cron：安装器回归 + 仓内安装/只读检查/新鲜度校验入口。
test-collect-cron:
	python3 deploy/test_collect_dash_cron_install.py

collect-cron-install:
	bash deploy/collect-dash-cron/install.sh --ensure

collect-cron-check:
	bash deploy/collect-dash-cron/install.sh --check

collect-cron-verify:
	python3 scripts/verify-collect-cron-freshness.py

# 生产入口：systemd user timer 优先，不可用才装 cron；失败即非零。
collect-cron-ensure:
	bash deploy/collect-dash-cron/deploy-ensure.sh

# 显式只装 systemd user timer（测试/控制面），不动 /etc/cron.d。
collect-cron-systemd:
	bash deploy/collect-dash-cron/install.sh --ensure --systemd-dir "$${HOME}/.config/systemd/user"

# 先证新（--check），再显式迁移手装 crontab（有备份）。
collect-cron-adopt:
	bash deploy/collect-dash-cron/install.sh --adopt-crontab

# channel-health probe 调度：安装器回归 + 部署入口（systemd timer 优先，cron 兜底）。
test-channel-health-probe:
	python3 deploy/test_channel_health_probe_install.py

channel-health-probe-install:
	bash deploy/channel-health-probe/install.sh --ensure

channel-health-probe-check:
	bash deploy/channel-health-probe/install.sh --check

channel-health-probe-ensure:
	bash deploy/channel-health-probe/deploy-ensure.sh

channel-health-probe-status:
	bash deploy/channel-health-probe/deploy-ensure.sh --status

channel-health-probe-disable:
	bash deploy/channel-health-probe/deploy-ensure.sh --disable

# lane 收件箱：lane_notify 工具 + 参考读者的单测（不需要控制面）
test-lane-notify:
	python3 deploy/test_lane_notify_inbox.py

# WIP checkpoint 任务书模板校验（≤15min 推送/等价持久化 + 恢复步骤）。
test-wip-checkpoint:
	python3 scripts/validate-wip-checkpoint-template.py docs/executor-guides/wip-checkpoint-template.md
	python3 tests/test_wip_checkpoint_template.py

# 现网形态门模板校验（必填段齐全 + 未标注 UNKNOWN 零容忍）。
test-live-shape-gate:
	python3 scripts/validate-live-shape-gate-template.py docs/executor-guides/live-shape-gate-template.md
	python3 tests/test_live_shape_gate_template.py

# 转录保留治理：活跃不碰/双判稳定/过期 gzip/dry-run 零写/配置回退（docs/transcript-retention.md）。
test-transcript-retention:
	python3 deploy/test_transcript_retention.py

# session-backups 保留治理：限份数/限龄/总字节、迁移门 fail-closed、dry-run 零写、只删根内目录、单行日志。
test-session-backups-retention:
	python3 deploy/test_session_backups_retention.py

# 会话归档保留（ACP+.pi）：14d 默认/7d 强保护/在飞跳过/gzip+索引/逃生开关。
test-session-archive-retention:
	python3 deploy/test_session_archive_retention.py

# 磁盘水位 governor：<9.5GiB 冷却归档、<8.5GiB lane-inbox 告警/状态回退/零写逃生。
test-disk-watermark-governor:
	python3 deploy/test_disk_watermark_governor.py

# 统一分级保留策略：policy JSON 单一真相源、dry-run 清单、归档校验后删原、备份、session-git 已合判定、cap/lock/escape。
test-disk-retention:
	python3 deploy/test_disk_retention.py

# 统一保留 cron 安装器：默认 dry-run、幂等/原子覆盖、漂移检查、部署脚本接线。
test-disk-retention-cron:
	python3 deploy/test_disk_retention_cron_install.py

# apply gate 合同：shadow expiry 单一真相、apply 接线可达、旧双写手退役。
test-disk-retention-apply-gate:
	python3 deploy/test_disk_retention_apply_gate.py

# 生产 apply/enable 包装：ack 门零写、逃生零写、df 前后证据、真删 fixture、session-git 字节预算。
test-retention-apply-prod:
	python3 deploy/test_retention_apply_prod.py

# R2 真开补口：apply heartbeat 严格校验、硬到期零写、exit-schedule 出口、真实回收 smoke 夹具。
test-retention-apply-r2:
	python3 deploy/test_disk_retention_apply_r2.py

# enable R2：apply check 隐含 freshness、systemd %h heartbeat、timer 激活/active 校验、compose 固化。
test-retention-enable-r2:
	python3 deploy/test_disk_retention_enable_r2.py

# 冷启接线：从 systemd/cron 定义取出真实入口并各跑一轮（隔离状态，dry-run）。
test-disk-retention-wiring:
	python3 deploy/test_disk_retention_wiring.py

# deploy agent：单测 + 冷启接线验收（真 ExecStart/Environment 消费者加载；无 docker 租约时冒烟如实 UNKNOWN）。
test-deploy-agent:
	python3 deploy/test_deploy_agent.py

test-deploy-agent-wiring:
	python3 deploy/test_deploy_agent_wiring.py

# 部署成功链内置清理：镜像保 live+2 回滚、db snapshot 保最新 1 份、清 -bak- 容器；
# FAILED/ROLLED_BACK/UNKNOWN 零删除，逃生开关零写入。
test-deploy-cleanup:
	python3 deploy/test_deploy_agent.py DeploymentCleanupTest

disk-retention-cron-install:
	bash deploy/disk-retention-cron/install.sh --enable

disk-retention-cron-check:
	bash deploy/disk-retention-cron/install.sh --check

# 生产 apply 启用：ack 必须与 policy 一致；check 同时要求 heartbeat 新鲜。
disk-retention-cron-apply-install:
	bash deploy/disk-retention-cron/install.sh --enable --apply --apply-ack "$${BRIDGE_DISK_RETENTION_APPLY_ACK:?set BRIDGE_DISK_RETENTION_APPLY_ACK}"

disk-retention-cron-apply-check:
	bash deploy/disk-retention-cron/install.sh --check --apply --apply-ack "$${BRIDGE_DISK_RETENTION_APPLY_ACK:?set BRIDGE_DISK_RETENTION_APPLY_ACK}" --require-fresh

# systemd owner path（user unit；与 cron 二选一，不要双跑）。
disk-retention-systemd-install:
	bash deploy/disk-retention-cron/install.sh --enable --systemd-dir "$${HOME}/.config/systemd/user"

disk-retention-systemd-check:
	bash deploy/disk-retention-cron/install.sh --check --systemd-dir "$${HOME}/.config/systemd/user"

# 镜像保留：线上+2 回滚/旧镜像候选/未知组跳过/假清单 dry-run/假 docker apply。
test-image-retention:
	python3 deploy/test_image_retention.py

# provider-status 历史保留期：events 过期/上限、重复 backends 去重、原子写、并发跳过。
test-provider-status-retention:
	python3 deploy/test_provider_status_retention.py

# 磁盘/内存触发线：12/8 GiB、512/256 MiB、内存压力不触发压缩、固定动作不含 --apply-delete。
test-disk-memory-governance:
	python3 deploy/test_disk_memory_governance.py

# 磁盘/内存只读审计：目录构成、镜像 running/rollback/regenerable 分类、缺失 UNKNOWN 三态。
test-disk-memory-audit:
	python3 deploy/test_disk_memory_audit.py

# relay STREAM-DROP / 热加载回测工具的内置 fixture 自检（不需要 relay 进程）。
test-relay-streamdrop-backtest:
	python3 scripts/relay-streamdrop-backtest.py selftest

# lane 镜像静态核查：build 阶段编 cred-lease/cred-git-helper、executor/lane 阶段装且默认关闭。
# 不需要 Docker daemon（运行时验证见 docker-smoke-lane）。
test-lane-image:
	python3 deploy/test_dockerfile_lane_image.py

# 控制面镜像静态核查：build 阶段编 cred-key/cred-broker/cred-lease、control 阶段装且默认关闭，
# compose 的 cred-broker 服务走 profile（默认 up -d 不启动）。
# 不需要 Docker daemon（运行时验证见 docker-smoke-control-cred）。
test-control-image:
	python3 deploy/test_dockerfile_control_cred_image.py

# mcp-relay override：验证 Compose 只读单文件 bind、BLOCKED_TOOLS 与启动自检。
# 需要 PyYAML；运行中容器的校验见 deploy/check_mcp_relay_override.py --live。
test-mcp-relay-override:
	python3 deploy/test_mcp_relay_override_persist.py

# 安全加固结构回归（tunnel/.ssh/allowed_roots/relay 租约/config-guard）。
sec-check:
	bash test/sec_hardening_regress.sh

regress: build
	$(REGRESS_ENV) bash test/regress.sh ./$(BIN)
	$(TEST_ENV) bash test/reverse_test.sh ./$(BIN)
	$(TEST_ENV) bash test/relay_groups_regress.sh ./$(BIN)
	bash test/codeg_binaries_gc_test.sh

# 全量端到端：端口与线上（18880/19001）错开，不触碰生产进程。
e2e: build
	$(REGRESS_ENV) bash test/regress.sh ./$(BIN)
	$(TEST_ENV) bash test/reverse_test.sh ./$(BIN)
	$(TEST_ENV) bash test/relay_groups_regress.sh ./$(BIN)
	$(TEST_ENV) bash test/lifecycle_regress.sh ./$(BIN)
	$(TEST_ENV) bash test/mixed_regress.sh ./$(BIN)
	$(TEST_ENV) bash test/api_contract.sh ./$(BIN)
	$(TEST_ENV) bash test/placement_regress.sh ./$(BIN)
	bash test/codeg_binaries_gc_test.sh

# 实机回测：需要真实模型端点密钥（只经环境变量传入）。
realtest: build
	@: $${MOX_KEY:?需要 MOX_KEY 环境变量}
	bash test/real_agent_test.sh ./$(BIN)

# acp-remote/codeg 分发链：
#   make dist  -> 新构建 acp-remote + bridge，确定性 tarball 与其 base64；
#   make specs -> 以 tarball 的 sha256 重渲染 9 个 remote spec（可重复跑）。
# tar 固定 mtime/owner 并用 gzip -n，保证同样源码重复构建 sha 不变。
dist:
	@mkdir -p dist
	CGO_ENABLED=0 go build -trimpath -o dist/acp-remote ./cmd/acp-remote
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/bridge ./cmd/bridge
	tar --sort=name --mtime='UTC 1970-01-01' --owner=0 --group=0 --numeric-owner \
		-cf - -C dist acp-remote | gzip -n > $(ACP_TAR)
	base64 -w0 $(ACP_TAR) > $(ACP_B64)
	@sha256sum $(ACP_TAR) | awk '{print $$1}' > dist/acp-remote.sha256
	@echo "dist: sha256=$$(cat dist/acp-remote.sha256)"
	@echo "dist: tarball=$$(stat -c%s $(ACP_TAR)) B b64=$$(stat -c%s $(ACP_B64)) B"

specs: dist
	python3 scripts/update-remote-specs.py --dist dist --spec-dir "$(SPEC_DIR)"

# Windows 原生执行端：只交叉编译 + 校验和，不发布（发布是人工步骤）。
# ARCHES="amd64" 只出 amd64 产物（main 推送的构建链就走这一档）。
WINDOWS_ARCHES ?= amd64 arm64
windows-dist:
	VERSION=$(VERSION) ARCHES="$(WINDOWS_ARCHES)" bash scripts/build-windows.sh

# 二进制分发包：bridge + systemd unit（执行端/控制面）+ env 模板 + 安装器。
# 全部是纯二进制，不依赖 Docker / 容器运行时，也没有任何云厂商启停脚本。
bundle: build
	@rm -rf $(DIST)
	@mkdir -p $(DIST)
	install -m 755 $(BIN)                                  $(DIST)/bridge
	install -m 644 deploy/systemd/bridge-runner-connect.service $(DIST)/bridge-runner-connect.service
	install -m 644 deploy/systemd/bridge-relay.service     $(DIST)/bridge-relay.service
	install -m 644 deploy/systemd/relay.env.example        $(DIST)/relay.env.example
	install -m 755 deploy/install-binary.sh                $(DIST)/install.sh
	install -m 755 deploy/apply-v2.sh                      $(DIST)/apply-relay.sh
	install -m 755 deploy/apply-runner.sh                  $(DIST)/apply-runner.sh
	cp README.md $(DIST)/README.md
	@sha256sum $(DIST)/bridge | sed 's| $(DIST)/| |' > $(DIST)/bridge.sha256
	@tar czf $(DIST).tar.gz -C dist bridge-$(VERSION)
	@echo "已生成 $(DIST).tar.gz"; ls -lh $(DIST).tar.gz

# Docker 镜像：分发端 relay / 执行端 executor（可选交付方式）
docker-build: docker-relay docker-executor

docker-relay:
	docker build --target relay --build-arg VERSION=$(DOCKER_VERSION) \
		-t bridge-relay:$(DOCKER_VERSION) -f deploy/docker/Dockerfile .

docker-executor:
	docker build --target executor --build-arg VERSION=$(DOCKER_VERSION) \
		-t bridge-executor:$(DOCKER_VERSION) -f deploy/docker/Dockerfile .

# lane（租约宿主）镜像：executor 层 + cred-lease + cred-git-helper。
docker-lane:
	docker build --target lane --build-arg VERSION=$(DOCKER_VERSION) \
		-t bridge-lane:$(DOCKER_VERSION) -f deploy/docker/Dockerfile .

docker-smoke:
	RELAY_IMAGE=bridge-relay:$(DOCKER_VERSION) \
	EXECUTOR_IMAGE=bridge-executor:$(DOCKER_VERSION) \
	bash deploy/docker/smoke-test.sh

# lane 镜像运行冒烟：两二进制在位/可执行、cred-lease 默认 disabled、
# cred-git-helper 无票不输出，并记录体积。需 Docker daemon + make docker-lane。
docker-smoke-lane:
	LANE_IMAGE=bridge-lane:$(DOCKER_VERSION) \
	bash deploy/docker/smoke-test-lane.sh

# 控制面镜像：cred-key + cred-broker + cred-lease（管理/数据面/租约客户端；
# lane 专用的 cred-git-helper 仍不装）。
docker-control:
	docker build --target control --build-arg VERSION=$(DOCKER_VERSION) \
		-t bridge-control:$(DOCKER_VERSION) -f deploy/docker/Dockerfile .

# 控制面凭据面运行冒烟：二进制在位、--help 可跑、无配置拒绝启动、
# init-key 生成 0600/32B key、镜像无烘入开关/key/helper。需 Docker daemon。
docker-smoke-control-cred:
	CONTROL_IMAGE=bridge-control:$(DOCKER_VERSION) \
	bash deploy/docker/smoke-test-control-cred.sh

# deploy agent 真 Docker 冒烟（真实 docker + 真实 CLI；无 docker 时如实 UNKNOWN rc=2）。
docker-smoke-deploy-agent:
	bash deploy/docker/smoke-test-deploy-agent.sh

clean:
	rm -f $(BIN)
	rm -rf dist
	go clean -testcache

# 只清 Go 测试缓存（Colab/CI 磁盘紧张时用）。
clean-testcache:
	go clean -testcache
