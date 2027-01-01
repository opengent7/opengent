// 由 scripts/gen-operations.mjs 根据 server/api/openapi.yaml 生成，不要手改。

export const operations = {
  agentEval: {
    approveEvalRecordedFixture: {
      method: "post",
      path: "/eval/fixtures/{fixture}:approve",
      operationId: "approveEvalRecordedFixture",
    },
    claimEvalTrial: {
      method: "post",
      path: "/eval/runs/{run}/trials",
      operationId: "claimEvalTrial",
    },
    completeEvalTrial: {
      method: "post",
      path: "/eval/trials/{trial}:complete",
      operationId: "completeEvalTrial",
    },
    createEvalRecordedFixture: {
      method: "post",
      path: "/eval/suites/{suite}/fixtures",
      operationId: "createEvalRecordedFixture",
    },
    createEvalSuite: { method: "post", path: "/eval/suites", operationId: "createEvalSuite" },
    driveEvalTrial: {
      method: "post",
      path: "/eval/trials/{trial}:drive",
      operationId: "driveEvalTrial",
    },
    finishEvalRun: {
      method: "post",
      path: "/eval/runs/{run}:finish",
      operationId: "finishEvalRun",
    },
    getEvalRun: { method: "get", path: "/eval/runs/{run}", operationId: "getEvalRun" },
    getEvalSuite: { method: "get", path: "/eval/suites/{suite}", operationId: "getEvalSuite" },
    getEvalTrial: { method: "get", path: "/eval/trials/{trial}", operationId: "getEvalTrial" },
    listEvalRecordedFixtures: {
      method: "get",
      path: "/eval/suites/{suite}/fixtures",
      operationId: "listEvalRecordedFixtures",
    },
    listEvalRuns: { method: "get", path: "/eval/suites/{suite}/runs", operationId: "listEvalRuns" },
    listEvalSuites: { method: "get", path: "/eval/suites", operationId: "listEvalSuites" },
    listEvalTrialPayloads: {
      method: "get",
      path: "/eval/trials/{trial}/payloads",
      operationId: "listEvalTrialPayloads",
    },
    setEvalSuiteCapture: {
      method: "put",
      path: "/eval/suites/{suite}/capture",
      operationId: "setEvalSuiteCapture",
    },
    startEvalRun: {
      method: "post",
      path: "/eval/suites/{suite}/runs",
      operationId: "startEvalRun",
    },
  },
  agentPlugins: {
    allowEgress: {
      method: "post",
      path: "/agent-plugins/{plugin}/egress:allow",
      operationId: "allowAgentPluginEgress",
    },
    approveVersion: {
      method: "post",
      path: "/agent-plugins/{plugin}/versions/{version}:approve",
      operationId: "approveAgentPluginVersion",
    },
    create: { method: "post", path: "/agent-plugins", operationId: "createAgentPlugin" },
    createVersion: {
      method: "post",
      path: "/agent-plugins/{plugin}/versions",
      operationId: "createAgentPluginVersion",
    },
    delete: { method: "delete", path: "/agent-plugins/{plugin}", operationId: "deleteAgentPlugin" },
    get: { method: "get", path: "/agent-plugins/{plugin}", operationId: "getAgentPlugin" },
    getEgress: {
      method: "get",
      path: "/agent-plugins/{plugin}/egress",
      operationId: "getAgentPluginEgress",
    },
    list: { method: "get", path: "/agent-plugins", operationId: "listAgentPlugins" },
    listVersions: {
      method: "get",
      path: "/agent-plugins/{plugin}/versions",
      operationId: "listAgentPluginVersions",
    },
    update: { method: "patch", path: "/agent-plugins/{plugin}", operationId: "updateAgentPlugin" },
  },
  agents: {
    blockVersion: {
      method: "post",
      path: "/agents/{agent}/versions/{version}:block",
      operationId: "blockAgentVersion",
    },
    createVersion: {
      method: "post",
      path: "/agents/{agent}/versions",
      operationId: "createAgentVersion",
    },
    deprecateVersion: {
      method: "post",
      path: "/agents/{agent}/versions/{version}:deprecate",
      operationId: "deprecateAgentVersion",
    },
    fetchArtifacts: {
      method: "post",
      path: "/agents/{agent}/versions/{version}:fetch",
      operationId: "fetchAgentArtifacts",
    },
    get: { method: "get", path: "/agents/{agent}", operationId: "getAgent" },
    getTenantPackagePolicy: {
      method: "get",
      path: "/agent-package-policy",
      operationId: "getTenantAgentPackagePolicy",
    },
    getTenantT3Policy: { method: "get", path: "/t3-policy", operationId: "getTenantT3Policy" },
    list: { method: "get", path: "/agents", operationId: "listAgents" },
    listTenant: { method: "get", path: "/tenant-agents", operationId: "listTenantAgents" },
    listVersions: {
      method: "get",
      path: "/agents/{agent}/versions",
      operationId: "listAgentVersions",
    },
    previewTenantT3Policy: {
      method: "post",
      path: "/t3-policy:preview",
      operationId: "previewTenantT3Policy",
    },
    previewVersionResolution: {
      method: "get",
      path: "/agents/{agent}/resolution-preview",
      operationId: "previewAgentVersionResolution",
    },
    publishVersion: {
      method: "post",
      path: "/agents/{agent}/versions/{version}:publish",
      operationId: "publishAgentVersion",
    },
    syncUpstreamVersions: {
      method: "post",
      path: "/agents/{agent}:sync-upstream",
      operationId: "syncAgentUpstreamVersions",
    },
    update: { method: "patch", path: "/agents/{agent}", operationId: "updateAgent" },
    updateTenant: {
      method: "patch",
      path: "/tenant-agents/{agent}",
      operationId: "updateTenantAgent",
    },
    updateTenantPackagePolicy: {
      method: "patch",
      path: "/agent-package-policy",
      operationId: "updateTenantAgentPackagePolicy",
    },
    updateTenantT3Policy: {
      method: "patch",
      path: "/t3-policy",
      operationId: "updateTenantT3Policy",
    },
    upgradeTenantInstances: {
      method: "post",
      path: "/tenant-agents/{agent}:upgrade-instances",
      operationId: "upgradeTenantAgentInstances",
    },
    uploadArtifact: {
      method: "put",
      path: "/agents/{agent}/versions/{version}/artifacts/{platform}",
      operationId: "uploadAgentArtifact",
    },
    verifyVersion: {
      method: "post",
      path: "/agents/{agent}/versions/{version}:verify",
      operationId: "verifyAgentVersion",
    },
  },
  auditLogs: {
    list: { method: "get", path: "/audit-logs", operationId: "listAuditLogs" },
    listPlatform: {
      method: "get",
      path: "/platform/audit-logs",
      operationId: "listPlatformAuditLogs",
    },
  },
  auth: {
    completeOIDCLogin: {
      method: "post",
      path: "/auth/oidc:complete",
      operationId: "completeOIDCLogin",
    },
    createNativeAuthorization: {
      method: "post",
      path: "/auth/native/authorizations",
      operationId: "createNativeAuthorization",
    },
    exchangeNativeAuthorization: {
      method: "post",
      path: "/auth/native/token",
      operationId: "exchangeNativeAuthorization",
    },
    getOIDCVerificationInfo: {
      method: "post",
      path: "/auth/oidc:verification-info",
      operationId: "getOIDCVerificationInfo",
    },
    getSignupOptions: {
      method: "get",
      path: "/auth/signup-options",
      operationId: "getSignupOptions",
    },
    getSSORoute: { method: "get", path: "/auth/sso-route", operationId: "getSSORoute" },
    login: { method: "post", path: "/auth/login", operationId: "login" },
    logout: { method: "post", path: "/auth/logout", operationId: "logout" },
    refreshToken: { method: "post", path: "/auth/refresh", operationId: "refreshToken" },
    signup: { method: "post", path: "/auth/signup", operationId: "signup" },
    verifyOIDCEmail: { method: "post", path: "/auth/oidc:verify", operationId: "verifyOIDCEmail" },
    verifySignup: { method: "post", path: "/auth/signup:verify", operationId: "verifySignup" },
  },
  branding: {
    createTenantBrandAsset: {
      method: "post",
      path: "/tenants/{tenant}/brand-assets",
      operationId: "createTenantBrandAsset",
    },
    getPublic: { method: "get", path: "/branding", operationId: "getPublicBranding" },
    setTenant: {
      method: "put",
      path: "/tenants/{tenant}/branding",
      operationId: "setTenantBranding",
    },
  },
  breakGlass: {
    approveGrant: {
      method: "post",
      path: "/break-glass-grants/{grant}:approve",
      operationId: "approveBreakGlassGrant",
    },
    connectGrant: {
      method: "post",
      path: "/break-glass-grants/{grant}:connect",
      operationId: "connectBreakGlassGrant",
    },
    createGrant: {
      method: "post",
      path: "/instances/{instance}/break-glass-grants",
      operationId: "createBreakGlassGrant",
    },
    createInstanceShare: {
      method: "post",
      path: "/instances/{instance}/shares",
      operationId: "createInstanceShare",
    },
    denyGrant: {
      method: "post",
      path: "/break-glass-grants/{grant}:deny",
      operationId: "denyBreakGlassGrant",
    },
    getGrant: {
      method: "get",
      path: "/break-glass-grants/{grant}",
      operationId: "getBreakGlassGrant",
    },
    listGrants: { method: "get", path: "/break-glass-grants", operationId: "listBreakGlassGrants" },
    revokeGrant: {
      method: "post",
      path: "/break-glass-grants/{grant}:revoke",
      operationId: "revokeBreakGlassGrant",
    },
  },
  capabilities: {
    installMarketplaceItem: {
      method: "post",
      path: "/capabilities/marketplace:install",
      operationId: "installCapabilityMarketplaceItem",
    },
    listAssignments: {
      method: "get",
      path: "/capability-assignments",
      operationId: "listCapabilityAssignments",
    },
    listInstance: {
      method: "get",
      path: "/instances/{instance}/capabilities",
      operationId: "listInstanceCapabilities",
    },
    listMarketplace: {
      method: "get",
      path: "/capabilities/marketplace",
      operationId: "listCapabilityMarketplace",
    },
    setAssignment: {
      method: "put",
      path: "/capability-assignments",
      operationId: "setCapabilityAssignment",
    },
    setInstance: {
      method: "patch",
      path: "/instances/{instance}/capabilities",
      operationId: "setInstanceCapabilities",
    },
  },
  customImages: {
    approveRevision: {
      method: "post",
      path: "/custom-images/{custom_image}/revisions/{revision}:approve",
      operationId: "approveCustomImageRevision",
    },
    build: {
      method: "post",
      path: "/custom-images/{custom_image}:build",
      operationId: "buildCustomImage",
    },
    cancelBuild: {
      method: "post",
      path: "/custom-image-builds/{build}:cancel",
      operationId: "cancelCustomImageBuild",
    },
    create: { method: "post", path: "/custom-images", operationId: "createCustomImage" },
    createRevision: {
      method: "post",
      path: "/custom-images/{custom_image}/revisions",
      operationId: "createCustomImageRevision",
    },
    delete: {
      method: "delete",
      path: "/custom-images/{custom_image}",
      operationId: "deleteCustomImage",
    },
    deprecate: {
      method: "post",
      path: "/custom-images/{custom_image}:deprecate",
      operationId: "deprecateCustomImage",
    },
    get: { method: "get", path: "/custom-images/{custom_image}", operationId: "getCustomImage" },
    getBuild: {
      method: "get",
      path: "/custom-image-builds/{build}",
      operationId: "getCustomImageBuild",
    },
    getBuildLogs: {
      method: "get",
      path: "/custom-image-builds/{build}/logs",
      operationId: "getCustomImageBuildLogs",
    },
    getBuildScan: {
      method: "get",
      path: "/custom-image-builds/{build}/scan",
      operationId: "getCustomImageBuildScan",
    },
    getRevision: {
      method: "get",
      path: "/custom-images/{custom_image}/revisions/{revision}",
      operationId: "getCustomImageRevision",
    },
    list: { method: "get", path: "/custom-images", operationId: "listCustomImages" },
    listBuilds: {
      method: "get",
      path: "/custom-images/{custom_image}/builds",
      operationId: "listCustomImageBuilds",
    },
    listRevisions: {
      method: "get",
      path: "/custom-images/{custom_image}/revisions",
      operationId: "listCustomImageRevisions",
    },
    publish: {
      method: "post",
      path: "/custom-images/{custom_image}:publish",
      operationId: "publishCustomImage",
    },
    rejectRevision: {
      method: "post",
      path: "/custom-images/{custom_image}/revisions/{revision}:reject",
      operationId: "rejectCustomImageRevision",
    },
    renderSpec: {
      method: "post",
      path: "/custom-images:render",
      operationId: "renderCustomImageSpec",
    },
    rescanBuild: {
      method: "post",
      path: "/custom-image-builds/{build}:rescan",
      operationId: "rescanCustomImageBuild",
    },
    update: {
      method: "patch",
      path: "/custom-images/{custom_image}",
      operationId: "updateCustomImage",
    },
    waiveBuildScan: {
      method: "post",
      path: "/custom-image-builds/{build}:waive-scan",
      operationId: "waiveCustomImageBuildScan",
    },
  },
  desktopReleases: {
    create: { method: "post", path: "/desktop-releases", operationId: "createDesktopRelease" },
    getPolicy: {
      method: "get",
      path: "/desktop-releases/policy",
      operationId: "getDesktopReleasePolicy",
    },
    list: { method: "get", path: "/desktop-releases", operationId: "listDesktopReleases" },
    updatePolicy: {
      method: "put",
      path: "/desktop-releases/policy/{channel}",
      operationId: "updateDesktopReleasePolicy",
    },
  },
  domains: {
    createTenant: { method: "post", path: "/tenant-domains", operationId: "createTenantDomain" },
    deleteTenant: {
      method: "delete",
      path: "/tenant-domains/{id}",
      operationId: "deleteTenantDomain",
    },
    listTenant: { method: "get", path: "/tenant-domains", operationId: "listTenantDomains" },
    updateTenant: {
      method: "patch",
      path: "/tenant-domains/{id}",
      operationId: "updateTenantDomain",
    },
    verifyTenant: {
      method: "post",
      path: "/tenant-domains/{id}:verify",
      operationId: "verifyTenantDomain",
    },
  },
  egress: {
    approveRuleRequest: {
      method: "post",
      path: "/egress-rule-requests/{egress_request}:approve",
      operationId: "approveEgressRuleRequest",
    },
    createRule: { method: "post", path: "/egress-rules", operationId: "createEgressRule" },
    createRuleRequest: {
      method: "post",
      path: "/egress-rule-requests",
      operationId: "createEgressRuleRequest",
    },
    deleteRule: { method: "delete", path: "/egress-rules/{rule}", operationId: "deleteEgressRule" },
    listBlocks: { method: "get", path: "/egress-blocks", operationId: "listEgressBlocks" },
    listPresets: { method: "get", path: "/egress-presets", operationId: "listEgressPresets" },
    listRuleRequests: {
      method: "get",
      path: "/egress-rule-requests",
      operationId: "listEgressRuleRequests",
    },
    listRules: { method: "get", path: "/egress-rules", operationId: "listEgressRules" },
    rejectRuleRequest: {
      method: "post",
      path: "/egress-rule-requests/{egress_request}:reject",
      operationId: "rejectEgressRuleRequest",
    },
    setPreset: { method: "put", path: "/egress-presets/{preset}", operationId: "setEgressPreset" },
  },
  instanceClasses: {
    create: { method: "post", path: "/instance-classes", operationId: "createInstanceClass" },
    delete: {
      method: "delete",
      path: "/instance-classes/{class}",
      operationId: "deleteInstanceClass",
    },
    list: { method: "get", path: "/instance-classes", operationId: "listInstanceClasses" },
    update: {
      method: "put",
      path: "/instance-classes/{class}",
      operationId: "updateInstanceClass",
    },
  },
  instances: {
    archive: {
      method: "post",
      path: "/instances/{instance}:archive",
      operationId: "archiveInstance",
    },
    cancelOperation: {
      method: "post",
      path: "/operations/{operation}:cancel",
      operationId: "cancelOperation",
    },
    connect: {
      method: "post",
      path: "/instances/{instance}:connect",
      operationId: "connectInstance",
    },
    create: { method: "post", path: "/instances", operationId: "createInstance" },
    createGatewayTicket: {
      method: "post",
      path: "/instances/{instance}/gateway-tickets",
      operationId: "createGatewayTicket",
    },
    createMcpConnection: {
      method: "post",
      path: "/instances/{instance}:mcp-connection",
      operationId: "createMcpConnection",
    },
    delete: { method: "delete", path: "/instances/{instance}", operationId: "deleteInstance" },
    get: { method: "get", path: "/instances/{instance}", operationId: "getInstance" },
    getAgentVersions: {
      method: "get",
      path: "/instances/{instance}/agent-versions",
      operationId: "getInstanceAgentVersions",
    },
    getContentAccess: {
      method: "get",
      path: "/instances/{instance}/content-access",
      operationId: "getInstanceContentAccess",
    },
    getLogs: { method: "get", path: "/instances/{instance}/logs", operationId: "getInstanceLogs" },
    getOperation: { method: "get", path: "/operations/{operation}", operationId: "getOperation" },
    getStats: { method: "get", path: "/instance-stats", operationId: "getInstanceStats" },
    hibernate: {
      method: "post",
      path: "/instances/{instance}:hibernate",
      operationId: "hibernateInstance",
    },
    keepAwake: {
      method: "post",
      path: "/instances/{instance}:keep-awake",
      operationId: "keepInstanceAwake",
    },
    list: { method: "get", path: "/instances", operationId: "listInstances" },
    listEvents: {
      method: "get",
      path: "/instances/{instance}/events",
      operationId: "listInstanceEvents",
    },
    listOperations: {
      method: "get",
      path: "/instances/{instance}/operations",
      operationId: "listInstanceOperations",
    },
    migrateTarget: {
      method: "post",
      path: "/instances/{instance}:migrate-target",
      operationId: "migrateInstanceTarget",
    },
    openIde: {
      method: "post",
      path: "/instances/{instance}:open-ide",
      operationId: "openInstanceIde",
    },
    openPreview: {
      method: "post",
      path: "/instances/{instance}/previews",
      operationId: "openInstancePreview",
    },
    pin: { method: "post", path: "/instances/{instance}:pin", operationId: "pinInstance" },
    previewDelete: {
      method: "post",
      path: "/instances:delete-preview",
      operationId: "previewDeleteInstances",
    },
    rebuild: {
      method: "post",
      path: "/instances/{instance}:rebuild",
      operationId: "rebuildInstance",
    },
    restart: {
      method: "post",
      path: "/instances/{instance}:restart",
      operationId: "restartInstance",
    },
    restore: {
      method: "post",
      path: "/instances/{instance}:restore",
      operationId: "restoreInstance",
    },
    retry: { method: "post", path: "/instances/{instance}:retry", operationId: "retryInstance" },
    revokeSessions: {
      method: "post",
      path: "/instances/{instance}:revoke-sessions",
      operationId: "revokeInstanceSessions",
    },
    setAgentVersions: {
      method: "put",
      path: "/instances/{instance}/agent-versions",
      operationId: "setInstanceAgentVersions",
    },
    snapshot: {
      method: "post",
      path: "/instances/{instance}:snapshot",
      operationId: "snapshotInstance",
    },
    start: { method: "post", path: "/instances/{instance}:start", operationId: "startInstance" },
    stop: { method: "post", path: "/instances/{instance}:stop", operationId: "stopInstance" },
    transfer: {
      method: "post",
      path: "/instances/{instance}:transfer",
      operationId: "transferInstance",
    },
    undelete: {
      method: "post",
      path: "/instances/{instance}:undelete",
      operationId: "undeleteInstance",
    },
    unpin: { method: "post", path: "/instances/{instance}:unpin", operationId: "unpinInstance" },
    update: { method: "patch", path: "/instances/{instance}", operationId: "updateInstance" },
    upgrade: {
      method: "post",
      path: "/instances/{instance}:upgrade",
      operationId: "upgradeInstance",
    },
    upgradeAgentVersions: {
      method: "post",
      path: "/instances/{instance}/agent-versions:upgrade",
      operationId: "upgradeInstanceAgentVersions",
    },
    wake: { method: "post", path: "/instances/{instance}:wake", operationId: "wakeInstance" },
  },
  instructions: {
    create: { method: "post", path: "/instructions", operationId: "createInstruction" },
    delete: {
      method: "delete",
      path: "/instructions/{instruction}",
      operationId: "deleteInstruction",
    },
    get: { method: "get", path: "/instructions/{instruction}", operationId: "getInstruction" },
    list: { method: "get", path: "/instructions", operationId: "listInstructions" },
    update: {
      method: "patch",
      path: "/instructions/{instruction}",
      operationId: "updateInstruction",
    },
  },
  invitations: {
    accept: { method: "post", path: "/invitations:accept", operationId: "acceptInvitation" },
    preview: { method: "post", path: "/invitations:preview", operationId: "previewInvitation" },
  },
  lifecyclePolicies: {
    delete: {
      method: "delete",
      path: "/lifecycle-policies/{level}/{scope_id}",
      operationId: "deleteLifecyclePolicy",
    },
    get: {
      method: "get",
      path: "/lifecycle-policies/{level}/{scope_id}",
      operationId: "getLifecyclePolicy",
    },
    getEffective: {
      method: "get",
      path: "/lifecycle-policies:effective",
      operationId: "getEffectiveLifecyclePolicy",
    },
    list: { method: "get", path: "/lifecycle-policies", operationId: "listLifecyclePolicies" },
    set: {
      method: "put",
      path: "/lifecycle-policies/{level}/{scope_id}",
      operationId: "setLifecyclePolicy",
    },
  },
  llmUsage: {
    getMy: { method: "get", path: "/me/llm-usage", operationId: "getMyLlmUsage" },
    getOverview: { method: "get", path: "/usage/llm", operationId: "getLlmUsageOverview" },
    getReport: { method: "get", path: "/usage/llm/report", operationId: "getLlmUsageReport" },
    getRequestPayload: {
      method: "get",
      path: "/usage/llm/requests/{request_id}/payload",
      operationId: "getLlmUsageRequestPayload",
    },
    listBackendCosts: {
      method: "get",
      path: "/usage/llm/backend-costs",
      operationId: "listLlmUsageBackendCosts",
    },
    listMyRequests: {
      method: "get",
      path: "/me/llm-usage/requests",
      operationId: "listMyLlmUsageRequests",
    },
    listRequestAttempts: {
      method: "get",
      path: "/usage/llm/requests/{request_id}/attempts",
      operationId: "listLlmUsageRequestAttempts",
    },
    listRequests: {
      method: "get",
      path: "/usage/llm/requests",
      operationId: "listLlmUsageRequests",
    },
  },
  mcpServers: {
    allowEgress: {
      method: "post",
      path: "/mcp-servers/{mcp_server}/egress:allow",
      operationId: "allowMcpServerEgress",
    },
    authorizeOAuth: {
      method: "post",
      path: "/mcp-servers/{mcp_server}/oauth:authorize",
      operationId: "authorizeMcpServerOAuth",
    },
    create: { method: "post", path: "/mcp-servers", operationId: "createMcpServer" },
    createGateway: {
      method: "post",
      path: "/mcp-proxy/servers",
      operationId: "createGatewayMcpServer",
    },
    delete: { method: "delete", path: "/mcp-servers/{mcp_server}", operationId: "deleteMcpServer" },
    discoverOAuth: {
      method: "post",
      path: "/mcp-servers/{mcp_server}/oauth:discover",
      operationId: "discoverMcpServerOAuth",
    },
    get: { method: "get", path: "/mcp-servers/{mcp_server}", operationId: "getMcpServer" },
    getEgress: {
      method: "get",
      path: "/mcp-servers/{mcp_server}/egress",
      operationId: "getMcpServerEgress",
    },
    getOAuthStatus: {
      method: "get",
      path: "/mcp-servers/{mcp_server}/oauth/token",
      operationId: "getMcpServerOAuthStatus",
    },
    list: { method: "get", path: "/mcp-servers", operationId: "listMcpServers" },
    listMcpProxyRequests: {
      method: "get",
      path: "/mcp-proxy/requests",
      operationId: "listMcpProxyRequests",
    },
    listRequests: {
      method: "get",
      path: "/mcp-servers/{mcp_server}/requests",
      operationId: "listMcpServerRequests",
    },
    revokeOAuthToken: {
      method: "delete",
      path: "/mcp-servers/{mcp_server}/oauth/token",
      operationId: "revokeMcpServerOAuthToken",
    },
    test: { method: "post", path: "/mcp-servers/{mcp_server}:test", operationId: "testMcpServer" },
    update: { method: "patch", path: "/mcp-servers/{mcp_server}", operationId: "updateMcpServer" },
    updateConfig: {
      method: "patch",
      path: "/mcp-servers/{mcp_server}/config",
      operationId: "updateMcpServerConfig",
    },
    updateGateway: {
      method: "patch",
      path: "/mcp-proxy/servers/{mcp_server}",
      operationId: "updateGatewayMcpServer",
    },
  },
  me: {
    changeMyPassword: { method: "put", path: "/me/password", operationId: "changeMyPassword" },
    createMyAPIToken: { method: "post", path: "/me/api-tokens", operationId: "createMyAPIToken" },
    get: { method: "get", path: "/me", operationId: "getMe" },
    getMyProviderConfigs: {
      method: "get",
      path: "/me/provider-configs",
      operationId: "getMyProviderConfigs",
    },
    listMyAPITokens: { method: "get", path: "/me/api-tokens", operationId: "listMyAPITokens" },
    listMyNotifications: {
      method: "get",
      path: "/me/notifications",
      operationId: "listMyNotifications",
    },
    listMySessions: { method: "get", path: "/me/sessions", operationId: "listMySessions" },
    markAllNotificationsRead: {
      method: "post",
      path: "/me/notifications:read-all",
      operationId: "markAllNotificationsRead",
    },
    markNotificationRead: {
      method: "post",
      path: "/me/notifications/{notification}:read",
      operationId: "markNotificationRead",
    },
    revokeMyAPIToken: {
      method: "delete",
      path: "/me/api-tokens/{token}",
      operationId: "revokeMyAPIToken",
    },
    revokeMySession: {
      method: "delete",
      path: "/me/sessions/{session}",
      operationId: "revokeMySession",
    },
    update: { method: "patch", path: "/me", operationId: "updateMe" },
  },
  members: {
    disableTenant: {
      method: "delete",
      path: "/tenants/{tenant}/members/{user}",
      operationId: "disableTenantMember",
    },
    inviteTenant: {
      method: "post",
      path: "/tenants/{tenant}/members",
      operationId: "inviteTenantMember",
    },
    listInvitations: {
      method: "get",
      path: "/tenants/{tenant}/invitations",
      operationId: "listInvitations",
    },
    listTenant: {
      method: "get",
      path: "/tenants/{tenant}/members",
      operationId: "listTenantMembers",
    },
    revokeInvitation: {
      method: "delete",
      path: "/tenants/{tenant}/invitations/{invitation}",
      operationId: "revokeInvitation",
    },
    updateTenant: {
      method: "patch",
      path: "/tenants/{tenant}/members/{user}",
      operationId: "updateTenantMember",
    },
  },
  modelGateway: {
    cancelDeviceSignin: {
      method: "post",
      path: "/model-gateway/device-signins/{signin}:cancel",
      operationId: "cancelModelGatewayDeviceSignin",
    },
    checkProviderManagement: {
      method: "post",
      path: "/model-gateway/providers/{provider}:check-management",
      operationId: "checkModelGatewayProviderManagement",
    },
    completeDeviceSigninCallback: {
      method: "post",
      path: "/model-gateway/device-signins/{signin}:complete-callback",
      operationId: "completeModelGatewayDeviceSigninCallback",
    },
    createAccount: {
      method: "post",
      path: "/model-gateway/providers/{provider}/accounts",
      operationId: "createModelGatewayAccount",
    },
    createModelCatalogEntry: {
      method: "post",
      path: "/model-gateway/providers/{provider}/models",
      operationId: "createModelCatalogEntry",
    },
    createProvider: {
      method: "post",
      path: "/model-gateway/providers",
      operationId: "createModelGatewayProvider",
    },
    deleteAccount: {
      method: "delete",
      path: "/model-gateway/providers/{provider}/accounts/{account}",
      operationId: "deleteModelGatewayAccount",
    },
    deleteModelCatalogEntry: {
      method: "delete",
      path: "/model-gateway/providers/{provider}/models/{model}",
      operationId: "deleteModelCatalogEntry",
    },
    deleteProvider: {
      method: "delete",
      path: "/model-gateway/providers/{provider}",
      operationId: "deleteModelGatewayProvider",
    },
    detectProtocols: {
      method: "post",
      path: "/model-gateway/providers:detect-protocols",
      operationId: "detectModelGatewayProtocols",
    },
    fetchUpstreamModels: {
      method: "post",
      path: "/model-gateway/providers:fetch-models",
      operationId: "fetchModelGatewayUpstreamModels",
    },
    getAccount: {
      method: "get",
      path: "/model-gateway/providers/{provider}/accounts/{account}",
      operationId: "getModelGatewayAccount",
    },
    getDeviceSignin: {
      method: "get",
      path: "/model-gateway/device-signins/{signin}",
      operationId: "getModelGatewayDeviceSignin",
    },
    getModelCatalogEntry: {
      method: "get",
      path: "/model-gateway/providers/{provider}/models/{model}",
      operationId: "getModelCatalogEntry",
    },
    getOperation: {
      method: "get",
      path: "/model-gateway/operations/{operation}",
      operationId: "getModelGatewayOperation",
    },
    getProvider: {
      method: "get",
      path: "/model-gateway/providers/{provider}",
      operationId: "getModelGatewayProvider",
    },
    getProviderCapabilities: {
      method: "get",
      path: "/model-gateway/providers/{provider}/capabilities",
      operationId: "getModelGatewayProviderCapabilities",
    },
    getProviderExternalAccounts: {
      method: "get",
      path: "/model-gateway/providers/{provider}/external-accounts",
      operationId: "getModelGatewayProviderExternalAccounts",
    },
    getProviderExternalPricing: {
      method: "get",
      path: "/model-gateway/providers/{provider}/external-pricing",
      operationId: "getModelGatewayProviderExternalPricing",
    },
    getProviderExternalQuota: {
      method: "get",
      path: "/model-gateway/providers/{provider}/external-quota",
      operationId: "getModelGatewayProviderExternalQuota",
    },
    getProviderExternalRoutes: {
      method: "get",
      path: "/model-gateway/providers/{provider}/external-routes",
      operationId: "getModelGatewayProviderExternalRoutes",
    },
    getProviderExternalUsage: {
      method: "get",
      path: "/model-gateway/providers/{provider}/external-usage",
      operationId: "getModelGatewayProviderExternalUsage",
    },
    getProviderModelSync: {
      method: "get",
      path: "/model-gateway/providers/{provider}/model-sync",
      operationId: "getModelGatewayProviderModelSync",
    },
    getProviderReconciliation: {
      method: "get",
      path: "/model-gateway/providers/{provider}/reconciliation",
      operationId: "getModelGatewayProviderReconciliation",
    },
    listAccounts: {
      method: "get",
      path: "/model-gateway/providers/{provider}/accounts",
      operationId: "listModelGatewayAccounts",
    },
    listModelCatalogEntries: {
      method: "get",
      path: "/model-gateway/providers/{provider}/models",
      operationId: "listModelCatalogEntries",
    },
    listPresets: {
      method: "get",
      path: "/model-gateway/presets",
      operationId: "listModelGatewayPresets",
    },
    listProviderOperations: {
      method: "get",
      path: "/model-gateway/providers/{provider}/operations",
      operationId: "listModelGatewayProviderOperations",
    },
    listProviders: {
      method: "get",
      path: "/model-gateway/providers",
      operationId: "listModelGatewayProviders",
    },
    listProviderUpstreamModels: {
      method: "get",
      path: "/model-gateway/providers/{provider}/upstream-models",
      operationId: "listModelGatewayProviderUpstreamModels",
    },
    lookupCatalogMetadata: {
      method: "get",
      path: "/model-gateway/catalog-metadata",
      operationId: "lookupModelGatewayCatalogMetadata",
    },
    previewDeleteProvider: {
      method: "get",
      path: "/model-gateway/providers/{provider}/delete-preview",
      operationId: "previewDeleteModelGatewayProvider",
    },
    refreshAccountUsage: {
      method: "post",
      path: "/model-gateway/accounts/{account}:refresh-usage",
      operationId: "refreshModelGatewayAccountUsage",
    },
    rotateProviderInferenceKey: {
      method: "post",
      path: "/model-gateway/providers/{provider}:rotate-inference-key",
      operationId: "rotateModelGatewayProviderInferenceKey",
    },
    startDeviceSignin: {
      method: "post",
      path: "/model-gateway/providers/{provider}/accounts:start-device-signin",
      operationId: "startModelGatewayDeviceSignin",
    },
    syncProviderBackendCosts: {
      method: "post",
      path: "/model-gateway/providers/{provider}:sync-backend-costs",
      operationId: "syncModelGatewayProviderBackendCosts",
    },
    syncProviderModels: {
      method: "post",
      path: "/model-gateway/providers/{provider}:sync-models",
      operationId: "syncModelGatewayProviderModels",
    },
    testProvider: {
      method: "post",
      path: "/model-gateway/providers/{provider}:test",
      operationId: "testModelGatewayProvider",
    },
    updateAccount: {
      method: "patch",
      path: "/model-gateway/providers/{provider}/accounts/{account}",
      operationId: "updateModelGatewayAccount",
    },
    updateModelCatalogEntry: {
      method: "patch",
      path: "/model-gateway/providers/{provider}/models/{model}",
      operationId: "updateModelCatalogEntry",
    },
    updateProvider: {
      method: "patch",
      path: "/model-gateway/providers/{provider}",
      operationId: "updateModelGatewayProvider",
    },
  },
  modelGatewayPlugins: {
    addModelGatewayProviderPluginAPIKey: {
      method: "post",
      path: "/model-gateway/provider-plugins/{plugin}/accounts/api-key",
      operationId: "addModelGatewayProviderPluginAPIKey",
    },
    allow: {
      method: "post",
      path: "/platform/model-gateway/plugins/{plugin}:allow",
      operationId: "allowModelGatewayPlugin",
    },
    approveModelGatewayProviderPluginEval: {
      method: "post",
      path: "/model-gateway/provider-plugins/{plugin}:approve-eval",
      operationId: "approveModelGatewayProviderPluginEval",
    },
    createProviderFromMagpiePlugin: {
      method: "post",
      path: "/model-gateway/provider-plugins/{plugin}:create-provider",
      operationId: "createProviderFromMagpiePlugin",
    },
    deleteModelGatewayProviderPlugin: {
      method: "delete",
      path: "/model-gateway/provider-plugins/{plugin}",
      operationId: "deleteModelGatewayProviderPlugin",
    },
    deny: {
      method: "post",
      path: "/platform/model-gateway/plugins/{plugin}:deny",
      operationId: "denyModelGatewayPlugin",
    },
    disable: {
      method: "post",
      path: "/model-gateway/plugins/{plugin}:disable",
      operationId: "disableModelGatewayPlugin",
    },
    enable: {
      method: "post",
      path: "/model-gateway/plugins/{plugin}:enable",
      operationId: "enableModelGatewayPlugin",
    },
    finishModelGatewayProviderPluginOAuth: {
      method: "post",
      path: "/model-gateway/provider-plugins/{plugin}/oauth/finish",
      operationId: "finishModelGatewayProviderPluginOAuth",
    },
    getModelGatewayProviderPlugin: {
      method: "get",
      path: "/model-gateway/provider-plugins/{plugin}",
      operationId: "getModelGatewayProviderPlugin",
    },
    installModelGatewayProviderPlugin: {
      method: "post",
      path: "/model-gateway/provider-plugins",
      operationId: "installModelGatewayProviderPlugin",
    },
    list: { method: "get", path: "/model-gateway/plugins", operationId: "listModelGatewayPlugins" },
    listModelGatewayProviderPluginCatalog: {
      method: "get",
      path: "/model-gateway/provider-plugins/catalog",
      operationId: "listModelGatewayProviderPluginCatalog",
    },
    listModelGatewayProviderPlugins: {
      method: "get",
      path: "/model-gateway/provider-plugins",
      operationId: "listModelGatewayProviderPlugins",
    },
    listPlatform: {
      method: "get",
      path: "/platform/model-gateway/plugins",
      operationId: "listPlatformModelGatewayPlugins",
    },
    revokeModelGatewayProviderPluginEval: {
      method: "post",
      path: "/model-gateway/provider-plugins/{plugin}:revoke-eval",
      operationId: "revokeModelGatewayProviderPluginEval",
    },
    setDedicatedManagement: {
      method: "post",
      path: "/platform/model-gateway/plugins/{plugin}:set-dedicated-management",
      operationId: "setModelGatewayPluginDedicatedManagement",
    },
    setTenantDefault: {
      method: "post",
      path: "/platform/model-gateway/plugins/{plugin}:set-tenant-default",
      operationId: "setModelGatewayPluginTenantDefault",
    },
    startModelGatewayProviderPluginOAuth: {
      method: "post",
      path: "/model-gateway/provider-plugins/{plugin}/oauth/start",
      operationId: "startModelGatewayProviderPluginOAuth",
    },
    syncModelGatewayProviderPlugin: {
      method: "post",
      path: "/model-gateway/provider-plugins/{plugin}:sync",
      operationId: "syncModelGatewayProviderPlugin",
    },
    updateModelGatewayProviderPlugin: {
      method: "patch",
      path: "/model-gateway/provider-plugins/{plugin}",
      operationId: "updateModelGatewayProviderPlugin",
    },
  },
  modelGatewayPolicies: {
    create: {
      method: "post",
      path: "/model-gateway/policies",
      operationId: "createModelGatewayPolicy",
    },
    delete: {
      method: "delete",
      path: "/model-gateway/policies/{policy}",
      operationId: "deleteModelGatewayPolicy",
    },
    evaluate: {
      method: "post",
      path: "/model-gateway/policies:evaluate",
      operationId: "evaluateModelGatewayPolicies",
    },
    get: {
      method: "get",
      path: "/model-gateway/policies/{policy}",
      operationId: "getModelGatewayPolicy",
    },
    list: {
      method: "get",
      path: "/model-gateway/policies",
      operationId: "listModelGatewayPolicies",
    },
    simulateModelGatewayRouting: {
      method: "post",
      path: "/model-gateway/routing:simulate",
      operationId: "simulateModelGatewayRouting",
    },
    testModelGatewayPiiMasking: {
      method: "post",
      path: "/model-gateway/pii:test",
      operationId: "testModelGatewayPiiMasking",
    },
    update: {
      method: "patch",
      path: "/model-gateway/policies/{policy}",
      operationId: "updateModelGatewayPolicy",
    },
  },
  modelProviders: {
    create: { method: "post", path: "/model-providers", operationId: "createModelProvider" },
    delete: {
      method: "delete",
      path: "/model-providers/{provider}",
      operationId: "deleteModelProvider",
    },
    get: { method: "get", path: "/model-providers/{provider}", operationId: "getModelProvider" },
    getSettings: {
      method: "get",
      path: "/model-provider-settings",
      operationId: "getModelProviderSettings",
    },
    list: { method: "get", path: "/model-providers", operationId: "listModelProviders" },
    test: {
      method: "post",
      path: "/model-providers/{provider}:test",
      operationId: "testModelProvider",
    },
    update: {
      method: "patch",
      path: "/model-providers/{provider}",
      operationId: "updateModelProvider",
    },
    updateSettings: {
      method: "put",
      path: "/model-provider-settings",
      operationId: "updateModelProviderSettings",
    },
  },
  modelRouteGroups: {
    create: { method: "post", path: "/model-route-groups", operationId: "createModelRouteGroup" },
    delete: {
      method: "delete",
      path: "/model-route-groups/{route_group}",
      operationId: "deleteModelRouteGroup",
    },
    get: {
      method: "get",
      path: "/model-route-groups/{route_group}",
      operationId: "getModelRouteGroup",
    },
    getHealth: {
      method: "get",
      path: "/model-route-groups/{route_group}/health",
      operationId: "getModelRouteGroupHealth",
    },
    getRevision: {
      method: "get",
      path: "/model-route-groups/{route_group}/revisions/{revision}",
      operationId: "getModelRouteGroupRevision",
    },
    list: { method: "get", path: "/model-route-groups", operationId: "listModelRouteGroups" },
    listHealth: {
      method: "get",
      path: "/model-route-groups:health",
      operationId: "listModelRouteGroupsHealth",
    },
    listRevisions: {
      method: "get",
      path: "/model-route-groups/{route_group}/revisions",
      operationId: "listModelRouteGroupRevisions",
    },
    previewDelete: {
      method: "get",
      path: "/model-route-groups/{route_group}/delete-preview",
      operationId: "previewDeleteModelRouteGroup",
    },
    publish: {
      method: "post",
      path: "/model-route-groups/{route_group}:publish",
      operationId: "publishModelRouteGroup",
    },
    reconcileModelRouteAutoGroups: {
      method: "post",
      path: "/model-route-groups:reconcile-auto",
      operationId: "reconcileModelRouteAutoGroups",
    },
    resetCooldown: {
      method: "post",
      path: "/model-route-groups/{route_group}:reset-cooldown",
      operationId: "resetModelRouteGroupCooldown",
    },
    update: {
      method: "patch",
      path: "/model-route-groups/{route_group}",
      operationId: "updateModelRouteGroup",
    },
  },
  modelVirtualKeys: {
    createMyModelKey: { method: "post", path: "/me/model-keys", operationId: "createMyModelKey" },
    list: {
      method: "get",
      path: "/model-gateway/virtual-keys",
      operationId: "listModelVirtualKeys",
    },
    listMyModelKeyModels: {
      method: "get",
      path: "/me/model-keys/models",
      operationId: "listMyModelKeyModels",
    },
    listMyModelKeys: { method: "get", path: "/me/model-keys", operationId: "listMyModelKeys" },
    revoke: {
      method: "post",
      path: "/model-gateway/virtual-keys/{key}:revoke",
      operationId: "revokeModelVirtualKey",
    },
    revokeMyModelKey: {
      method: "post",
      path: "/me/model-keys/{key}:revoke",
      operationId: "revokeMyModelKey",
    },
    rotateMyModelKey: {
      method: "post",
      path: "/me/model-keys/{key}:rotate",
      operationId: "rotateMyModelKey",
    },
    update: {
      method: "patch",
      path: "/model-gateway/virtual-keys/{key}",
      operationId: "updateModelVirtualKey",
    },
    updateMyModelKey: {
      method: "patch",
      path: "/me/model-keys/{key}",
      operationId: "updateMyModelKey",
    },
  },
  operations: {
    list: { method: "get", path: "/operations", operationId: "listOperations" },
  },
  plans: {
    list: { method: "get", path: "/plans", operationId: "listPlans" },
  },
  platform: {
    approveRelayCertRenewal: {
      method: "post",
      path: "/platform/relay-cert-renewals/{renewal}:approve",
      operationId: "approveRelayCertRenewal",
    },
    approveSignupRequest: {
      method: "post",
      path: "/signup-requests/{signup_request}:approve",
      operationId: "approveSignupRequest",
    },
    blockRuntimeCliOverride: {
      method: "post",
      path: "/platform/cli-overrides/{override}:block",
      operationId: "blockRuntimeCliOverride",
    },
    clearMultiCloudFreshCreateGrant: {
      method: "post",
      path: "/platform/multi-cloud-rollout/clear-fresh-create-grant",
      operationId: "clearMultiCloudFreshCreateGrant",
    },
    createBrandAsset: {
      method: "post",
      path: "/platform/brand-assets",
      operationId: "createPlatformBrandAsset",
    },
    createRuntimeCliOverride: {
      method: "post",
      path: "/platform/cli-overrides",
      operationId: "createRuntimeCliOverride",
    },
    deleteRuntimeCliOverride: {
      method: "delete",
      path: "/platform/cli-overrides/{override}",
      operationId: "deleteRuntimeCliOverride",
    },
    enterTenantView: {
      method: "post",
      path: "/tenants/{tenant}:enter-view",
      operationId: "enterTenantView",
    },
    getAgentPackageSettings: {
      method: "get",
      path: "/platform/agent-package-settings",
      operationId: "getAgentPackageSettings",
    },
    getImageBuildSettings: {
      method: "get",
      path: "/platform/image-build-settings",
      operationId: "getImageBuildSettings",
    },
    getInstanceLogSettings: {
      method: "get",
      path: "/platform/instance-log-settings",
      operationId: "getInstanceLogSettings",
    },
    getModelGatewaySettings: {
      method: "get",
      path: "/platform/model-gateway-settings",
      operationId: "getModelGatewaySettings",
    },
    getMultiCloudRollout: {
      method: "get",
      path: "/platform/multi-cloud-rollout",
      operationId: "getMultiCloudRollout",
    },
    getOverview: { method: "get", path: "/platform/overview", operationId: "getPlatformOverview" },
    getProviderPolicy: {
      method: "get",
      path: "/platform/provider-policy",
      operationId: "getPlatformProviderPolicy",
    },
    getRelaySettings: {
      method: "get",
      path: "/platform/relay-settings",
      operationId: "getRelaySettings",
    },
    getRuntimeRegistrationSettings: {
      method: "get",
      path: "/platform/runtime-registration-settings",
      operationId: "getRuntimeRegistrationSettings",
    },
    getSandboxDriverSettings: {
      method: "get",
      path: "/platform/sandbox-driver-settings",
      operationId: "getSandboxDriverSettings",
    },
    getSandboxInstanceSettings: {
      method: "get",
      path: "/platform/sandbox-instance-settings",
      operationId: "getSandboxInstanceSettings",
    },
    getSecretEnvSettings: {
      method: "get",
      path: "/platform/secret-env-settings",
      operationId: "getSecretEnvSettings",
    },
    getSystemSettings: { method: "get", path: "/settings", operationId: "getSystemSettings" },
    getT3Policy: { method: "get", path: "/platform/t3-policy", operationId: "getPlatformT3Policy" },
    listImageBuilds: {
      method: "get",
      path: "/platform/image-builds",
      operationId: "listPlatformImageBuilds",
    },
    listProjects: {
      method: "get",
      path: "/platform/projects",
      operationId: "listPlatformProjects",
    },
    listRelayCertRenewals: {
      method: "get",
      path: "/platform/relay-cert-renewals",
      operationId: "listRelayCertRenewals",
    },
    listRuntimeCliOverrides: {
      method: "get",
      path: "/platform/cli-overrides",
      operationId: "listRuntimeCliOverrides",
    },
    listSignupRequests: {
      method: "get",
      path: "/signup-requests",
      operationId: "listSignupRequests",
    },
    listUsers: { method: "get", path: "/platform/users", operationId: "listPlatformUsers" },
    rejectRelayCertRenewal: {
      method: "post",
      path: "/platform/relay-cert-renewals/{renewal}:reject",
      operationId: "rejectRelayCertRenewal",
    },
    rejectSignupRequest: {
      method: "post",
      path: "/signup-requests/{signup_request}:reject",
      operationId: "rejectSignupRequest",
    },
    resolveMultiCloudTransition: {
      method: "post",
      path: "/platform/multi-cloud-rollout/resolve-transition",
      operationId: "resolveMultiCloudTransition",
    },
    updateAgentPackageSettings: {
      method: "put",
      path: "/platform/agent-package-settings",
      operationId: "updateAgentPackageSettings",
    },
    updateImageBuildSettings: {
      method: "put",
      path: "/platform/image-build-settings",
      operationId: "updateImageBuildSettings",
    },
    updateInstanceLogSettings: {
      method: "put",
      path: "/platform/instance-log-settings",
      operationId: "updateInstanceLogSettings",
    },
    updateModelGatewaySettings: {
      method: "patch",
      path: "/platform/model-gateway-settings",
      operationId: "updateModelGatewaySettings",
    },
    updateMultiCloudRollout: {
      method: "put",
      path: "/platform/multi-cloud-rollout",
      operationId: "updateMultiCloudRollout",
    },
    updateProviderPolicy: {
      method: "put",
      path: "/platform/provider-policy",
      operationId: "updatePlatformProviderPolicy",
    },
    updateRelaySettings: {
      method: "put",
      path: "/platform/relay-settings",
      operationId: "updateRelaySettings",
    },
    updateRuntimeRegistrationSettings: {
      method: "put",
      path: "/platform/runtime-registration-settings",
      operationId: "updateRuntimeRegistrationSettings",
    },
    updateRuntimeVerificationSettings: {
      method: "put",
      path: "/platform/runtime-verification-settings",
      operationId: "updateRuntimeVerificationSettings",
    },
    updateSandboxDriverSettings: {
      method: "put",
      path: "/platform/sandbox-driver-settings",
      operationId: "updateSandboxDriverSettings",
    },
    updateSandboxInstanceSettings: {
      method: "patch",
      path: "/platform/sandbox-instance-settings",
      operationId: "updateSandboxInstanceSettings",
    },
    updateSecretEnvSettings: {
      method: "put",
      path: "/platform/secret-env-settings",
      operationId: "updateSecretEnvSettings",
    },
    updateSystemSettings: { method: "put", path: "/settings", operationId: "updateSystemSettings" },
    updateT3Policy: {
      method: "put",
      path: "/platform/t3-policy",
      operationId: "updatePlatformT3Policy",
    },
  },
  poolGrants: {
    create: { method: "post", path: "/pool-grants", operationId: "createPoolGrant" },
    delete: { method: "delete", path: "/pool-grants/{pool_grant}", operationId: "deletePoolGrant" },
    list: { method: "get", path: "/pool-grants", operationId: "listPoolGrants" },
  },
  projects: {
    addMember: {
      method: "post",
      path: "/projects/{project}/members",
      operationId: "addProjectMember",
    },
    archive: { method: "post", path: "/projects/{project}:archive", operationId: "archiveProject" },
    create: { method: "post", path: "/projects", operationId: "createProject" },
    delete: { method: "delete", path: "/projects/{project}", operationId: "deleteProject" },
    get: { method: "get", path: "/projects/{project}", operationId: "getProject" },
    getLlmBudget: {
      method: "get",
      path: "/projects/{project}/llm-budget",
      operationId: "getProjectLlmBudget",
    },
    list: { method: "get", path: "/projects", operationId: "listProjects" },
    listImages: {
      method: "get",
      path: "/projects/{project}/images",
      operationId: "listProjectImages",
    },
    listMembers: {
      method: "get",
      path: "/projects/{project}/members",
      operationId: "listProjectMembers",
    },
    removeMember: {
      method: "delete",
      path: "/projects/{project}/members/{user}",
      operationId: "removeProjectMember",
    },
    unarchive: {
      method: "post",
      path: "/projects/{project}:unarchive",
      operationId: "unarchiveProject",
    },
    update: { method: "patch", path: "/projects/{project}", operationId: "updateProject" },
    updateLlmBudget: {
      method: "put",
      path: "/projects/{project}/llm-budget",
      operationId: "updateProjectLlmBudget",
    },
    updateMember: {
      method: "patch",
      path: "/projects/{project}/members/{user}",
      operationId: "updateProjectMember",
    },
  },
  providers: {
    approveRequest: {
      method: "post",
      path: "/provider-requests/{provider_request}:approve",
      operationId: "approveProviderRequest",
    },
    createRequest: {
      method: "post",
      path: "/provider-requests",
      operationId: "createProviderRequest",
    },
    listDefinitions: { method: "get", path: "/providers", operationId: "listProviderDefinitions" },
    listRequests: {
      method: "get",
      path: "/provider-requests",
      operationId: "listProviderRequests",
    },
    listTenant: { method: "get", path: "/tenant-providers", operationId: "listTenantProviders" },
    rejectRequest: {
      method: "post",
      path: "/provider-requests/{provider_request}:reject",
      operationId: "rejectProviderRequest",
    },
    updateTenant: {
      method: "patch",
      path: "/tenant-providers/{driver}",
      operationId: "updateTenantProvider",
    },
  },
  quotas: {
    getMember: {
      method: "get",
      path: "/tenants/{tenant}/members/{user}/quota",
      operationId: "getMemberQuota",
    },
    getProject: {
      method: "get",
      path: "/projects/{project}/quota",
      operationId: "getProjectQuota",
    },
    getTenant: { method: "get", path: "/quotas", operationId: "getTenantQuota" },
    setMember: {
      method: "put",
      path: "/tenants/{tenant}/members/{user}/quota",
      operationId: "setMemberQuota",
    },
    setMemberDefaults: {
      method: "put",
      path: "/quotas/member-defaults",
      operationId: "setMemberQuotaDefaults",
    },
    setProject: {
      method: "put",
      path: "/projects/{project}/quota",
      operationId: "setProjectQuota",
    },
  },
  registry: {
    issueToken: { method: "get", path: "/registry/token", operationId: "issueRegistryToken" },
  },
  runtimes: {
    block: {
      method: "post",
      path: "/runtimes/{runtime_version}:block",
      operationId: "blockRuntime",
    },
    cancelRollout: {
      method: "post",
      path: "/runtime-rollouts/{rollout}:cancel",
      operationId: "cancelRuntimeRollout",
    },
    create: { method: "post", path: "/runtimes", operationId: "createRuntime" },
    createRollout: {
      method: "post",
      path: "/runtime-rollouts",
      operationId: "createRuntimeRollout",
    },
    deprecate: {
      method: "post",
      path: "/runtimes/{runtime_version}:deprecate",
      operationId: "deprecateRuntime",
    },
    getRollout: {
      method: "get",
      path: "/runtime-rollouts/{rollout}",
      operationId: "getRuntimeRollout",
    },
    list: { method: "get", path: "/runtimes", operationId: "listRuntimes" },
    listRollouts: { method: "get", path: "/runtime-rollouts", operationId: "listRuntimeRollouts" },
    listVerifications: {
      method: "get",
      path: "/runtimes/{runtime_version}/verifications",
      operationId: "listRuntimeVerifications",
    },
    pauseRollout: {
      method: "post",
      path: "/runtime-rollouts/{rollout}:pause",
      operationId: "pauseRuntimeRollout",
    },
    promoteRollout: {
      method: "post",
      path: "/runtime-rollouts/{rollout}:promote",
      operationId: "promoteRuntimeRollout",
    },
    publish: {
      method: "post",
      path: "/runtimes/{runtime_version}:publish",
      operationId: "publishRuntime",
    },
    registerFromImage: {
      method: "post",
      path: "/runtimes:register-from-image",
      operationId: "registerRuntimeFromImage",
    },
    resumeRollout: {
      method: "post",
      path: "/runtime-rollouts/{rollout}:resume",
      operationId: "resumeRuntimeRollout",
    },
    rollbackRollout: {
      method: "post",
      path: "/runtime-rollouts/{rollout}:rollback",
      operationId: "rollbackRuntimeRollout",
    },
    setDefault: {
      method: "post",
      path: "/runtimes/{runtime_version}:set-default",
      operationId: "setDefaultRuntime",
    },
    verify: {
      method: "post",
      path: "/runtimes/{runtime_version}:verify",
      operationId: "verifyRuntime",
    },
  },
  secrets: {
    create: { method: "post", path: "/secrets", operationId: "createSecret" },
    delete: { method: "delete", path: "/secrets/{secret}", operationId: "deleteSecret" },
    get: { method: "get", path: "/secrets/{secret}", operationId: "getSecret" },
    list: { method: "get", path: "/secrets", operationId: "listSecrets" },
    listInstanceBindings: {
      method: "get",
      path: "/instances/{instance}/secret-bindings",
      operationId: "listInstanceSecretBindings",
    },
    setInstanceBindings: {
      method: "put",
      path: "/instances/{instance}/secret-bindings",
      operationId: "setInstanceSecretBindings",
    },
    update: { method: "patch", path: "/secrets/{secret}", operationId: "updateSecret" },
  },
  serviceAccounts: {
    create: { method: "post", path: "/service-accounts", operationId: "createServiceAccount" },
    createKey: {
      method: "post",
      path: "/service-accounts/{service_account}/keys",
      operationId: "createServiceAccountKey",
    },
    get: {
      method: "get",
      path: "/service-accounts/{service_account}",
      operationId: "getServiceAccount",
    },
    list: { method: "get", path: "/service-accounts", operationId: "listServiceAccounts" },
    listKeys: {
      method: "get",
      path: "/service-accounts/{service_account}/keys",
      operationId: "listServiceAccountKeys",
    },
    revokeKey: {
      method: "delete",
      path: "/service-accounts/{service_account}/keys/{key}",
      operationId: "revokeServiceAccountKey",
    },
    update: {
      method: "patch",
      path: "/service-accounts/{service_account}",
      operationId: "updateServiceAccount",
    },
  },
  skills: {
    batchImport: { method: "post", path: "/skills:import", operationId: "batchImportSkills" },
    create: { method: "post", path: "/skills", operationId: "createSkill" },
    createVersion: {
      method: "post",
      path: "/skills/{skill}/versions",
      operationId: "createSkillVersion",
    },
    delete: { method: "delete", path: "/skills/{skill}", operationId: "deleteSkill" },
    get: { method: "get", path: "/skills/{skill}", operationId: "getSkill" },
    list: { method: "get", path: "/skills", operationId: "listSkills" },
    listVersions: {
      method: "get",
      path: "/skills/{skill}/versions",
      operationId: "listSkillVersions",
    },
    probeSource: { method: "post", path: "/skills:probe", operationId: "probeSkillSource" },
    update: { method: "patch", path: "/skills/{skill}", operationId: "updateSkill" },
  },
  snapshots: {
    deleteInstance: {
      method: "delete",
      path: "/instances/{instance}/snapshots/{snapshot}",
      operationId: "deleteInstanceSnapshot",
    },
    getInstance: {
      method: "get",
      path: "/instances/{instance}/snapshots/{snapshot}",
      operationId: "getInstanceSnapshot",
    },
    listInstance: {
      method: "get",
      path: "/instances/{instance}/snapshots",
      operationId: "listInstanceSnapshots",
    },
  },
  subagents: {
    create: { method: "post", path: "/subagents", operationId: "createSubagent" },
    delete: { method: "delete", path: "/subagents/{subagent}", operationId: "deleteSubagent" },
    get: { method: "get", path: "/subagents/{subagent}", operationId: "getSubagent" },
    list: { method: "get", path: "/subagents", operationId: "listSubagents" },
    update: { method: "patch", path: "/subagents/{subagent}", operationId: "updateSubagent" },
  },
  system: {
    getHealth: { method: "get", path: "/healthz", operationId: "getHealth" },
    getStatus: { method: "get", path: "/system-status", operationId: "getSystemStatus" },
  },
  targets: {
    checkK8sCredential: {
      method: "post",
      path: "/k8s-credential:check",
      operationId: "checkK8sCredential",
    },
    checkSandboxDriver: {
      method: "post",
      path: "/sandbox-drivers:check",
      operationId: "checkSandboxDriver",
    },
    cordonNode: {
      method: "post",
      path: "/targets/{target}/nodes/{node}:cordon",
      operationId: "cordonNode",
    },
    create: { method: "post", path: "/targets", operationId: "createTarget" },
    createRegistrationToken: {
      method: "post",
      path: "/targets/{target}/registration-tokens",
      operationId: "createRegistrationToken",
    },
    createSSHInstall: {
      method: "post",
      path: "/targets/{target}/ssh-installs",
      operationId: "createSSHInstall",
    },
    delete: { method: "delete", path: "/targets/{target}", operationId: "deleteTarget" },
    deleteNode: {
      method: "delete",
      path: "/targets/{target}/nodes/{node}",
      operationId: "deleteTargetNode",
    },
    destroyReclaimablePlacement: {
      method: "delete",
      path: "/targets/{target}/reclaimable-placements/{resource}",
      operationId: "destroyTargetReclaimablePlacement",
    },
    drainNode: {
      method: "post",
      path: "/targets/{target}/nodes/{node}:drain",
      operationId: "drainNode",
    },
    get: { method: "get", path: "/targets/{target}", operationId: "getTarget" },
    getEgressTranslation: {
      method: "get",
      path: "/targets/{target}/egress-translation",
      operationId: "getTargetEgressTranslation",
    },
    getK8sCredential: {
      method: "get",
      path: "/targets/{target}/k8s-credential",
      operationId: "getTargetK8sCredential",
    },
    getK8sRbac: {
      method: "get",
      path: "/targets/{target}/k8s-rbac",
      operationId: "getTargetK8sRbac",
    },
    getK8sRbacManifest: { method: "get", path: "/k8s-rbac", operationId: "getK8sRbacManifest" },
    getSandboxCredential: {
      method: "get",
      path: "/targets/{target}/sandbox-credential",
      operationId: "getTargetSandboxCredential",
    },
    getSSHInstall: {
      method: "get",
      path: "/targets/{target}/ssh-installs/{install}",
      operationId: "getSSHInstall",
    },
    list: { method: "get", path: "/targets", operationId: "listTargets" },
    listNodes: { method: "get", path: "/targets/{target}/nodes", operationId: "listTargetNodes" },
    listReclaimablePlacements: {
      method: "get",
      path: "/targets/{target}/reclaimable-placements",
      operationId: "listTargetReclaimablePlacements",
    },
    listSandboxDrivers: {
      method: "get",
      path: "/sandbox-drivers",
      operationId: "listSandboxDrivers",
    },
    reapplySandboxEgress: {
      method: "post",
      path: "/targets/{target}:reapply-egress",
      operationId: "reapplyTargetSandboxEgress",
    },
    setK8sCredential: {
      method: "put",
      path: "/targets/{target}/k8s-credential",
      operationId: "setTargetK8sCredential",
    },
    setSandboxCredential: {
      method: "put",
      path: "/targets/{target}/sandbox-credential",
      operationId: "setTargetSandboxCredential",
    },
    setVisibility: {
      method: "put",
      path: "/targets/{target}/visibility",
      operationId: "setTargetVisibility",
    },
    uncordonNode: {
      method: "post",
      path: "/targets/{target}/nodes/{node}:uncordon",
      operationId: "uncordonNode",
    },
    update: { method: "patch", path: "/targets/{target}", operationId: "updateTarget" },
    verifyK8sCredential: {
      method: "post",
      path: "/targets/{target}/k8s-credential:verify",
      operationId: "verifyTargetK8sCredential",
    },
    verifySandboxCredential: {
      method: "post",
      path: "/targets/{target}/sandbox-credential:verify",
      operationId: "verifyTargetSandboxCredential",
    },
  },
  tenants: {
    changePlan: {
      method: "post",
      path: "/tenants/{tenant}:change-plan",
      operationId: "changeTenantPlan",
    },
    create: { method: "post", path: "/tenants", operationId: "createTenant" },
    createAlertChannel: {
      method: "post",
      path: "/alert-channels",
      operationId: "createAlertChannel",
    },
    createOtlpExporter: {
      method: "post",
      path: "/telemetry/otlp-exporters",
      operationId: "createTenantOtlpExporter",
    },
    delete: { method: "post", path: "/tenants/{tenant}:delete", operationId: "deleteTenant" },
    deleteAlertChannel: {
      method: "delete",
      path: "/alert-channels/{channel}",
      operationId: "deleteAlertChannel",
    },
    deleteOtlpExporter: {
      method: "delete",
      path: "/telemetry/otlp-exporters/{exporter}",
      operationId: "deleteTenantOtlpExporter",
    },
    get: { method: "get", path: "/tenants/{tenant}", operationId: "getTenant" },
    getAlertChannel: {
      method: "get",
      path: "/alert-channels/{channel}",
      operationId: "getAlertChannel",
    },
    getImagePolicy: {
      method: "get",
      path: "/tenants/{tenant}/image-policy",
      operationId: "getTenantImagePolicy",
    },
    getOtlpExporter: {
      method: "get",
      path: "/telemetry/otlp-exporters/{exporter}",
      operationId: "getTenantOtlpExporter",
    },
    getSSO: { method: "get", path: "/tenants/{tenant}/sso", operationId: "getTenantSSO" },
    list: { method: "get", path: "/tenants", operationId: "listTenants" },
    listAlertChannels: { method: "get", path: "/alert-channels", operationId: "listAlertChannels" },
    listAlertDeliveries: {
      method: "get",
      path: "/alert-deliveries",
      operationId: "listAlertDeliveries",
    },
    listAvailablePlans: {
      method: "get",
      path: "/tenants/{tenant}/available-plans",
      operationId: "listAvailablePlans",
    },
    listOtlpExporters: {
      method: "get",
      path: "/telemetry/otlp-exporters",
      operationId: "listTenantOtlpExporters",
    },
    putSSO: { method: "put", path: "/tenants/{tenant}/sso", operationId: "putTenantSSO" },
    restore: { method: "post", path: "/tenants/{tenant}:restore", operationId: "restoreTenant" },
    resume: { method: "post", path: "/tenants/{tenant}:resume", operationId: "resumeTenant" },
    setImagePolicy: {
      method: "put",
      path: "/tenants/{tenant}/image-policy",
      operationId: "setTenantImagePolicy",
    },
    setPlan: { method: "put", path: "/tenants/{tenant}/plan", operationId: "setTenantPlan" },
    setSecurityPolicy: {
      method: "put",
      path: "/tenants/{tenant}/security-policy",
      operationId: "setTenantSecurityPolicy",
    },
    suspend: { method: "post", path: "/tenants/{tenant}:suspend", operationId: "suspendTenant" },
    testAlertChannel: {
      method: "post",
      path: "/alert-channels/{channel}:test",
      operationId: "testAlertChannel",
    },
    testOtlpExporter: {
      method: "post",
      path: "/telemetry/otlp-exporters/{exporter}:test",
      operationId: "testTenantOtlpExporter",
    },
    testSSO: { method: "post", path: "/tenants/{tenant}/sso:test", operationId: "testTenantSSO" },
    testSSODraft: {
      method: "post",
      path: "/tenants/{tenant}/sso:test-draft",
      operationId: "testTenantSSODraft",
    },
    update: { method: "patch", path: "/tenants/{tenant}", operationId: "updateTenant" },
    updateAlertChannel: {
      method: "patch",
      path: "/alert-channels/{channel}",
      operationId: "updateAlertChannel",
    },
    updateOtlpExporter: {
      method: "patch",
      path: "/telemetry/otlp-exporters/{exporter}",
      operationId: "updateTenantOtlpExporter",
    },
    updatePlan: { method: "patch", path: "/plans/{plan}", operationId: "updatePlan" },
  },
  usage: {
    getDaily: { method: "get", path: "/usage/daily", operationId: "getDailyUsage" },
    getReport: { method: "get", path: "/usage/report", operationId: "getUsageReport" },
  },
} as const;
