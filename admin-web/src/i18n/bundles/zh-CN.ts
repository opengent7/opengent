import agentEval from "../locales/zh-CN/agentEval.json";
import agents from "../locales/zh-CN/agents.json";
import apiTokens from "../locales/zh-CN/apiTokens.json";
import audit from "../locales/zh-CN/audit.json";
import auth from "../locales/zh-CN/auth.json";
import breakGlass from "../locales/zh-CN/breakGlass.json";
import capabilities from "../locales/zh-CN/capabilities.json";
import common from "../locales/zh-CN/common.json";
import config from "../locales/zh-CN/config.json";
import customImages from "../locales/zh-CN/customImages.json";
import dashboard from "../locales/zh-CN/dashboard.json";
import gatewaySwitches from "../locales/zh-CN/gatewaySwitches.json";
import instances from "../locales/zh-CN/instances.json";
import llmUsage from "../locales/zh-CN/llmUsage.json";
import machines from "../locales/zh-CN/machines.json";
import modelGateway from "../locales/zh-CN/modelGateway.json";
import modelKeys from "../locales/zh-CN/modelKeys.json";
import nav from "../locales/zh-CN/nav.json";
import platform from "../locales/zh-CN/platform.json";
import projects from "../locales/zh-CN/projects.json";
import sandboxSwitches from "../locales/zh-CN/sandboxSwitches.json";
import serviceAccounts from "../locales/zh-CN/serviceAccounts.json";
import settings from "../locales/zh-CN/settings.json";
import shell from "../locales/zh-CN/shell.json";
import status from "../locales/zh-CN/status.json";
import usage from "../locales/zh-CN/usage.json";
import users from "../locales/zh-CN/users.json";
import visibilitySwitches from "../locales/zh-CN/visibilitySwitches.json";
import type { LocaleMessages } from "./namespaces";

/** 中文单包全量命名空间：首屏与切换语言时一次拉取并立即注册，避免路由切换暴露原始 i18n key。 */
const zhCNMessages: LocaleMessages = {
  agentEval,
  agents,
  apiTokens,
  audit,
  auth,
  breakGlass,
  capabilities,
  common,
  config,
  customImages,
  dashboard,
  gatewaySwitches,
  instances,
  llmUsage,
  machines,
  modelGateway,
  modelKeys,
  nav,
  platform,
  projects,
  sandboxSwitches,
  serviceAccounts,
  settings,
  shell,
  status,
  usage,
  users,
  visibilitySwitches,
};

export default zhCNMessages;
