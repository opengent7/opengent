import "i18next";

import type agentEval from "./locales/zh-CN/agentEval.json";
import type agents from "./locales/zh-CN/agents.json";
import type apiTokens from "./locales/zh-CN/apiTokens.json";
import type audit from "./locales/zh-CN/audit.json";
import type auth from "./locales/zh-CN/auth.json";
import type breakGlass from "./locales/zh-CN/breakGlass.json";
import type capabilities from "./locales/zh-CN/capabilities.json";
import type common from "./locales/zh-CN/common.json";
import type config from "./locales/zh-CN/config.json";
import type customImages from "./locales/zh-CN/customImages.json";
import type dashboard from "./locales/zh-CN/dashboard.json";
import type gatewaySwitches from "./locales/zh-CN/gatewaySwitches.json";
import type instances from "./locales/zh-CN/instances.json";
import type llmUsage from "./locales/zh-CN/llmUsage.json";
import type machines from "./locales/zh-CN/machines.json";
import type modelGateway from "./locales/zh-CN/modelGateway.json";
import type modelKeys from "./locales/zh-CN/modelKeys.json";
import type nav from "./locales/zh-CN/nav.json";
import type platform from "./locales/zh-CN/platform.json";
import type projects from "./locales/zh-CN/projects.json";
import type sandboxSwitches from "./locales/zh-CN/sandboxSwitches.json";
import type serviceAccounts from "./locales/zh-CN/serviceAccounts.json";
import type settings from "./locales/zh-CN/settings.json";
import type shell from "./locales/zh-CN/shell.json";
import type status from "./locales/zh-CN/status.json";
import type usage from "./locales/zh-CN/usage.json";
import type users from "./locales/zh-CN/users.json";
import type visibilitySwitches from "./locales/zh-CN/visibilitySwitches.json";

declare module "i18next" {
  interface CustomTypeOptions {
    defaultNS: "common";
    resources: {
      agentEval: typeof agentEval;
      agents: typeof agents;
      apiTokens: typeof apiTokens;
      audit: typeof audit;
      auth: typeof auth;
      breakGlass: typeof breakGlass;
      capabilities: typeof capabilities;
      common: typeof common;
      config: typeof config;
      customImages: typeof customImages;
      dashboard: typeof dashboard;
      gatewaySwitches: typeof gatewaySwitches;
      instances: typeof instances;
      llmUsage: typeof llmUsage;
      machines: typeof machines;
      modelGateway: typeof modelGateway;
      modelKeys: typeof modelKeys;
      nav: typeof nav;
      platform: typeof platform;
      projects: typeof projects;
      sandboxSwitches: typeof sandboxSwitches;
      serviceAccounts: typeof serviceAccounts;
      settings: typeof settings;
      shell: typeof shell;
      status: typeof status;
      usage: typeof usage;
      users: typeof users;
      visibilitySwitches: typeof visibilitySwitches;
    };
  }
}
