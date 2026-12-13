import agentEval from "../locales/en-US/agentEval.json";
import agents from "../locales/en-US/agents.json";
import apiTokens from "../locales/en-US/apiTokens.json";
import audit from "../locales/en-US/audit.json";
import auth from "../locales/en-US/auth.json";
import breakGlass from "../locales/en-US/breakGlass.json";
import capabilities from "../locales/en-US/capabilities.json";
import common from "../locales/en-US/common.json";
import config from "../locales/en-US/config.json";
import customImages from "../locales/en-US/customImages.json";
import dashboard from "../locales/en-US/dashboard.json";
import gatewaySwitches from "../locales/en-US/gatewaySwitches.json";
import instances from "../locales/en-US/instances.json";
import llmUsage from "../locales/en-US/llmUsage.json";
import machines from "../locales/en-US/machines.json";
import modelGateway from "../locales/en-US/modelGateway.json";
import modelKeys from "../locales/en-US/modelKeys.json";
import nav from "../locales/en-US/nav.json";
import platform from "../locales/en-US/platform.json";
import projects from "../locales/en-US/projects.json";
import sandboxSwitches from "../locales/en-US/sandboxSwitches.json";
import serviceAccounts from "../locales/en-US/serviceAccounts.json";
import settings from "../locales/en-US/settings.json";
import shell from "../locales/en-US/shell.json";
import status from "../locales/en-US/status.json";
import usage from "../locales/en-US/usage.json";
import users from "../locales/en-US/users.json";
import visibilitySwitches from "../locales/en-US/visibilitySwitches.json";
import type { LocaleMessages } from "./namespaces";

/** Single-chunk English bundle containing all namespaces so route changes never flash raw i18n keys. */
const enUSMessages: LocaleMessages = {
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

export default enUSMessages;
