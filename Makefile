SHELL := /bin/bash

# GNU Make 4.4 会为 $(shell ...) 构造导出环境。首次调用前先保护原样传递的参数。
unexport RUNTIME_BUILD_ARGS
ifneq ($(origin FACTORY_ARGS),undefined)
override FACTORY_ARGS := $(value FACTORY_ARGS)
export FACTORY_ARGS
FACTORY_ARGS_FLAG := --args-from-env FACTORY_ARGS
else
FACTORY_ARGS_FLAG :=
endif
ifneq ($(origin FACTORY_LEDGER_DIR),undefined)
override FACTORY_LEDGER_DIR := $(value FACTORY_LEDGER_DIR)
export FACTORY_LEDGER_DIR
FACTORY_LEDGER_FLAG := --ledger-dir "$$FACTORY_LEDGER_DIR"
else
FACTORY_LEDGER_FLAG :=
endif

SERVER_DIR := server
COMPOSE := docker compose -f deploy/compose/docker-compose.yml --env-file deploy/compose/.env
COMPONENTS := server gateway node operator runtime-agent og-init egress relay
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X github.com/opengent7/opengent/server/internal/version.Version=$(VERSION) \
           -X github.com/opengent7/opengent/server/internal/version.Commit=$(shell git rev-parse --short HEAD 2>/dev/null || echo none)

.PHONY: help api-compat dev deps down admin-password node-up build ogctl image-binaries platform-images publish-plan publish-changed gen migrate test test-race test-int fuzz vuln e2e e2e-m1a e2e-m1b e2e-m2 e2e-m3 e2e-m4 sdk pr-prep t3-runtime t3-publish t3-ensure t3-fetch t3code-sdk check-t3-sync sdk-go sdk-python sdk-contract offline-bundle lint fmt factory-check factory-plan factory-migrate factory-report factory-schedule-plan harness-fast harness-preflight harness-inventory harness-changed harness-int eval-fleet eval-fleet-test runtime-image runtime-image-push runtime-image-multiarch

HAS_NODE := $(shell command -v node 2>/dev/null)

# 默认走 server/go.mod tool；CI 覆盖为预编译二进制（scripts/ci/install-go-tools.sh）。
OAPI_CODEGEN ?= go tool oapi-codegen
SQLC ?= go tool sqlc
BUF ?= go tool buf
CONTROLLER_GEN ?= go tool controller-gen
# 固定版本 go run 而非写入 go.mod tool，避免 MVS 抬高 server 的 golang.org/x/* 依赖。
GOVULNCHECK ?= go run golang.org/x/vuln/cmd/govulncheck@v1.10.0
FACTORYCTL ?= go run ./internal/tools/factoryctl
FUZZTIME ?= 20s

# T3_ARTIFACT=no-t3-artifact 时不带用户 Web。
T3_ARTIFACT ?= registry.cn-hangzhou.aliyuncs.com/opengent/t3code:$(shell git ls-tree HEAD t3code | awk '{print substr($$3, 1, 10)}')

