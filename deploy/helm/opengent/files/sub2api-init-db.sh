#!/bin/sh
# 为可选的 Sub2API（Compose profile sub2api、Helm sub2api.enabled）在平台 PostgreSQL 实例上建立专用登录角色与专用数据库（幂等，可重复执行）。
#
# Sub2API 0.2.16 的迁移写死了 public schema（information_schema 检查 table_schema = 'public'、to_regclass('public.…')、
# CREATE FUNCTION public.…，迁移执行器的 tableExists 也只查 public），不能放进平台库的独立 schema；因此放在同一
# PostgreSQL 实例上的独立数据库中，平台库（表、RLS、opengent_app 角色）不做任何改动。
# 以平台库的所有者（Compose 中为 POSTGRES_USER，超级用户）连接执行；连接参数取 PGHOST / PGUSER / PGPASSWORD / PGDATABASE。
set -eu

: "${SUB2API_DB_PASSWORD:?OPENGENT_SUB2API_DB_PASSWORD is required}"
# Compose 把 sub2api 与 sub2api-redis 的必填项也传进来检查（SUB2API_REQUIRED_*）；Helm 不传，由 Chart 生成。
for v in REDIS_PASSWORD ADMIN_PASSWORD JWT_SECRET; do
  if env | grep -q "^SUB2API_REQUIRED_$v=" && [ -z "$(printenv "SUB2API_REQUIRED_$v")" ]; then
    echo "OPENGENT_SUB2API_$v is required" >&2
    exit 1
  fi
done
SUB2API_DB_USER="${SUB2API_DB_USER:-sub2api}"
SUB2API_DB_NAME="${SUB2API_DB_NAME:-sub2api}"

# 平台 PostgreSQL 可能还在启动（Helm 的 init 容器与数据库 Pod 同时启动），最多等 5 分钟。
i=0
until pg_isready -q; do
  i=$((i + 1))
  [ "$i" -le 150 ] || { echo "PostgreSQL at $PGHOST is not ready" >&2; exit 1; }
  sleep 2
done

psql -v ON_ERROR_STOP=1 -q \
  -v role="$SUB2API_DB_USER" -v db="$SUB2API_DB_NAME" -v pw="$SUB2API_DB_PASSWORD" <<'SQL'
-- 专用角色：可登录，但不是超级用户，不能建库、建角色，也不继承其他角色（不能 SET ROLE opengent_app）。
SELECT format('CREATE ROLE %I LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS', :'role')
WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = :'role') \gexec
SELECT format('ALTER ROLE %I WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS PASSWORD %L',
              :'role', :'pw') \gexec
-- 专用数据库，所有者为专用角色（Sub2API 的迁移在其中建表，CREATE EXTENSION pg_trgm 是受信任扩展，所有者即可创建）。
SELECT format('CREATE DATABASE %I OWNER %I', :'db', :'role')
WHERE NOT EXISTS (SELECT 1 FROM pg_database WHERE datname = :'db') \gexec
SELECT format('REVOKE ALL ON DATABASE %I FROM PUBLIC', :'db') \gexec
SELECT format('GRANT CONNECT, TEMPORARY ON DATABASE %I TO %I', :'db', :'role') \gexec
SQL

echo "sub2api database ready: role=$SUB2API_DB_USER database=$SUB2API_DB_NAME"
