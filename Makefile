# OpenGent 统一命令入口，目标名约定见 AGENTS.md §8。
SHELL := /bin/bash
SERVER_DIR := server
COMPOSE := docker compose -f deploy/compose/docker-compose.yml --env-file deploy/compose/.env
COMPONENTS := server gateway node operator runtime-agent og-init egress
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X github.com/opengent7/opengent/server/internal/version.Version=$(VERSION) \
           -X github.com/opengent7/opengent/server/internal/version.Commit=$(shell git rev-parse --short HEAD 2>/dev/null || echo none)

.PHONY: dev down build gen migrate test test-int e2e sdk lint fmt

dev: ## 启动本地依赖（目前只有 PostgreSQL）
	@test -f deploy/compose/.env || { echo "请先复制 deploy/compose/.env.example 为 deploy/compose/.env"; exit 1; }
	$(COMPOSE) up -d --wait

down: ## 停止本地依赖
	$(COMPOSE) down

build: ## 构建全部 Go 组件到 bin/
	@mkdir -p bin
	@for c in $(COMPONENTS); do (cd $(SERVER_DIR) && go build -ldflags "$(LDFLAGS)" -o ../bin/$$c ./cmd/$$c) || exit 1; done

gen: ## oapi-codegen + sqlc + buf + SDK 生成
	@echo "gen：尚未实现（M1a 任务中接入 oapi-codegen 与 sqlc）"; exit 1

migrate: ## goose up
	@echo "migrate：尚未实现（M1a 任务中接入 goose）"; exit 1

test: ## 单元测试
	cd $(SERVER_DIR) && go test ./...

test-int: ## 集成测试（testcontainers）
	cd $(SERVER_DIR) && go test -tags=integration ./...

e2e: ## admin-web Playwright 用例
	@echo "e2e：尚未实现（admin-web 建立后接入）"; exit 1

sdk: ## 生成并测试三种 SDK
	@echo "sdk：尚未实现（P1，M5）"; exit 1

lint: ## 静态检查
	cd $(SERVER_DIR) && test -z "$$(gofmt -l .)" && go vet ./...

fmt: ## 格式化
	cd $(SERVER_DIR) && gofmt -w .