help: ## 列出全部 Make 目标及说明
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / {printf "  \033[36m%-26s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

dev: ## 构建并启动单机部署：PostgreSQL、Mailpit、本地镜像仓库、控制面、Gateway（http://localhost:8080）
	@test -f deploy/compose/.env || { echo "请先复制 deploy/compose/.env.example 为 deploy/compose/.env 并填写密钥"; exit 1; }
	T3_ARTIFACT=$(T3_ARTIFACT) $(COMPOSE) up -d --build --wait postgres mailpit registry server gateway

deps: ## 只启动 PostgreSQL 与 Mailpit（本地 go run 控制面时使用）
	@test -f deploy/compose/.env || { echo "请先复制 deploy/compose/.env.example 为 deploy/compose/.env"; exit 1; }
	$(COMPOSE) up -d --wait postgres mailpit

down: ## 停止单机部署（保留数据卷；彻底清理用 docker compose down -v）
	$(COMPOSE) --profile node down

admin-password: ## 显示首次启动生成的超级管理员初始密码（首次登录后必须修改）
	@$(COMPOSE) cp server:/var/lib/opengent/initial-admin-password - | tar -xO

node-up: ## 注册并启动同机 Node Agent（ARGS 取自控制台生成的安装命令）
	@test -n "$(ARGS)" || { echo "用法：make node-up ARGS='--enroll HOST:PORT --hub HOST:PORT --server-name NAME --ca-fingerprint HEX' TOKEN_FILE=/安全路径/node.token"; exit 1; }
	@test -r "$(TOKEN_FILE)" || { echo "TOKEN_FILE 必须指向只供当前用户读取的注册令牌文件"; exit 1; }
	$(COMPOSE) --profile node build node egress
	$(COMPOSE) --profile node run --rm -T --no-deps node register --state-dir /var/lib/opengent-node --token-stdin $(ARGS) < "$(TOKEN_FILE)"
	$(COMPOSE) --profile node up -d node

build: ## 构建全部 Go 组件到 bin/
	@mkdir -p bin
	cd $(SERVER_DIR) && go build -ldflags "$(LDFLAGS)" -o ../bin/ $(addprefix ./cmd/,$(COMPONENTS))

ogctl: ## 单独构建运维命令行工具 bin/ogctl
	@mkdir -p bin
	cd $(SERVER_DIR) && go build -ldflags "$(LDFLAGS)" -o ../bin/ogctl ./cmd/ogctl

IMAGE_TARGETS ?=
image-binaries: ## 交叉编译平台镜像的 Go 可执行文件到 .build/images（IMAGE_ARCHS 默认 amd64 arm64；可传 IMAGE_TARGETS="gateway" 按需编译）
	VERSION=$(VERSION) ./scripts/build-image-binaries.sh $(if $(IMAGE_TARGETS),--targets "$(IMAGE_TARGETS)") $(IMAGE_ARCHS)

comma := ,
IMAGE_NAMESPACE ?= registry.cn-hangzhou.aliyuncs.com/opengent
IMAGE_PLATFORMS ?= linux/amd64,linux/arm64
TARGETS ?=
platform-images: ## 宿主机交叉编译双架构 Go 二进制并 bake 平台组件镜像（默认全部 6 个；可传 TARGETS="gateway" 或 TARGETS="server gateway" 按需构建；推送加 PUSH=1）
	VERSION=$(VERSION) COMMIT=$(shell git rev-parse HEAD 2>/dev/null || echo none) ./scripts/build-image-binaries.sh $(if $(TARGETS),--targets "$(TARGETS)") $(subst linux/,,$(subst $(comma), ,$(IMAGE_PLATFORMS)))
	VERSION=$(VERSION) COMMIT=$(shell git rev-parse HEAD 2>/dev/null || echo none) NAMESPACE=$(IMAGE_NAMESPACE) PLATFORMS=$(IMAGE_PLATFORMS) \
		T3_ARTIFACT=$(if $(TARGETS),$(if $(filter gateway gateway-plugins,$(subst $(comma), ,$(TARGETS))),$(T3_ARTIFACT),no-t3-artifact),$(T3_ARTIFACT)) \
		docker buildx bake -f deploy/docker/docker-bake.hcl $(if $(filter 1,$(PUSH)),--push) $(subst $(comma), ,$(TARGETS))

BASE ?=
HEAD ?= HEAD
TAG_LATEST ?=
ALIAS_FROM ?=
SKIP_RUNTIME ?=
SKIP_T3 ?=
CHARTS ?=
ALLOW_DIRTY ?=
INCLUDE_UNTRACKED ?=
publish-plan: ## 预览按改动范围推导的增量发布目标与触发文件（可选 BASE=<ref> TARGETS=... INCLUDE_UNTRACKED=1）
	./scripts/detect-publish-targets.sh $(if $(BASE),--base "$(BASE)") --head "$(HEAD)" $(if $(TARGETS),--targets "$(TARGETS)") $(if $(filter 1,$(INCLUDE_UNTRACKED)),--include-untracked)

publish-changed: ## 按改动范围增量构建/发布受影响组件（默认仅验证；PUSH=1 推送，TAG_LATEST=1 更新改动组件 latest，ALIAS_FROM=<tag> 服务端零上传别称未改动组件，DRY_RUN=1 预览）
	@RUNTIME_BUILD_ARGS='$(subst ','\'',$(value RUNTIME_BUILD_ARGS))' \
		IMAGE_NAMESPACE="$(IMAGE_NAMESPACE)" IMAGE_PLATFORMS="$(IMAGE_PLATFORMS)" ./scripts/publish-changed.sh \
		$(if $(filter-out file default,$(origin VERSION)),--version "$(VERSION)") \
		$(if $(BASE),--base "$(BASE)") --head "$(HEAD)" $(if $(TARGETS),--targets "$(TARGETS)") \
		$(if $(filter 1,$(PUSH)),--push) $(if $(filter 1,$(TAG_LATEST)),--tag-latest) \
		$(if $(ALIAS_FROM),--alias-from "$(ALIAS_FROM)") $(if $(filter 1,$(SKIP_RUNTIME)),--skip-runtime) \
		$(if $(filter 1,$(SKIP_T3)),--skip-t3) $(if $(filter 1,$(UPDATE_BOOTSTRAP)),--update-bootstrap) \
		$(if $(filter 1,$(REGISTER)),--register) $(if $(filter 1,$(NO_AUTO_VERIFY)),--no-auto-verify) \
		$(if $(OGCTL_TOKEN_FILE),--token-file "$(OGCTL_TOKEN_FILE)") $(if $(RUNTIME_BUILDER),--builder "$(RUNTIME_BUILDER)") \
		$(if $(filter 1,$(CHARTS)),--charts) $(if $(filter 1,$(ALLOW_DIRTY)),--allow-dirty) $(if $(filter 1,$(DRY_RUN)),--dry-run)

