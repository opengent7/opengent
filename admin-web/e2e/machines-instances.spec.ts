import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";

test.describe("machines", () => {
  test("connects a Docker host through the wizard and waits for the node", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/targets");
    await page.getByRole("button", { name: "接入机器" }).first().click();
    const dialog = page.getByRole("dialog");
    await expect(dialog.getByRole("button", { name: /SSH/ })).toBeEnabled();
    await dialog.getByRole("button", { name: "下一步" }).click();
    await dialog.getByLabel("名称").fill("edge");
    await dialog.getByLabel("标签").fill("zone=sh-a");
    await dialog.getByRole("button", { name: "下一步" }).click();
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
    await dialog.getByRole("button", { name: "下一步" }).click();
    await dialog.getByLabel("名称").fill("prod");
    await dialog.getByRole("button", { name: "下一步" }).click();
    await dialog.getByRole("button", { name: "创建并生成安装命令" }).click();

    const command = dialog.getByLabel("安装命令");
    await expect(command).toHaveValue(/helm upgrade --install opengent-operator/);
    await expect(command).toHaveValue(/--set-file registration\.token=/);
    await expect(command).not.toHaveValue(/registration\.token='?ogn/);
    await expect(dialog.getByText(/装有 helm 与 curl/)).toBeVisible();
    await expect(dialog.getByRole("listitem").filter({ hasText: "集群上报并就绪" })).toBeVisible();
    await dialog.getByRole("button", { name: "查看机器" }).click({ timeout: 15_000 });
    await expect(page).toHaveURL(/\/t\/acme\/targets\/tgt_prod$/);

    // 集群作为一个节点接入；集群明细展示版本、节点、StorageClass 与 RuntimeClass，不再提供添加节点。
    await expect(page.getByText("prod-cluster")).toBeVisible();
    await expect(page.getByText(/Kubernetes v1\.36\.2\+k3s1，1 \/ 2 个节点就绪/)).toBeVisible();
    await expect(page.getByRole("row", { name: /k3s-b/ }).getByText("未就绪")).toBeVisible();
    await expect(page.getByText("local-path · 默认")).toBeVisible();
    await expect(page.getByText("gvisor (runsc)")).toBeVisible();
    await expect(page.getByRole("button", { name: "添加节点" })).toHaveCount(0);
  });

  test("connects a Kubernetes cluster through the API and lists missing permissions", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/targets");
    await page.getByRole("button", { name: "接入机器" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("button", { name: /Kubernetes/ }).click();
    await dialog.getByRole("button", { name: "API 直连（填写凭据）" }).click();
    await dialog.getByRole("button", { name: "下一步" }).click();
    await dialog.getByLabel("名称").fill("direct");
    await dialog.getByRole("button", { name: "下一步" }).click();
    await dialog.getByRole("button", { name: "创建并填写凭据" }).click();

    await expect(dialog.getByLabel("最小权限 RBAC 清单")).toHaveValue(/opengent-platform/);
    await dialog.getByLabel("API Server 地址").fill("https://203.0.113.10:6443");
    await dialog.getByLabel("CA 证书（PEM）").fill("-----BEGIN CERTIFICATE-----");
    await dialog.getByLabel("ServiceAccount Token").fill("sa-token-9xYz");
    await dialog.getByRole("button", { name: "保存并校验" }).click();
    await expect(dialog.getByText("缺少 1 项权限")).toBeVisible();
    await expect(dialog.getByRole("list", { name: "缺少的权限" })).toContainText(
      "create daemonsets.apps in opengent-system",
    );
    expect(state.targets.find((x) => x.id === "tgt_direct")?.access_mode).toBe("api");
    expect(
      state.writes.find((w) => w.key === "PUT /targets/tgt_direct/k8s-credential")?.body,
    ).toMatchObject({
      kind: "token",
      api_server: "https://203.0.113.10:6443",
    });
    await dialog.getByRole("button", { name: "稍后完成" }).click();

    // 详情页：凭据摘要不含 Token，重新校验后通过；API 直连的机器不生成安装命令。
    await page.goto("./t/acme/targets/tgt_direct");
    await expect(page.getByText("••••9xYz")).toBeVisible();
    await expect(page.getByRole("button", { name: "生成安装命令" })).toHaveCount(0);
    await page.getByRole("button", { name: "重新校验" }).click();
    await expect(page.getByText("校验通过（v1.31.2）")).toBeVisible();
    // 不影响健康的告警：隧道组件缺少 og-registry 权限，提示重新执行 RBAC 清单（第 86 项）。
    await expect(page.getByText("自定义镜像的实例无法在该集群启动")).toBeVisible();
    await expect(page.getByText(/重新获取 RBAC 清单并在集群中执行/)).toBeVisible();

    // 在线轮换：新凭据未通过校验时继续使用原凭据，并列出新凭据缺少的权限。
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

  test("connects a sandbox platform and checks its API key", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/targets");
    await page.getByRole("button", { name: "接入机器" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("button", { name: /沙箱平台/ }).click();
    await dialog.getByRole("button", { name: "OpenSandbox", exact: true }).click();
    await expect(dialog.getByRole("button", { name: "下一步" })).toBeDisabled();
    await dialog.getByLabel("平台 API 地址").fill("http://10.0.0.5:8090");
    await dialog.getByLabel("并发限额").fill("3");
    await dialog.getByRole("button", { name: "下一步" }).click();
    await dialog.getByLabel("名称").fill("osb");
    await dialog.getByRole("button", { name: "下一步" }).click();
    await dialog.getByRole("button", { name: "创建并填写凭据" }).click();
    expect(state.writes.find((w) => w.key === "POST /targets")?.body).toMatchObject({
      type: "sandbox",
      sandbox: {
        driver: "opensandbox",
        hosting: "self-hosted",
        endpoint: "http://10.0.0.5:8090",
        max_concurrency: 3,
      },
    });

    await dialog.getByLabel("API Key").fill("bad-key-1111");
    await dialog.getByRole("button", { name: "保存并校验" }).click();
    await expect(dialog.getByText("API Key 被拒绝")).toBeVisible();
    await dialog.getByLabel("API Key").fill("good-key");
    await dialog.getByRole("button", { name: "保存并校验" }).click();
    await expect(dialog.getByText("校验通过")).toBeVisible();
    await dialog.getByRole("button", { name: "查看机器" }).click();

    // 详情页：平台配置与并发占用，没有节点与安装命令；健康时失败的新 Key 不替换。
    await expect(page).toHaveURL(/targets\/tgt_osb/);
    await expect(page.getByText("http://10.0.0.5:8090")).toBeVisible();
    await expect(page.getByText("0 / 3")).toBeVisible();
    await expect(page.getByText("••••-key")).toBeVisible();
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
    await dialog.getByRole("button", { name: "E2B 兼容", exact: true }).click();
    // E2B Embed 只提供 HTTP：只允许私有 / 回环 IP。
    await dialog.getByLabel("平台 API 地址").fill("http://e2b.example.com:3000");
    await expect(
      dialog.getByText("E2B 平台只能经 https 访问，或使用私有 / 回环 IP 上的 http。"),
    ).toBeVisible();
    await expect(dialog.getByRole("button", { name: "下一步" })).toBeDisabled();
    await dialog.getByLabel("平台 API 地址").fill("http://192.168.31.234:3000");
    await dialog.getByLabel("沙箱流量地址").fill("http://192.168.31.234:3002");
    await dialog.getByLabel("并发限额").fill("4");
    await dialog.getByRole("button", { name: "下一步" }).click();
    await dialog.getByLabel("名称").fill("embed");
    await dialog.getByRole("button", { name: "下一步" }).click();
    await dialog.getByRole("button", { name: "创建并填写凭据" }).click();
    expect(state.writes.find((w) => w.key === "POST /targets")?.body).toMatchObject({
      type: "sandbox",
      sandbox: {
        driver: "e2b",
        endpoint: "http://192.168.31.234:3000",
        sandbox_url: "http://192.168.31.234:3002",
        max_concurrency: 4,
      },
    });
    await dialog.getByLabel("API Key").fill("good-key");
    await dialog.getByRole("button", { name: "保存并校验" }).click();
    await expect(dialog.getByText("校验通过")).toBeVisible();
    await dialog.getByRole("button", { name: "查看机器" }).click();

    await expect(page).toHaveURL(/targets\/tgt_embed/);
    await expect(page.getByText("http://192.168.31.234:3002")).toBeVisible();
    const template = page
      .getByRole("listitem")
      .filter({ hasText: "registry.example.com/opengent/runtime:1.0.0" });
    await expect(template.getByText("2 vCPU · 4096 MiB")).toBeVisible();
    await expect(template.getByText("就绪", { exact: true })).toBeVisible();
  });

  test("switches an E2B target to platform-native egress after reviewing the losses", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/targets");
    await page.getByRole("button", { name: "接入机器" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("button", { name: /沙箱平台/ }).click();
    await dialog.getByRole("button", { name: "E2B 兼容", exact: true }).click();
    await dialog.getByLabel("平台 API 地址").fill("http://192.168.31.234:3000");
    await dialog.getByLabel("并发限额").fill("2");
    await dialog.getByRole("button", { name: "下一步" }).click();
    await dialog.getByLabel("名称").fill("native");
    await dialog.getByRole("button", { name: "下一步" }).click();
    await dialog.getByRole("button", { name: "创建并填写凭据" }).click();
    await dialog.getByLabel("API Key").fill("good-key");
    await dialog.getByRole("button", { name: "保存并校验" }).click();
    await expect(dialog.getByText("校验通过")).toBeVisible();
    await dialog.getByRole("button", { name: "查看机器" }).click();
    await expect(page).toHaveURL(/targets\/tgt_native/);

    // 默认经平台出站；选择平台原生后展示翻译结果与损失，确认后才能保存。
    await expect(page.getByRole("button", { name: "经平台" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    await page.getByRole("button", { name: "平台原生" }).click();
    const losses = page.getByRole("list", { name: "翻译损失" });
    await expect(
      losses.getByText("部分端口不可达：平台只在 80 与 443 端口上按域名匹配"),
    ).toBeVisible();
    await expect(losses.getByText("git.example.com:22")).toBeVisible();
    await expect(page.getByText("没有拦截记录")).toBeVisible();
    await expect(page.getByText("放行 3 个域名，另放行 2 个平台地址。")).toBeVisible();
    const save = page.getByRole("button", { name: "保存" });
    await expect(save).toBeDisabled();
    await page.getByRole("checkbox", { name: /我接受下方的翻译损失/ }).click();
    await save.click();
    await expect(page.getByText("出站方式已保存")).toBeVisible();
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
      "尚未上报，暂停调度。请检查或升级 Node Agent。",
    );
    await expect(page.getByRole("row", { name: /failed-host/ })).toContainText(
      "防护故障，暂停调度。请检查节点日志并恢复防火墙。",
    );
  });
});

test.describe("instances", () => {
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

    await toolbar.getByRole("button", { name: "立即删除" }).click();
    const dialog = page.getByRole("alertdialog");
    await expect(dialog.getByRole("button", { name: "立即删除" })).toBeDisabled();
    await dialog.getByLabel("输入 bob-old 以确认").fill("bob-old");
    await dialog.getByRole("button", { name: "立即删除" }).click();
    await expect.poll(() => state.instances.some((i) => i.id === "ins_bob-old")).toBe(false);
  });

  test("instance detail shows the sandbox session limit and the planned restart", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/instances/ins_bob-dev");
    const card = page.locator("[data-slot=card]").filter({ hasText: "规格与位置" });
    await expect(card.getByText("会话上限", { exact: true })).toBeVisible();
    await expect(card.getByText("计划内重启", { exact: true })).toBeVisible();
    await expect(card.getByText(/实例空闲时自动重启/)).toBeVisible();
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

    // 创建快照：确认后以 202 操作展示进度。
    const toolbar = page.getByRole("toolbar", { name: "生命周期操作" });
    await toolbar.getByRole("button", { name: "创建快照" }).click();
    await page.getByRole("alertdialog").getByRole("button", { name: "创建快照" }).click();
    await expect(page.getByText("bob-old 的快照已创建")).toBeVisible();

    // 从可用的快照重建：确认对话框说明会回到该快照，请求带 snapshot_id。
    await card.getByRole("button", { name: "快照 snp_1 的操作" }).click();
    await page.getByRole("menuitem", { name: "从此快照重建" }).click();
    const dialog = page.getByRole("alertdialog");
    await expect(dialog).toContainText("恢复到所选快照的数据");
    await dialog.getByRole("button", { name: "重建" }).click();
    await expect
      .poll(() => state.writes.find((w) => w.key === "POST /instances/ins_bob-old:rebuild")?.body)
      .toEqual({ skip_snapshot: false, snapshot_id: "snp_1" });

    // 删除失败的快照（可用的与失败的都能删除，进行中的不能）。
    await card.getByRole("button", { name: "快照 snp_2 的操作" }).click();
    await page.getByRole("menuitem", { name: "删除" }).click();
    await page.getByRole("alertdialog").getByRole("button", { name: "删除" }).click();
    await expect.poll(() => state.snapshots["ins_bob-old"]?.length).toBe(1);
  });

  test("project tabs show the project's machines and instances", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/projects/prj_api?tab=instances");
    await expect(page.getByRole("link", { name: "carol-api" })).toBeVisible();
    await expect(page.getByRole("link", { name: "bob-dev" })).toHaveCount(0);
    await page.getByRole("tab", { name: "可用机器" }).click();
    await expect(page.getByRole("link", { name: "main" })).toBeVisible();
  });
});
