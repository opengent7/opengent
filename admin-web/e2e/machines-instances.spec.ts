import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";

test.describe("machines", () => {
  test("connects a Docker host through the wizard and waits for the node", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/targets");
    await page.getByRole("button", { name: "接入机器" }).first().click();
    const dialog = page.getByRole("dialog");
    await expect(dialog.getByRole("button", { name: /SSH/ })).toBeEnabled();
    await dialog.getByLabel("名称").fill("edge");
    await dialog.getByRole("button", { name: "高级选项" }).click();
    await dialog.getByLabel("标签").fill("zone=sh-a");
    await dialog.getByRole("button", { name: "指定项目" }).click();
    await expect(dialog.getByRole("button", { name: "创建并生成安装命令" })).toBeDisabled();
    await dialog.getByRole("checkbox", { name: "Web" }).click();
    await dialog.getByRole("button", { name: "创建并生成安装命令" }).click();

    await expect(dialog.getByLabel("安装命令")).toHaveValue(/--token-file "\$og_token_file"/);
    await expect(dialog.getByLabel("安装命令")).not.toHaveValue(/--token(?:\s|=)/);
    await expect(dialog.getByRole("listitem").filter({ hasText: "节点上报并就绪" })).toBeVisible();
    await dialog.getByRole("button", { name: "查看机器" }).click({ timeout: 15_000 });
    await expect(page).toHaveURL(/\/t\/acme\/targets\/tgt_edge$/);
    await expect(page.getByText("fresh-host")).toBeVisible();
  });

  test("connects a Kubernetes cluster with the operator and shows the cluster", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/targets");
    await page.getByRole("button", { name: "接入机器" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("button", { name: /Kubernetes/ }).click();
    await dialog.getByLabel("名称").fill("prod");
    await dialog.getByRole("button", { name: "创建并生成安装命令" }).click();

    const command = dialog.getByLabel("安装命令");
    await expect(command).toHaveValue(/helm upgrade --install opengent-operator/);
    await expect(command).toHaveValue(/--set-file registration\.token=/);
    await expect(command).not.toHaveValue(/registration\.token='?ogn/);
    await expect(dialog.getByText(/装有 helm 与 curl/)).toBeVisible();
    await expect(dialog.getByRole("listitem").filter({ hasText: "集群上报并就绪" })).toBeVisible();
    await dialog.getByRole("button", { name: "查看机器" }).click({ timeout: 15_000 });
    await expect(page).toHaveURL(/\/t\/acme\/targets\/tgt_prod$/);

    await expect(page.getByText("prod-cluster")).toBeVisible();
    await expect(page.getByText(/Kubernetes v1\.36\.2\+k3s1，1 \/ 2 个节点就绪/)).toBeVisible();
    await expect(page.getByRole("row", { name: /k3s-b/ }).getByText("未就绪")).toBeVisible();
    await expect(page.getByText("local-path, 默认")).toBeVisible();
    await expect(page.getByText("gvisor (runsc)")).toBeVisible();
    await expect(page.getByRole("button", { name: "添加节点" })).toHaveCount(0);
  });

  test("connects a Kubernetes cluster through the API in a single screen and lists missing permissions", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/targets");
    await page.getByRole("button", { name: "接入机器" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("button", { name: /Kubernetes/ }).click();
    await dialog.getByRole("button", { name: "API 直连（填写凭据）" }).click();

    await expect(dialog.getByLabel("最小权限 RBAC 清单")).toHaveValue(/opengent-platform/);
    await dialog.getByLabel("名称").fill("direct");
    await dialog.getByLabel("API Server 地址").fill("https://203.0.113.10:6443");
    await dialog.getByLabel("CA 证书（PEM）").fill("-----BEGIN CERTIFICATE-----");
    await dialog.getByLabel("ServiceAccount Token").fill("missing-token-0000");
    await dialog.getByRole("button", { name: "仅测试" }).click();
    await expect(dialog.getByText("缺少 1 项权限")).toBeVisible();
    await expect(dialog.getByRole("list", { name: "缺少的权限" })).toContainText(
      "create daemonsets.apps in opengent-system",
    );
    expect(state.targets.find((x) => x.id === "tgt_direct")).toBeUndefined();

    await dialog.getByLabel("ServiceAccount Token").fill("sa-token-9xYz");
    await dialog.getByRole("button", { name: "测试并保存" }).click();
    await expect(page).toHaveURL(/\/t\/acme\/targets\/tgt_direct$/);
    expect(state.targets.find((x) => x.id === "tgt_direct")?.access_mode).toBe("api");
    expect(state.writes.find((w) => w.key === "POST /targets")?.body).toMatchObject({
      name: "direct",
      type: "kubernetes",
      access_mode: "api",
      k8s_credential_meta: {
        kind: "token",
        api_server: "https://203.0.113.10:6443",
      },
    });

    await expect(page.getByText("****9xYz")).toBeVisible();
    await expect(page.getByRole("button", { name: "生成安装命令" })).toHaveCount(0);
    await expect(page.getByText("校验通过（v1.31.2）")).toBeVisible();
    await expect(page.getByText("自定义镜像的实例无法在该集群启动")).toBeVisible();
    await expect(page.getByText(/重新获取 RBAC 清单，在集群中执行/)).toBeVisible();

    await page.getByRole("button", { name: "更换凭据" }).click();
    await page.getByLabel("API Server 地址").fill("https://203.0.113.10:6443");
    await page.getByLabel("CA 证书（PEM）").fill("-----BEGIN CERTIFICATE-----");
    await page.getByLabel("ServiceAccount Token").fill("wrong-token-0000");
    await page.getByRole("button", { name: "保存并校验" }).click();
    await expect(page.getByText("新凭据未通过校验，继续使用原凭据。")).toBeVisible();
    await expect(page.getByRole("list", { name: "缺少的权限" })).toContainText(
      "create daemonsets.apps in opengent-system",
    );
    expect(state.k8sCredentials["tgt_direct"]?.token_last4).toBe("9xYz");
  });

  test("connects a sandbox platform in one screen and checks its API key", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/targets");
    await page.getByRole("button", { name: "接入机器" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("button", { name: /沙箱平台/ }).click();
    await dialog.getByRole("button", { name: "OpenSandbox", exact: true }).click();
    await expect(dialog.getByRole("button", { name: "测试并保存" })).toBeDisabled();
    await dialog.getByLabel("平台 API 地址").fill("http://10.0.0.5:8090");
    await dialog.getByLabel("名称").fill("osb");
    await dialog.getByRole("button", { name: "高级选项" }).click();
    await dialog.getByLabel("并发限额").fill("3");
    await dialog.getByLabel("API Key").fill("bad-key-1111");
    await dialog.getByRole("button", { name: "测试并保存" }).click();
    await expect(dialog.getByText("API Key 被拒绝")).toBeVisible();
    expect(state.targets.find((x) => x.id === "tgt_osb")).toBeUndefined();

    await dialog.getByLabel("API Key").fill("good-key");
    await dialog.getByRole("button", { name: "测试并保存" }).click();
    await expect(page).toHaveURL(/targets\/tgt_osb/);
    expect(state.writes.find((w) => w.key === "POST /targets")?.body).toMatchObject({
      type: "sandbox",
      sandbox: {
        driver: "opensandbox",
        hosting: "self-hosted",
        endpoint: "http://10.0.0.5:8090",
        max_concurrency: 3,
      },
      sandbox_credential_last4: "-key",
    });

    await expect(page.getByText("http://10.0.0.5:8090")).toBeVisible();
    await expect(page.getByText("0 / 3")).toBeVisible();
    await expect(page.getByText("****-key")).toBeVisible();
    await expect(page.getByRole("button", { name: "添加节点" })).toHaveCount(0);
    await page.getByRole("button", { name: "更换 API Key" }).click();
    await page.getByLabel("API Key").fill("wrong-key-2222");
    await page.getByRole("button", { name: "保存并校验" }).click();
    await expect(page.getByText("新 Key 未通过校验，继续使用原 Key。")).toBeVisible();
    expect(state.targets.find((x) => x.id === "tgt_osb")?.sandbox?.key_last4).toBe("-key");
  });

  test("connects a self-hosted E2B platform with its sandbox URL and shows templates", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/targets");
    await page.getByRole("button", { name: "接入机器" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("button", { name: /沙箱平台/ }).click();
    await dialog.getByRole("button", { name: "E2B 自托管", exact: true }).click();
    await expect(dialog.getByLabel("名称")).toHaveValue("e2b");
    await dialog.getByLabel("平台 API 地址").fill("http://e2b.example.com:3000");
    await expect(
      dialog.getByText("请使用 HTTPS。仅私有 IP 或回环 IP 地址可使用 HTTP。"),
    ).toBeVisible();
    await expect(dialog.getByRole("button", { name: "测试并保存" })).toBeDisabled();
    await dialog.getByLabel("平台 API 地址").fill("http://192.168.31.234:3000");
    await expect(dialog.getByLabel("沙箱流量地址")).toHaveValue("http://192.168.31.234:3002");
    await dialog.getByLabel("名称").fill("embed");
    await dialog.getByLabel("API Key").fill("good-key");
    await dialog.getByRole("button", { name: "仅测试" }).click();
    await expect(dialog.getByText("平台 API 检查通过")).toBeVisible();
    await expect(dialog.getByText("沙箱流量地址会在首次启动实例时验证。")).toBeVisible();
    await dialog.getByRole("button", { name: "测试并保存" }).click();

    await expect(page).toHaveURL(/targets\/tgt_embed/);
    expect(state.writes.find((w) => w.key === "POST /targets")?.body).toMatchObject({
      type: "sandbox",
      sandbox: {
        driver: "e2b",
        endpoint: "http://192.168.31.234:3000",
        sandbox_url: "http://192.168.31.234:3002",
        max_concurrency: 5,
      },
    });
    await expect(page.getByText("http://192.168.31.234:3002")).toBeVisible();
    const template = page
      .getByRole("listitem")
      .filter({ hasText: "registry.example.com/opengent/runtime:1.0.0" });
    await expect(template.getByText("2 vCPU / 4096 MiB")).toBeVisible();
    await expect(template.getByText("就绪", { exact: true })).toBeVisible();
  });

  test("connects a CubeSandbox platform with one URL and API key and shows custom image support", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/targets");
    await page.getByRole("button", { name: "接入机器" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("button", { name: /沙箱平台/ }).click();
    await dialog.getByRole("button", { name: "CubeSandbox", exact: true }).click();
    await expect(dialog.getByLabel("平台 API 地址")).toHaveAttribute(
      "placeholder",
      "http://10.0.0.5:80",
    );
    await dialog.getByLabel("平台 API 地址").fill("http://cube.example.com:80");
    await expect(
      dialog.getByText("请使用 HTTPS。仅私有 IP 或回环 IP 地址可使用 HTTP。"),
    ).toBeVisible();
    await expect(dialog.getByRole("button", { name: "测试并保存" })).toBeDisabled();
    await dialog.getByLabel("平台 API 地址").fill("http://10.0.0.12:80");
    await expect(dialog.getByText("沙箱流量使用此地址")).toBeVisible();
    await dialog.getByLabel("名称").fill("cube");
    await dialog.getByLabel("API Key").fill("good-key");
    await dialog.getByRole("button", { name: "测试并保存" }).click();

    await expect(page).toHaveURL(/targets\/tgt_cube/);
    expect(state.writes.find((w) => w.key === "POST /targets")?.body).toMatchObject({
      type: "sandbox",
      sandbox: {
        driver: "cubesandbox",
        hosting: "self-hosted",
        endpoint: "http://10.0.0.12:80",
        sandbox_url: "http://10.0.0.12:80",
        max_concurrency: 5,
      },
    });
    await expect(
      page
        .getByRole("tabpanel", { name: "沙箱概览与凭据" })
        .getByText("CubeSandbox", { exact: true }),
    ).toBeVisible();
    await expect(page.getByText("http://10.0.0.12:80").first()).toBeVisible();
    await expect(page.getByText(/CubeSandbox 须能访问平台镜像仓库/)).toBeVisible();
    await expect(page.getByRole("switch", { name: "运行自定义镜像" })).toBeChecked();
    await expect(page.getByRole("button", { name: "平台原生" })).toHaveCount(0);
    await expect(page.getByText("经平台", { exact: true })).toBeVisible();
    const template = page
      .getByRole("listitem")
      .filter({ hasText: "registry.example.com/opengent/runtime:1.0.0" });
    await expect(template.getByText("就绪", { exact: true })).toBeVisible();
  });

  test("connects a Perplexity SPACE platform and explains unsupported custom images", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/targets");
    await page.getByRole("button", { name: "接入机器" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("button", { name: /沙箱平台/ }).click();
    await dialog.getByRole("button", { name: "Perplexity SPACE", exact: true }).click();
    await expect(dialog.getByText(/自定义镜像不能使用需要认证的私有仓库/)).toBeVisible();
    await expect(dialog.getByLabel("沙箱流量地址")).toHaveAttribute(
      "placeholder",
      "http://10.0.0.5:8090",
    );
    await dialog.getByLabel("平台 API 地址").fill("http://10.0.0.15:8080");
    await expect(dialog.getByLabel("沙箱流量地址")).toHaveValue("http://10.0.0.15:8090");
    await dialog.getByLabel("名称").fill("space-k8s");
    await dialog.getByLabel("API Key").fill("good-key");
    await dialog.getByRole("button", { name: "测试并保存" }).click();

    await expect(page).toHaveURL(/targets\/tgt_space-k8s/);
    expect(state.writes.find((w) => w.key === "POST /targets")?.body).toMatchObject({
      type: "sandbox",
      sandbox: {
        driver: "space",
        hosting: "self-hosted",
        endpoint: "http://10.0.0.15:8080",
        sandbox_url: "http://10.0.0.15:8090",
        max_concurrency: 5,
      },
    });
    await expect(
      page
        .getByRole("tabpanel", { name: "沙箱概览与凭据" })
        .getByText("Perplexity SPACE", { exact: true }),
    ).toBeVisible();
    await expect(page.getByText("http://10.0.0.15:8090")).toBeVisible();
    await expect(page.getByText("不支持", { exact: true })).toBeVisible();
    await expect(page.getByText(/Perplexity SPACE 只支持公开的 Docker Hub 镜像/)).toBeVisible();
    await expect(page.getByText("机器设置", { exact: true })).toHaveCount(0);
    await expect(page.getByRole("switch", { name: "运行自定义镜像" })).toHaveCount(0);
    await expect(page.getByRole("button", { name: "平台原生" })).toHaveCount(0);
    await expect(page.getByText("经平台", { exact: true })).toBeVisible();
  });

  test("switches an E2B target to platform-native egress after reviewing the losses", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/targets");
    await page.getByRole("button", { name: "接入机器" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("button", { name: /沙箱平台/ }).click();
    await dialog.getByRole("button", { name: "E2B 自托管", exact: true }).click();
    await dialog.getByLabel("平台 API 地址").fill("http://192.168.31.234:3000");
    await dialog.getByLabel("名称").fill("native");
    await dialog.getByLabel("API Key").fill("good-key");
    await dialog.getByRole("button", { name: "测试并保存" }).click();
    await expect(page).toHaveURL(/targets\/tgt_native/);

    await expect(page.getByRole("button", { name: "经平台" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    await page.getByRole("button", { name: "平台原生" }).click();
    const losses = page.getByRole("list", { name: "规则差异" });
    await expect(
      losses.getByText("部分端口不可达：平台只在 80 与 443 端口上按域名匹配"),
    ).toBeVisible();
    await expect(losses.getByText("git.example.com:22")).toBeVisible();
    await expect(page.getByText("没有拦截记录")).toBeVisible();
    await expect(page.getByText("放行 3 个域名，另放行 2 个平台地址。")).toBeVisible();
    const save = page.getByRole("button", { name: "保存" });
    await expect(save).toBeDisabled();
    await page.getByRole("checkbox", { name: /我接受下方的规则差异/ }).click();
    await save.click();
    await expect(page.getByText("沙箱行为与入口已保存")).toBeVisible();
    expect(state.writes.find((w) => w.key === "PATCH /targets/tgt_native")?.body).toEqual({
      egress_mode: "platform",
      acknowledge_egress_losses: true,
    });
    await expect(page.getByRole("button", { name: "平台原生" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    await expect(page.getByRole("button", { name: "保存" })).toHaveCount(0);
  });

  test("manages nodes, visibility and deletion of a machine", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/targets/tgt_main");
    await page.getByRole("button", { name: "worker-1 的操作" }).click();
    await page.getByRole("menuitem", { name: "封锁" }).click();
    await page.getByRole("alertdialog").getByRole("button", { name: "封锁" }).click();
    await expect(page.getByRole("row", { name: /worker-1/ }).getByText("已封锁")).toBeVisible();

    await page.getByRole("tab", { name: "可见范围" }).click();
    await page.getByRole("button", { name: "指定项目" }).click();
    await page.getByRole("checkbox", { name: "API" }).click();
    await page.getByRole("button", { name: "保存" }).click();
    await expect
      .poll(() => state.targets[0])
      .toMatchObject({ visibility: "projects", project_ids: ["prj_api"] });

    await page.getByRole("tab", { name: "设置" }).click();
    await expect(page.getByRole("button", { name: "删除机器" })).toBeDisabled();
  });

  test("lists nodes across machines", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/nodes");
    const row = page.getByRole("row", { name: /worker-1/ });
    await expect(row.getByRole("link", { name: "main" })).toBeVisible();
    await expect(row.getByText("就绪")).toBeVisible();
  });

  test("explains firewall health and why a node cannot be scheduled", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    const node = state.nodes.tgt_main![0]!;
    state.nodes.tgt_main = [
      { ...node, id: "nod_healthy", hostname: "protected-host" },
      {
        ...node,
        id: "nod_unknown",
        hostname: "legacy-host",
        firewall_healthy: false,
        firewall_status: "unknown",
      },
      {
        ...node,
        id: "nod_unhealthy",
        hostname: "failed-host",
        firewall_healthy: false,
        firewall_status: "unhealthy",
      },
    ];
    await page.goto("./t/acme/nodes");
    await expect(page.getByRole("columnheader", { name: "出站防护" })).toBeVisible();
    await expect(
      page.getByRole("row", { name: /protected-host/ }).getByText("健康", { exact: true }),
    ).toBeVisible();
    await expect(page.getByRole("row", { name: /legacy-host/ })).toContainText(
      "节点尚未上报防护状态，已暂停调度。请检查或升级 Node Agent。",
    );
    await expect(page.getByRole("row", { name: /failed-host/ })).toContainText(
      "出站防护故障，已暂停调度。请检查节点日志并恢复防火墙。",
    );
  });
});

test.describe("instances", () => {
  test("fetches the instance list once on entry and opening create", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const requests: string[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (request.method() === "GET" && url.pathname === "/api/v1/instances")
        requests.push(url.search);
    });
    await page.goto("./t/acme");
    await expect(page.getByRole("heading", { name: "概览" })).toBeVisible();
    await page.getByRole("link", { name: "实例", exact: true }).first().click();
    await expect(page).toHaveURL(/\/t\/acme\/instances(?:\?|$)/);
    await expect(page.getByRole("heading", { name: "实例" })).toBeVisible();
    await expect(page.getByRole("link", { name: "bob-dev" })).toBeVisible();
    expect.soft(requests).toHaveLength(1);
    await page.getByRole("button", { name: "新建实例" }).click();
    await expect(page.getByRole("heading", { name: "新建实例" })).toBeVisible();
    await expect(page.getByRole("button", { name: "创建实例" })).toBeVisible();
    await expect(page).toHaveURL(/create=true/);
    expect(requests).toHaveLength(1);
  });

  test("preloads only the instance on hover and loads cards on navigation", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/instances");
    const row = page.getByRole("link", { name: "bob-dev" });
    await expect(row).toBeVisible();
    const paths: string[] = [];
    page.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      if (path.startsWith("/api/v1/instances/ins_bob-dev")) paths.push(path);
    });
    await row.hover();
    await expect.poll(() => paths.length).toBeGreaterThan(0);
    expect(paths).toEqual(["/api/v1/instances/ins_bob-dev"]);
    await row.click();
    await expect.poll(() => paths.some((path) => path.endsWith("/operations"))).toBe(true);
    expect(paths.filter((path) => path.endsWith("/ins_bob-dev"))).toHaveLength(1);
  });

  test("filters through the URL and runs lifecycle actions with progress", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/instances?state=running");
    await expect(page.getByRole("link", { name: "bob-dev" })).toBeVisible();
    await expect(page.getByRole("link", { name: "bob-old" })).toHaveCount(0);

    await page.getByRole("button", { name: "bob-dev 的操作" }).click();
    await expect(page.getByRole("menuitem", { name: "启动" })).toHaveCount(0);
    await page.getByRole("menuitem", { name: "休眠" }).click();
    await expect(page.getByText("bob-dev 已休眠")).toBeVisible();
    expect(state.instances.find((i) => i.id === "ins_bob-dev")?.state).toBe("hibernated");
    await page.getByRole("button", { name: "查看详情" }).click();
    await expect(page.getByRole("heading", { name: "操作详情" })).toBeVisible();
    await expect(page.getByRole("link", { name: "ins_bob-dev" })).toBeVisible();
    await page.goBack();

    await page.getByRole("button", { name: "清除筛选" }).click();
    await expect(page).toHaveURL(/\/instances$/);
    await page.getByLabel("搜索实例名称").fill("carol");
    await expect(page).toHaveURL(/q=carol/);
    await expect(page.getByRole("link", { name: "carol-api" })).toBeVisible();
    await expect(page.getByRole("link", { name: "bob-dev" })).toHaveCount(0);
  });

  test("bulk-stops the selected instances", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/instances");
    await page.getByRole("checkbox", { name: "选择本页全部" }).click();
    await expect(page.getByText("已选 3 个")).toBeVisible();
    await page.getByRole("button", { name: "停止 (2)" }).click();
    await page.getByRole("alertdialog").getByRole("button", { name: "停止（2 台）" }).click();
    await expect
      .poll(() => state.instances.map((i) => i.state))
      .toEqual(["stopped", "stopped", "stopped"]);
  });

  test("instance detail enables actions by state and never offers entering the instance", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/instances/ins_bob-old");
    const toolbar = page.getByRole("toolbar", { name: "生命周期操作" });
    await expect(toolbar.getByRole("button", { name: "启动" })).toBeVisible();
    await expect(toolbar.getByRole("button", { name: "停止" })).toHaveCount(0);
    await expect(page.getByRole("button", { name: /进入|打开实例|连接/ })).toHaveCount(0);

    await toolbar.getByRole("button", { name: "更多操作" }).click();
    await page.getByRole("menuitem", { name: "立即删除" }).click();
    const dialog = page.getByRole("alertdialog");
    await expect(dialog.getByRole("button", { name: "立即删除" })).toBeDisabled();
    await dialog.getByLabel("输入 bob-old 以确认").fill("bob-old");
    await dialog.getByRole("button", { name: "立即删除" }).click();
    await expect.poll(() => state.instances.some((i) => i.id === "ins_bob-old")).toBe(false);
  });

  test("instance detail reports MCP limitations even with matching policy digests", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    const index = state.instances.findIndex((item) => item.id === "ins_bob-dev");
    const instance = {
      ...state.instances[index]!,
      desired_managed_policy_digest: "same",
      applied_managed_policy_digest: "same",
      policy_application: {
        state: "loaded",
        mcp_limitations: [
          { name: "docs", driver: "claudeAgent", reason: "tool_filter_unsupported" },
        ],
      },
    };
    state.instances[index] = instance;
    await page.goto("./t/acme/instances/ins_bob-dev");
    await expect(page.getByTestId("t3-policy-application-state")).toHaveText("已加载");
    await expect(page.getByRole("list", { name: "实例回执中的 MCP 限制" })).toContainText(
      /docs.*claudeAgent.*tool_filter_unsupported/,
    );
    await expect(
      page.getByText("策略已生效，部分 MCP 服务不可用", { exact: true }).first(),
    ).toBeVisible();
    await expect(page.getByText("已同步", { exact: true })).toHaveCount(0);
    state.instances[index] = {
      ...instance,
      policy_application: { ...instance.policy_application, failures: ["reload_failed"] },
    };
    await page.reload();
    await expect(page.getByTestId("t3-policy-application-state")).toHaveText("应用失败");
    await expect(page.getByText("策略应用失败", { exact: true }).first()).toBeVisible();
    await expect(page.getByText("策略已生效，部分 MCP 服务不可用", { exact: true })).toHaveCount(0);
  });

  test("instance detail shows the sandbox session limit and the planned restart", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/instances/ins_bob-dev");
    const card = page.locator("[data-slot=card]").filter({ hasText: "规格与位置" });
    await expect(card.getByText("会话上限", { exact: true })).toBeVisible();
    await expect(card.getByText("计划内重启", { exact: true })).toBeVisible();
    await expect(card.getByText(/实例会在空闲时重启/)).toBeVisible();
    await page.goto("./t/acme/instances/ins_bob-old");
    await expect(page.getByText("规格与位置")).toBeVisible();
    await expect(page.getByText("会话上限", { exact: true })).toHaveCount(0);
  });

  test("instance detail lists snapshots, creates one and rebuilds from a chosen snapshot", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/instances/ins_bob-old");
    const card = page
      .locator("[data-slot=card]")
      .filter({ has: page.getByText("快照", { exact: true }) });
    await expect(card.getByRole("row")).toHaveCount(3);
    await expect(card.getByText("pack volumes: disk read error")).toBeVisible();
    await expect(card.getByText("3 GiB")).toBeVisible();
    await expect(card.getByText("共引用 5 GiB")).toBeVisible();

    const toolbar = page.getByRole("toolbar", { name: "生命周期操作" });
    await toolbar.getByRole("button", { name: "创建快照" }).click();
    await page.getByRole("alertdialog").getByRole("button", { name: "创建快照" }).click();
    await expect(page.getByText("bob-old 的快照已创建")).toBeVisible();

    await card.getByRole("button", { name: "快照 snp_1 的操作" }).click();
    await page.getByRole("menuitem", { name: "从此快照重建" }).click();
    const dialog = page.getByRole("alertdialog");
    await expect(dialog).toContainText("重建并恢复所选快照");
    await dialog.getByRole("button", { name: "重建" }).click();
    await expect
      .poll(() => state.writes.find((w) => w.key === "POST /instances/ins_bob-old:rebuild")?.body)
      .toEqual({ skip_snapshot: false, snapshot_id: "snp_1" });

    await card.getByRole("button", { name: "快照 snp_2 的操作" }).click();
    await page.getByRole("menuitem", { name: "删除" }).click();
    await page.getByRole("alertdialog").getByRole("button", { name: "删除" }).click();
    await expect.poll(() => state.snapshots["ins_bob-old"]?.length).toBe(1);
  });

  test("project tabs show the project's machines and instances", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/projects/prj_api?tab=compute");
    await expect(page.getByRole("link", { name: "carol-api" })).toBeVisible();
    await expect(page.getByRole("link", { name: "bob-dev" })).toHaveCount(0);
    await expect(page.getByRole("link", { name: "main" }).last()).toBeVisible();
  });
});