ifneq ($(HAS_NODE),)
gen: ## oapi-codegen + sqlc + buf + controller-gen（K8s CRD）+ 模型网关插件摘要 + 配置参考（server/internal/config/REFERENCE.md）并行 DAG 生成；有 pnpm/uv 时同时生成 TypeScript/Python SDK（传 SERIAL=1 退回串行，无 Node 时自动退回串行）
	@DRY_RUN='$(subst ','\'',$(DRY_RUN))' SERIAL='$(subst ','\'',$(SERIAL))' JOBS='$(subst ','\'',$(JOBS))' \
		OAPI_CODEGEN='$(subst ','\'',$(OAPI_CODEGEN))' SQLC='$(subst ','\'',$(SQLC))' BUF='$(subst ','\'',$(BUF))' CONTROLLER_GEN='$(subst ','\'',$(CONTROLLER_GEN))' \
		node scripts/run-parallel-tasks.mjs gen
else
gen: ## oapi-codegen + sqlc + buf + controller-gen（K8s CRD）+ 模型网关插件摘要 + 配置参考（server/internal/config/REFERENCE.md）生成；有 pnpm/uv 时同时生成 TypeScript/Python SDK
	cd $(SERVER_DIR) && go run ./internal/tools/specrewrite api/openapi.yaml .build/openapi.server.yaml
	cd $(SERVER_DIR) && $(OAPI_CODEGEN) -config api/oapi-codegen.yaml .build/openapi.server.yaml
	cd $(SERVER_DIR) && go run ./internal/tools/httpopsgen api/openapi.yaml internal/http/operations_gen.go
	cd $(SERVER_DIR) && go test ./cmd/ogctl -run '^TestOpsCatalogGen$$' -update
	cd $(SERVER_DIR) && $(OAPI_CODEGEN) -config ../sdk/go/oapi-codegen.yaml api/openapi.yaml
	cd $(SERVER_DIR) && go run ./internal/tools/gensdk api/openapi.yaml ../sdk/go
	cd $(SERVER_DIR) && $(SQLC) generate
	cd $(SERVER_DIR)/proto && $(BUF) lint && $(BUF) generate
	cd $(SERVER_DIR) && go run ./internal/tools/mgdigest internal/modelgateway/catalog/digests_gen.go
	cd $(SERVER_DIR) && go run ./internal/tools/modelmetagen internal/modelgateway/modelmeta/bundled/api.json.gz internal/modelgateway/modelmeta/bundled/catalog.bin.gz
	cd $(SERVER_DIR) && go test ./internal/config -run '^TestReference$$' -update
	cd $(SERVER_DIR) && $(CONTROLLER_GEN) object paths=./internal/provider/k8s/api/... crd paths=./internal/provider/k8s/api/... output:crd:dir=./internal/provider/k8s/crd
	cp $(SERVER_DIR)/internal/provider/k8s/crd/*.yaml deploy/helm/opengent-operator/crds/
	@if command -v pnpm >/dev/null 2>&1; then pnpm -C sdk/typescript gen; else echo "pnpm 不可用，跳过 TypeScript SDK 生成"; fi
	@if command -v uv >/dev/null 2>&1; then cd sdk/python && uv run --frozen python scripts/generate.py; else echo "uv 不可用，跳过 Python SDK 生成"; fi
endif

# 基线取最新 v* 标签（不要求祖先关系，适配 CI 浅克隆）。
API_BASE ?= $(shell git tag --list 'v*' --sort=-v:refname | head -1)

api-compat: ## 检查 API_BASE（默认最近的 v* 发布标签）中已发布的 operationId 没有被删除、改名或改变方法与路径
	@if [ -z "$(API_BASE)" ]; then echo "没有 v* 发布标签，跳过 api-compat"; exit 0; fi; \
	mkdir -p $(SERVER_DIR)/.build && git show "$(API_BASE):server/api/openapi.yaml" > $(SERVER_DIR)/.build/openapi.base.yaml && \
	echo "api-compat: base $(API_BASE)" && cd $(SERVER_DIR) && go run ./internal/tools/apicompat .build/openapi.base.yaml api/openapi.yaml

migrate: ## goose up（数据库连接串取自 OPENGENT_DATABASE__URL）
	@test -n "$$OPENGENT_DATABASE__URL" || { echo "请设置 OPENGENT_DATABASE__URL"; exit 1; }
	cd $(SERVER_DIR) && go tool goose -dir internal/store/migrations postgres "$$OPENGENT_DATABASE__URL" up

# CI 的 server 任务不装 Node，有 pnpm 时顺带检查 admin-web。
WEB := @if command -v pnpm >/dev/null 2>&1; then pnpm -C admin-web
NO_PNPM := ; else echo "pnpm 不可用，跳过 admin-web"; fi

ifneq ($(HAS_NODE),)
test: ## 并行单元测试：go test（server + sdk/go）+ sdk/python + admin-web vp test + dependency-security（传 SERIAL=1 退回串行，无 Node 时自动退回串行）
	@DRY_RUN='$(subst ','\'',$(DRY_RUN))' SERIAL='$(subst ','\'',$(SERIAL))' JOBS='$(subst ','\'',$(JOBS))' \
		node scripts/run-parallel-tasks.mjs test
else
test: ## 单元测试：go test（server + sdk/go）+ sdk/python + admin-web vp test
	cd $(SERVER_DIR) && go test ./...
	cd sdk/go && go test ./...
	@if command -v uv >/dev/null 2>&1; then cd sdk/python && uv run --frozen pytest -q; else echo "uv 不可用，跳过 sdk/python"; fi
	$(WEB) test && pnpm test:dependency-security $(NO_PNPM)
endif

# factoryctl 的账本回归在 -race 下整包耗时超过 Go 默认的 10 分钟。
TEST_RACE_TIMEOUT ?= 25m

ifneq ($(HAS_NODE),)
test-race: ## 并行单元测试加竞态检测（go test -race，server 与 sdk/go；不含集成测试；传 SERIAL=1 退回串行）
	@DRY_RUN='$(subst ','\'',$(DRY_RUN))' SERIAL='$(subst ','\'',$(SERIAL))' JOBS='$(subst ','\'',$(JOBS))' \
		TEST_RACE_TIMEOUT='$(subst ','\'',$(TEST_RACE_TIMEOUT))' \
		node scripts/run-parallel-tasks.mjs test-race
else
test-race: ## 单元测试加竞态检测（go test -race，server 与 sdk/go；不含集成测试）
	cd $(SERVER_DIR) && go test -race -timeout $(TEST_RACE_TIMEOUT) ./...
	cd sdk/go && go test -race ./...
endif

.PHONY: test-factory-race
test-factory-race: ## 单独运行 factoryctl 竞态测试，使用与 server 全量测试相同的包超时
	cd $(SERVER_DIR) && go test -race -timeout $(TEST_RACE_TIMEOUT) ./internal/tools/factoryctl/...

fuzz: ## 模糊测试：server 中每个 Fuzz 目标各运行 FUZZTIME（默认 20s）；种子语料平时随 make test 运行
	./scripts/go-fuzz.sh $(FUZZTIME)

vuln: ## 已知漏洞检查：并行运行 govulncheck 扫描 server 与 sdk/go（只报告代码实际调用到的漏洞）
	@set -eu; \
	tmp=$$(mktemp -d); \
	trap 'rm -rf "$$tmp"' EXIT; \
	(cd $(SERVER_DIR) && $(GOVULNCHECK) ./...) >"$$tmp/server.log" 2>&1 & p1=$$!; \
	(cd sdk/go && $(GOVULNCHECK) ./...) >"$$tmp/sdk.log" 2>&1 & p2=$$!; \
	rc1=0; rc2=0; \
	wait "$$p1" || rc1=$$?; \
	wait "$$p2" || rc2=$$?; \
	cat "$$tmp/server.log"; \
	cat "$$tmp/sdk.log"; \
	if [ "$$rc1" -ne 0 ]; then exit "$$rc1"; fi; \
	exit "$$rc2"

TEST_INT_TIMEOUT ?= 45m
TEST_INT_SERIAL ?=
TEST_INT_PARALLEL ?=

test-int: ## 集成测试（单实例 tmpfs Postgres + 隔离库并发执行，Docker 网络相关包仍串行；TEST_INT_SERIAL=1 退回全量串行 -p 1）
	TEST_INT_TIMEOUT="$(TEST_INT_TIMEOUT)" TEST_INT_SERIAL="$(TEST_INT_SERIAL)" TEST_INT_PARALLEL="$(TEST_INT_PARALLEL)" ./scripts/test-int-local.sh

e2e-m1a: ## M1a 端到端流程：Compose 启动平台、注册本机为 Docker 机器、走完整流程并检查安全矩阵（需要 Docker）
	./scripts/e2e-m1a.sh

e2e-m1b: ## M1b 端到端流程：在 e2e-m1a 之上检查 Admin Web、作用域、出站规则与审批、伪造 SNI / Host、休眠唤醒，并对真实环境运行 Admin Web 走查（需要 Docker、Node.js 26 与 Playwright Chromium）
	E2E_M1B=1 ./scripts/e2e-m1a.sh

e2e-m3: ## M3 成员 Web 端到端检查（需要真实 E2E_RUNTIME_IMAGE、T3_ARTIFACT、Docker、Node.js 26 与 Playwright Chromium）
	E2E_M3=1 T3_ARTIFACT=$(T3_ARTIFACT) ./scripts/e2e-m1a.sh

e2e-m2: ## M2 端到端检查（E1）：K8s 集群（E2E_KUBECONTEXT，一次性集群）上的成员 Web、出站负向、快照 / 重建往返与休眠唤醒（需要真实 E2E_RUNTIME_IMAGE、T3_ARTIFACT、kubectl、helm、Node.js 26 与 Playwright Chromium）
	E2E_M2=1 E2E_M3=1 E2E_TARGET=k8s T3_ARTIFACT=$(T3_ARTIFACT) ./scripts/e2e-m1a.sh

e2e-m4: ## M4 端到端检查（SSH 目标）：E2E_SSH_HOST 上以 ssh 模式接入，成员 Web、出站负向、重建往返与休眠唤醒（需要 E2E_K8S_PLATFORM_HOST、真实 E2E_RUNTIME_IMAGE、T3_ARTIFACT、Node.js 26 与 Playwright Chromium）；回收与归档由集成测试 TestInstanceReclaim / TestInstanceArchiveAndTransfer 覆盖
	E2E_M2=1 E2E_M3=1 E2E_TARGET=ssh T3_ARTIFACT=$(T3_ARTIFACT) ./scripts/e2e-m1a.sh

sdk-contract: ## 三种 SDK 的契约测试（M5 K4）：起一个 Compose 平台，准备租户与账号后运行 sdk/testdata 中的用例（需要 Docker、Go、pnpm 与 uv）
	E2E_SDK_ONLY=1 ./scripts/e2e-m1a.sh

offline-bundle: ## 离线部署包（M5 D1）：VERSION=v… RUNTIME_IMAGE=<带 digest 的镜像> [ARCH=amd64] [BUNDLE_ARGS=--build]，产物在 dist/offline
	./scripts/build-offline-bundle.sh --version $(VERSION) --runtime-image $(RUNTIME_IMAGE) --arch $(or $(ARCH),amd64) $(BUNDLE_ARGS)

e2e: ## admin-web Playwright 用例（首次运行前执行 pnpm -C admin-web exec playwright install chromium）
	pnpm -C admin-web e2e

ifneq ($(HAS_NODE),)
sdk: ## 并行生成并检查三种 SDK：类型检查、lint、单元测试、构建（传 SERIAL=1 退回串行，无 Node 时自动退回串行）
	@DRY_RUN='$(subst ','\'',$(DRY_RUN))' SERIAL='$(subst ','\'',$(SERIAL))' JOBS='$(subst ','\'',$(JOBS))' \
		node scripts/run-parallel-tasks.mjs sdk
else
sdk: ## 生成并检查三种 SDK：类型检查、lint、单元测试、构建
	$(MAKE) sdk-go
	$(MAKE) sdk-python
	pnpm install --frozen-lockfile
	pnpm -C sdk/typescript gen
	pnpm -C sdk/typescript typecheck
	pnpm -C sdk/typescript lint
	pnpm -C sdk/typescript test
	pnpm -C sdk/typescript build
endif

sdk-go: ## Go SDK：vet、golangci-lint（沿用 server 的配置）、注释守卫、单元测试；设置 OPENGENT_CONTRACT_STATE 时运行契约测试
	cd $(SERVER_DIR) && go build -o .build/golangci-lint github.com/golangci/golangci-lint/v2/cmd/golangci-lint
	cd $(SERVER_DIR) && go run ./internal/tools/commentlint ../sdk/go
	cd sdk/go && go vet ./... && ../../$(SERVER_DIR)/.build/golangci-lint run --config ../../$(SERVER_DIR)/.golangci.yml ./... && go test ./...

sdk-python: ## Python SDK：ruff、pyright、注释守卫、pytest（Python 3.10）；设置 OPENGENT_CONTRACT_STATE 时运行契约测试
	@if command -v node >/dev/null 2>&1; then node scripts/check-comments.mjs sdk/python; fi
	cd sdk/python && uv sync --frozen --python 3.10 && uv run ruff check && uv run ruff format --check && uv run pyright && uv run pytest -q

ifneq ($(HAS_NODE),)
lint: ## 并行静态检查：golangci-lint + 注释守卫 + admin-web 类型检查/lint/格式/i18n + 文档链接 + Software Factory 规范校验（装有 actionlint 时一并检查工作流；传 SERIAL=1 退回串行，无 Node 时自动退回串行）
	@DRY_RUN='$(subst ','\'',$(DRY_RUN))' SERIAL='$(subst ','\'',$(SERIAL))' JOBS='$(subst ','\'',$(JOBS))' \
		FACTORYCTL='$(subst ','\'',$(FACTORYCTL))' \
		node scripts/run-parallel-tasks.mjs lint
else
lint: ## 静态检查：golangci-lint + 注释守卫 + admin-web 类型检查、vp lint、格式检查与 i18n 键一致性 + 文档链接 + Software Factory 规范校验（装有 actionlint 时一并检查工作流）
	cd $(SERVER_DIR) && go tool golangci-lint run ./...
	cd $(SERVER_DIR) && go run ./internal/tools/commentlint . ../sdk/go
	$(WEB) typecheck && pnpm -C admin-web lint && pnpm -C admin-web fmt:check $(NO_PNPM)
	@if command -v node >/dev/null 2>&1; then \
		if [ -d admin-web/node_modules/typescript ]; then node scripts/check-comments.mjs admin-web sdk/typescript sdk/python; else node scripts/check-comments.mjs sdk/python; fi; \
		node scripts/check-doc-links.mjs; \
	else echo "node 不可用，跳过注释与文档链接检查"; fi
	$(MAKE) factory-check
	@if command -v actionlint >/dev/null 2>&1; then actionlint .github/workflows/*.yml; fi
endif

fmt: ## 格式化：gofumpt / goimports + vp fmt
	cd $(SERVER_DIR) && go tool golangci-lint fmt ./...
	$(WEB) fmt $(NO_PNPM)

factory-check: ## 校验统一 Software Factory 规范（.factory/factory.yaml、Open Factory Spec v0.1 Schema、图连通性与扩展契约）
	@cd $(SERVER_DIR) && $(FACTORYCTL) check --repo .. $(FACTORY_ARGS_FLAG)

factory-plan: ## 渲染并查看指定入口阶段的 Factory 执行计划（默认 triage；可传 FACTORY_ARGS="--entry measure" 或 "--entry sync"）
	@cd $(SERVER_DIR) && $(FACTORYCTL) plan --repo .. $(FACTORY_ARGS_FLAG)

factory-migrate: ## 将 V1 账本幂等迁移至 V2（默认 ~/.opengent/factory-self-improvement；可传 FACTORY_LEDGER_DIR=/path 与 FACTORY_ARGS="--dry-run"）
	@cd $(SERVER_DIR) && $(FACTORYCTL) migrate-v1 --repo .. $(FACTORY_LEDGER_FLAG) $(FACTORY_ARGS_FLAG)

factory-report: ## 汇总 V2 账本的滚动窗口指标与自动改进门控（默认 ~/.opengent/factory-self-improvement；可传 FACTORY_LEDGER_DIR=/path 与 FACTORY_ARGS="--format json"）
	@cd $(SERVER_DIR) && $(FACTORYCTL) report --repo .. $(FACTORY_LEDGER_FLAG) $(FACTORY_ARGS_FLAG)

factory-schedule-plan: ## 比对 .factory/automations 与本地定时任务定义，输出无漂移同步计划（可传 FACTORY_ARGS="--current /path/to/tasks.json"）
	@cd $(SERVER_DIR) && $(FACTORYCTL) schedule-plan --repo .. $(FACTORY_ARGS_FLAG)

PROFILE ?= security
harness-fast: ## 离线快速验证门禁（文档、Skill 符号链接、Go 核心守卫、migrations.sum 不可变与 Gateway 凭据对等；可选 BASE=<ref>）
	node scripts/harness-audit.mjs --mode fast $(if $(BASE),--base "$(BASE)") $(if $(filter 1,$(JSON)),--json)

harness-preflight: ## 按当前 git 变更执行快速内循环预检（变更 Go 包 lint/单测、OpenAPI/Go SDK 兼容、Admin Web 变更文件 lint/fmt + 4 项规范守卫与同目录单测、文档契约；支持 BASE=<ref> DRY_RUN=1 JSON=1）
	node scripts/harness-audit.mjs --mode preflight $(if $(BASE),--base "$(BASE)") $(if $(filter 1,$(DRY_RUN)),--dry-run) $(if $(filter 1,$(JSON)),--json)

EVAL_VARIANT ?= live
EVAL_MODEL ?= auto/claude-sonnet-5-5[1m]
EVAL_SAMPLES ?= 2
EVAL_CONCURRENCY ?= 6
EVAL_OUT ?= evals/fleet-failures/runs/$(EVAL_VARIANT)
eval-fleet-test: ## 运行 fleet-failures 评测打分器单元测试
	python3 evals/fleet-failures/test_grade.py

eval-fleet: ## 运行基于历史失败挖掘的 Claude Code 评测套件（可选 EVAL_VARIANT=live|baseline EVAL_MODEL=... EVAL_CASE=... EVAL_BASELINE=... EVAL_DRY_RUN=1）
	python3 evals/fleet-failures/run.py --variant "$(EVAL_VARIANT)" --model "$(EVAL_MODEL)" --samples "$(EVAL_SAMPLES)" --concurrency "$(EVAL_CONCURRENCY)" --out "$(EVAL_OUT)" $(if $(EVAL_CASE),--case "$(EVAL_CASE)") $(if $(EVAL_BASELINE),--baseline "$(EVAL_BASELINE)") $(if $(filter 1,$(EVAL_DRY_RUN)),--dry-run) $(if $(filter 1,$(EVAL_STRICT)),--strict)

harness-inventory: ## 输出 Code Track（L1–L6）与 Product Track（Runtime/Sandbox/Eval）双轨客观事实盘点（JSON=1 输出 JSON）
	node scripts/harness-audit.mjs --mode inventory $(if $(filter 1,$(JSON)),--json)

harness-changed: ## 按当前变更路由到受影响双轨不变量与建议内循环命令（可选 BASE=<ref> 一并做迁移 git diff 不可变检查）
	node scripts/harness-audit.mjs --mode changed $(if $(BASE),--base "$(BASE)") $(if $(filter 1,$(JSON)),--json)

harness-int: ## 按风险 Profile 运行白名单集成测试并校验 go test -json 终态（PROFILE=security|provider|recovery|runtime，DRY_RUN=1 预览）
	node scripts/harness-audit.mjs --mode int --profile "$(PROFILE)" $(if $(filter 1,$(DRY_RUN)),--dry-run) $(if $(filter 1,$(JSON)),--json)

harness-deadcode: ## 死代码增量诊断报告（Go deadcode + admin-web knip；仅周期巡检使用，不阻塞内循环）
	node scripts/deadcode-report.mjs $(if $(filter 1,$(STRICT)),--strict)

T3_FAST_ARGS ?=
t3-fast-check: ## t3code 子模块快速差分内循环检查（自动校准 Node 26/vp，校验格式、lint/tsgo、同目录单测与单文件 React Compiler；可传 T3_FAST_ARGS="--browser"）
	./scripts/t3code-fast-check.sh $(T3_FAST_ARGS)

t3-fast-fix: ## t3code 子模块一键原地格式化（vp fmt --write）并执行快速差分内循环检查（避免裸调 vp/pnpm 触发 PATH 或 Corepack 版本冲突）
	./scripts/t3code-fast-check.sh --fix $(T3_FAST_ARGS)

PR_PREP_ARGS ?=
pr-prep: ## 提交 PR 前一键快速准备：按改动范围跳过无关镜像构建，仅在 t3code 变更且远端缺失制品时单次构建推送 t3code:<rev>
	./scripts/pr-prep.sh $(PR_PREP_ARGS)

t3-runtime: ## 从 t3code 子模块单次原生构建双架构 Linux CLI 与用户 Web 归档（默认 all；本机单架构联调传 T3_PLATFORM=native）
	./scripts/build-t3-runtime.sh $(T3_PLATFORM)

t3-publish: ## 把 runtime/.build/t3-archive 中当前 t3code 提交的归档三层并发发布为制品镜像（已存在时自动跳过；强制重推传 T3_PUBLISH_OVERWRITE=1）
	./scripts/publish-t3-runtime.sh

t3-ensure: ## 确保远端已存在当前 t3code 提交的制品镜像（已存在则秒级跳过，缺失才构建并推送）
	./scripts/pr-prep.sh --ensure-t3 --skip-checks --allow-dirty

t3-fetch: ## 按主仓库记录的 t3code 提交拉取制品镜像，取出归档到 runtime/.build/t3-archive（CI 使用，不需要子模块访问权限）
	./scripts/fetch-t3-runtime.sh

t3code-sdk: ## 把 sdk/typescript 的构建产物同步到 t3code/packages/opengent-sdk（CHECK=1 只检查）
	./scripts/sync-t3code-sdk.sh $(if $(CHECK),--check,)

check-t3-sync: ## 校验 t3code 子模块干净、已推送、SDK 副本一致、主仓 gitlink 与 D-140 同步台账对齐且对应 t3code:<rev> 制品镜像已发布
	./scripts/t3code-preflight.sh --require-clean --require-pushed --require-sdk-sync --require-gitlink-match --require-sync-ledger --require-artifact

RUNTIME_IMAGE ?= opengent/runtime:$(VERSION)
RUNTIME_ARCH ?= $(shell docker version -f '{{.Server.Arch}}' 2>/dev/null || echo amd64)
# 额外 docker build 参数（如代理：--build-arg HTTPS_PROXY=http://host.docker.internal:6152）。
RUNTIME_BUILD_ARGS ?=
define runtime_binaries
	@mkdir -p runtime/.build/t3-archive
	@for a in $(1); do mkdir -p runtime/.build/linux-$$a && (cd $(SERVER_DIR) && CGO_ENABLED=0 GOOS=linux GOARCH=$$a go build -trimpath -ldflags "$(LDFLAGS) -s -w" -o ../runtime/.build/linux-$$a/ ./cmd/og-init ./cmd/runtime-agent) || exit 1; done
endef
runtime-image: ## 构建实例 Runtime 镜像（T3 + Codex + Claude Code + code-server + og-init + runtime-agent），一次一种架构（RUNTIME_ARCH）
	$(call runtime_binaries,$(RUNTIME_ARCH))
	RUNTIME_BUILD_ARGS='$(subst ','\'',$(value RUNTIME_BUILD_ARGS))' ./scripts/build-runtime-multiarch.sh --load --image "$(RUNTIME_IMAGE)" --runtime-version "$(VERSION)" --platforms "linux/$(RUNTIME_ARCH)" \
		$(if $(RUNTIME_BUILDER),--builder "$(RUNTIME_BUILDER)") $(if $(filter 1,$(DRY_RUN)),--dry-run)

RUNTIME_REGISTRY ?= localhost:$(or $(OPENGENT_REGISTRY_PORT),5000)
runtime-image-push: runtime-image ## 构建 Runtime 镜像并推送到本地仓库，输出固定 digest 的引用（用于登记 Runtime 版本）
ifneq ($(DRY_RUN),1)
	docker tag $(RUNTIME_IMAGE) $(RUNTIME_REGISTRY)/opengent/runtime:$(VERSION)
	docker push -q $(RUNTIME_REGISTRY)/opengent/runtime:$(VERSION) >/dev/null
	@docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' $(RUNTIME_REGISTRY)/opengent/runtime:$(VERSION) | grep '^$(RUNTIME_REGISTRY)/'
endif

# 需开启 containerd 镜像存储（如 OrbStack）或 docker-container buildx builder（RUNTIME_BUILDER）与双架构归档（make t3-fetch）；DRY_RUN=1 仅打印命令。
RUNTIME_PLATFORMS ?= linux/amd64,linux/arm64
RUNTIME_PUBLISH_IMAGE ?= registry.cn-hangzhou.aliyuncs.com/opengent/runtime:$(VERSION)
RUNTIME_BUILDER ?=
UPDATE_BOOTSTRAP ?=
REGISTER ?=
NO_AUTO_VERIFY ?=
OGCTL_TOKEN_FILE ?=
runtime-image-multiarch: ## buildx 构建 linux/amd64 + linux/arm64 Runtime 镜像；PUSH=1 推送到阿里云并输出 digest；UPDATE_BOOTSTRAP=1 同步回填 Helm/Compose 引导摘要；REGISTER=1 推送后经 ogctl 自动登记
	$(call runtime_binaries,$(subst linux/,,$(subst $(comma), ,$(RUNTIME_PLATFORMS))))
	RUNTIME_BUILD_ARGS='$(subst ','\'',$(value RUNTIME_BUILD_ARGS))' ./scripts/build-runtime-multiarch.sh --image "$(RUNTIME_PUBLISH_IMAGE)" --runtime-version "$(VERSION)" --platforms "$(RUNTIME_PLATFORMS)" \
		$(if $(RUNTIME_BUILDER),--builder "$(RUNTIME_BUILDER)") $(if $(filter 1,$(PUSH)),--push) \
		$(if $(filter 1,$(UPDATE_BOOTSTRAP)),--update-bootstrap) $(if $(filter 1,$(REGISTER)),--register) \
		$(if $(filter 1,$(NO_AUTO_VERIFY)),--no-auto-verify) $(if $(OGCTL_TOKEN_FILE),--token-file "$(OGCTL_TOKEN_FILE)") \
		$(if $(filter 1,$(DRY_RUN)),--dry-run)