test("keeps event scroll offsets stable and exposes long details on narrow screens", async ({
  page,
}) => {
  await page.setViewportSize({ width: 375, height: 760 });
  await mockApi(page, { persona: "tenantAdmin" });
  const detail = "Long detail ".repeat(40);
  const items = Array.from({ length: 1000 }, (_, seq) => ({
    seq,
    created_at: "2026-10-25T09:01:00Z",
    type: seq % 2 ? "instance.warning" : "instance.updated",
    data:
      seq % 2
        ? { code: "LONG_CODE".repeat(10), message: detail + seq }
        : { state: "failed", status_reason: "FAILED", status_message: detail + seq },
  }));
  await page.route(/\/instances\/ins_bob-dev\/events(\?|$)/, (route) =>
    route.fulfill({ json: { items } }),
  );
  await page.goto("./t/acme/instances/ins_bob-dev");
  await page.getByRole("tab", { name: "事件", exact: true }).click();
  const list = page.locator("ol").filter({ hasText: "Long detail" }).first();
  await expect(list).toBeVisible();
  const viewport = list.locator("..");
  for (const index of [0, 500, 992, 0]) {
    await viewport.evaluate((el, offset) => {
      el.scrollTop = offset;
    }, index * 56);
    await expect(list.getByTitle("FAILED: " + detail + index, { exact: true })).toBeAttached();
    await expect(
      list.getByTitle("LONG_CODE".repeat(10) + ": " + detail + (index + 1), { exact: true }),
    ).toBeAttached();
    const metrics = await viewport.evaluate((el) => ({
      offset: el.scrollTop,
      height: el.scrollHeight,
      rows: [
        ...new Set(
          Array.from(el.querySelectorAll("li"), (row) => row.getBoundingClientRect().height),
        ),
      ],
    }));
    expect(metrics).toEqual({ offset: index * 56, height: 56000, rows: [56] });
  }
});
