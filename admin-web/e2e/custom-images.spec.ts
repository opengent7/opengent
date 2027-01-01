import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";
import { LOG_LINES, mockCustomImages, seedBlockedImage } from "./mockCustomImages";

test.describe("custom images", () => {
  test("creates an image, previews the Dockerfile, builds it and follows the log", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const images = await mockCustomImages(page);
    await page.goto("./t/acme");
    await page.getByRole("link", { name: "镜像与模板" }).click();
    await expect(page).toHaveURL(/\/t\/acme\/config\/custom-images$/);
    await expect(page.getByText("还没有自定义镜像", { exact: true })).toBeVisible();
    await expect(page.getByRole("region", { name: "官方预设" })).toBeVisible();

    await page.getByRole("link", { name: "新建镜像" }).click();
    await expect(page).toHaveURL(/\/config\/custom-images\/new$/);
    await page.getByLabel("名称", { exact: true }).fill("Java 21");
    await page.getByLabel("Key", { exact: true }).fill("java-21");
    await page.getByLabel("系统包（apt）").fill("postgresql-client");
    await page.getByRole("button", { name: "添加命令" }).click();
    await page.getByLabel("第 1 条命令", { exact: true }).fill("echo ready");
    const preview = page.getByRole("region", { name: "Dockerfile" });
    await expect(preview).toContainText("install -y --no-install-recommends 'postgresql-client'");
    await expect(preview).toContainText('"echo ready"');
    await expect(preview).toContainText(
      'ENTRYPOINT ["tini", "--", "/opt/opengent/runtime/og-init"]',
    );
    await expect(page.getByText("配方有效")).toBeVisible();
    await page.getByRole("button", { name: "创建", exact: true }).click();

    await expect(page).toHaveURL(/\/config\/custom-images\/cim_\d+$/);
    await expect(page.getByRole("heading", { name: "Java 21" })).toBeVisible();
    expect(images.writes.find((w) => w.key === "POST /custom-images")?.body).toMatchObject({
      key: "java-21",
      name: "Java 21",
      spec: { version: 1, apt: ["postgresql-client"], run: ["echo ready"] },
    });

    images.buildError = { status: 503, code: "BUILD_SERVICE_UNAVAILABLE" };
    await page.getByRole("button", { name: "构建", exact: true }).first().click();
    const dialog = page.getByRole("dialog", { name: "构建 Java 21" });
    await dialog.getByRole("button", { name: "开始构建" }).click();
    await expect(dialog.getByRole("alert")).toContainText("平台未开启镜像构建，请联系平台管理员。");

    images.buildError = undefined;
    await dialog.getByRole("button", { name: "开始构建" }).click();
    await expect(dialog).toBeHidden();
    await expect(page).toHaveURL(/tab=builds/);
    const row = page.getByRole("row", { name: /cib_\d+/ });
    await expect(row).toContainText("排队中");
    await expect(row).toContainText("rt-1.4.0");
    await expect(row.getByRole("button", { name: "取消构建" })).toBeVisible();

    await row.getByRole("link", { name: /cib_\d+/ }).click();
    await expect(page).toHaveURL(/\/config\/custom-images\/builds\/cib_\d+$/);
    const log = page.getByRole("log", { name: "构建日志" });
    await expect(log).toContainText(LOG_LINES.join(""), { useInnerText: true });
    await expect(page.getByText("已结束")).toBeVisible();
    await expect(
      page.getByRole("heading", { name: "构建", exact: true, level: 1 }).locator(".."),
    ).toContainText("已构建");
    await expect(page.getByText("镜像已推送，扫描结果尚未判定")).toBeVisible();
    await expect(page.getByRole("button", { name: "取消构建" })).toBeHidden();
  });

  test("a scan-blocked build is waived with a reason, then the revision is published", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const images = await mockCustomImages(page);
    const { image, build } = seedBlockedImage(images);
    await page.goto(`./t/acme/config/custom-images/${image.id}?tab=revisions`);

    const targets = page.getByRole("table", { name: "各 Runtime 版本上的构建" });
    await expect(targets.getByRole("row", { name: /rt-1\.4\.0/ })).toContainText("被阻断");
    const revision = page.getByRole("row", { name: /^r1\b/ });
    await revision.getByRole("button", { name: "发布" }).click();
    let dialog = page.getByRole("alertdialog", { name: "发布修订 1" });
    await dialog.getByRole("button", { name: "发布" }).click();
    await expect(dialog.getByRole("alert")).toContainText("该修订最近一次构建被漏洞扫描阻断");
    await dialog.getByRole("link", { name: `查看构建 ${build.id}` }).click();
    await expect(page).toHaveURL(new RegExp(`/builds/${build.id}\\?tab=scan$`));

    await expect(page.getByText("新增层有 1 个达到阈值的漏洞，构建被阻断")).toBeVisible();
    const findings = page.getByRole("region", { name: "漏洞明细" });
    await expect(findings.getByRole("row", { name: /CVE-2019-10744/ })).toContainText("触发阻断");
    await expect(findings.getByRole("row", { name: /CVE-2023-4911/ })).toContainText("基础层");
    await findings.getByRole("combobox", { name: "所在层" }).click();
    await page.getByRole("option", { name: "新增层" }).click();
    await expect(page).toHaveURL(/layer=added/);
    await expect(findings.getByRole("row", { name: /CVE-2023-4911/ })).toHaveCount(0);

    await page.getByRole("button", { name: "豁免", exact: true }).click();
    dialog = page.getByRole("dialog", { name: "豁免扫描阻断", exact: true });
    await dialog.getByRole("button", { name: "确认豁免" }).click();
    await expect(dialog.getByText("原因为 1–500 个字符")).toBeVisible();
    await dialog.getByLabel("豁免原因").fill("lodash 只在构建脚本中使用，已评估");
    await dialog.getByRole("button", { name: "确认豁免" }).click();
    await expect(dialog).toBeHidden();
    expect(
      images.writes.find((w) => w.key === `POST /custom-image-builds/${build.id}:waive-scan`)?.body,
    ).toEqual({ reason: "lodash 只在构建脚本中使用，已评估" });
    await expect(page.getByText("已豁免扫描阻断", { exact: true }).first()).toBeVisible();
    await expect(page.getByText("原因：lodash 只在构建脚本中使用，已评估")).toBeVisible();
    await expect(
      page.getByRole("heading", { name: "构建", exact: true, level: 1 }).locator(".."),
    ).toContainText("成功");

    await page.getByRole("link", { name: image.name }).click();
    await page.getByRole("tab", { name: "修订" }).click();
    await revision.getByRole("button", { name: "发布" }).click();
    dialog = page.getByRole("alertdialog", { name: "发布修订 1" });
    const rollout = dialog.getByRole("group", { name: "使用该镜像的实例何时换到新修订" });
    await expect(rollout.getByRole("button", { name: "下次启动时切换" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    await rollout.getByRole("button", { name: "空闲时重启切换" }).click();
    await dialog.getByRole("button", { name: "发布" }).click();
    await expect(dialog).toBeHidden();
    expect(
      images.writes.findLast((w) => w.key === `POST /custom-images/${image.id}:publish`)?.body,
    ).toEqual({ revision: 1, rollout: "when_idle" });
    await expect(page.getByText("已发布 r1")).toBeVisible();
    await expect(targets.getByRole("row", { name: /rt-1\.4\.0/ })).toContainText(build.id);
    await expect(revision.getByRole("button", { name: "发布" })).toHaveCount(0);

    await page.goto("./t/acme/projects/prj_web?tab=images");
    await expect(page.getByText("新实例默认使用：平台标准镜像")).toBeVisible();
    const imageCard = page.locator("[data-slot=card]").filter({ hasText: "项目默认镜像" });
    await imageCard.getByRole("combobox", { name: "项目默认镜像" }).click();
    await page.getByRole("option", { name: `${image.name} (${image.key})` }).click();
    await imageCard.getByRole("button", { name: "保存" }).click();
    await expect(page.getByText("镜像设置已保存")).toBeVisible();
    expect(images.writes.find((w) => w.key === "PATCH /projects/prj_web")?.body).toEqual({
      default_custom_image_id: image.id,
    });
    await expect(page.getByText(`新实例默认使用：${image.name}`)).toBeVisible();
    await expect(page.getByText("来自项目默认镜像。")).toBeVisible();
    await expect(
      page
        .getByRole("region", { name: "可选的镜像" })
        .getByRole("row", { name: new RegExp(image.name) }),
    ).toContainText("项目默认");
    await page.goto(`./t/acme/config/custom-images/${image.id}?tab=revisions`);

    await page.getByRole("button", { name: "弃用" }).click();
    dialog = page.getByRole("alertdialog", { name: "弃用镜像？" });
    await dialog.getByRole("button", { name: "弃用" }).click();
    await expect(dialog).toBeHidden();
    await expect(page.getByRole("heading", { name: image.name }).locator("..")).toContainText(
      "已弃用",
    );
    await expect(revision.getByRole("button", { name: "发布" })).toBeVisible();

    await page.goto("./t/acme/projects/prj_web?tab=images");
    await expect(page.getByText("配置的默认镜像已不可用")).toBeVisible();
    await expect(page.getByText("新实例默认使用：平台标准镜像")).toBeVisible();
  });

  test("tenant image policy keeps choices within the platform floor", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const images = await mockCustomImages(page);
    images.policy.platform_floor = {
      block_severity: "HIGH",
      block_unfixed: false,
      allow_waiver: false,
    };
    images.policy.effective = { block_severity: "HIGH", block_unfixed: false, allow_waiver: false };
    images.policy.scan_block_severity = "HIGH";
    images.policy.allow_scan_waiver = false;
    await page.goto("./t/acme/settings?tab=images");
    const sheet = page.getByRole("dialog", { name: "镜像默认与策略" });
    await expect(sheet.getByRole("button", { name: "仅严重" })).toBeDisabled();
    await expect(sheet.getByRole("switch", { name: "允许豁免" })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    const policy = sheet.getByRole("region", { name: "自定义镜像策略" });
    await policy.getByRole("button", { name: "中危及以上" }).click();
    await expect(sheet.getByRole("button", { name: "保存" })).toHaveCount(1);
    await sheet.getByRole("button", { name: "保存" }).click();
    await expect(page.getByText("设置已保存")).toBeVisible();
    expect(images.writes.find((w) => w.key === "PUT /tenants/acme/image-policy")?.body).toEqual({
      require_project_approval: true,
      scan_block_severity: "MEDIUM",
      scan_block_unfixed: false,
      allow_scan_waiver: false,
      build_before_approval: true,
      secret_scan_scope: "files_env_run",
      verification_mode: "first_build_per_revision",
      require_tenant_image_verification: false,
      blocked_runtime_action: "fallback",
      blocked_runtime_grace_hours: 24,
      upgrade_when_image_not_ready: "error",
      revision_rollout: "on_next_start",
    });
  });

  test("tenant image switches stay within the platform limits", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const images = await mockCustomImages(page);
    images.policy.switch_floor = {
      verification_min_mode: "first_build_per_revision",
      allow_blocked_runtime_stay: true,
      blocked_runtime_max_grace_hours: 48,
    };
    await page.goto("./t/acme/settings?tab=images");
    const sheet = page.getByRole("dialog", { name: "镜像默认与策略" });
    await sheet.getByRole("button", { name: "高级构建与发布规则" }).click();
    const switches = sheet.getByRole("group", { name: "构建与发布" });
    await expect(switches.getByRole("button", { name: "不验证" })).toBeDisabled();
    await switches.getByRole("switch", { name: "待审批的修订可以先构建" }).click();
    await switches.getByRole("button", { name: "每次构建" }).click();
    await switches.getByLabel("回退前等待（小时）").fill("72");
    await expect(switches.getByText("必须是 1–48 之间的整数")).toBeVisible();
    await expect(sheet.getByRole("button", { name: "保存" })).toBeDisabled();
    await switches.getByLabel("回退前等待（小时）").fill("36");
    await switches.getByRole("button", { name: "保留原版本" }).click();
    await expect(switches.getByLabel("回退前等待（小时）")).toHaveCount(0);
    await switches.getByRole("button", { name: "先构建，稍后升级" }).click();
    await switches.getByRole("button", { name: "空闲时重启切换" }).click();
    await sheet.getByRole("button", { name: "保存" }).click();
    await expect(page.getByText("设置已保存")).toBeVisible();
    expect(
      images.writes.find((w) => w.key === "PUT /tenants/acme/image-policy")?.body,
    ).toMatchObject({
      build_before_approval: false,
      verification_mode: "every_build",
      blocked_runtime_action: "stay",
      blocked_runtime_grace_hours: 36,
      upgrade_when_image_not_ready: "wait",
      revision_rollout: "when_idle",
    });
    await expect(
      switches.getByRole("switch", { name: "待审批的修订可以先构建" }),
    ).not.toBeChecked();
    await expect(switches.getByRole("button", { name: "每次构建" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    await expect(switches.getByRole("button", { name: "保留原版本" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    await expect(switches.getByRole("button", { name: "先构建，稍后升级" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    await expect(switches.getByRole("button", { name: "空闲时重启切换" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    await expect(sheet.getByRole("button", { name: "保存" })).toBeDisabled();
  });

  test("the tenant default image applies to projects without a default", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const images = await mockCustomImages(page);
    const { image } = seedBlockedImage(images);
    image.published_revision = 1;
    await page.goto("./t/acme/settings?tab=images");
    const sheet = page.getByRole("dialog", { name: "镜像默认与策略" });
    const card = sheet.getByRole("region", { name: "租户默认镜像" });
    await card.getByRole("combobox", { name: "默认镜像" }).click();
    await page.getByRole("option", { name: `${image.name} (${image.key})` }).click();
    await sheet.getByRole("button", { name: "保存" }).click();
    await expect(page.getByText("设置已保存")).toBeVisible();
    expect(images.writes.find((w) => w.key === "PATCH /tenants/acme")?.body).toEqual({
      default_custom_image_id: image.id,
    });

    await page.goto("./t/acme/projects/prj_web?tab=environment");
    await expect(page.getByText(`新实例默认使用：${image.name}`)).toBeVisible();
    await expect(page.getByText("项目没有设置默认镜像，使用租户默认镜像。")).toBeVisible();

    const imageCard = page
      .locator("[data-slot=card]")
      .filter({ hasText: "允许成员选择平台标准镜像" });
    await imageCard.getByRole("switch", { name: "允许成员选择平台标准镜像" }).click();
    await imageCard.getByRole("button", { name: "保存" }).click();
    await expect(page.getByText("镜像设置已保存")).toBeVisible();
    expect(images.writes.findLast((w) => w.key === "PATCH /projects/prj_web")?.body).toEqual({
      standard_image_choice: true,
    });
    await expect(page.getByRole("switch", { name: "允许成员选择平台标准镜像" })).toBeChecked();
  });

  test("super admins set image build limits and the scan floor", async ({ page }) => {
    await mockApi(page, { persona: "superAdmin" });
    const images = await mockCustomImages(page);
    await page.goto("./platform");
    await page.getByRole("link", { name: "镜像构建" }).click();
    await expect(page).toHaveURL(/\/platform\/image-build$/);
    await page.getByLabel("每租户并发构建").fill("2");
    await page.getByRole("button", { name: "高危及以上" }).click();
    await page.getByRole("button", { name: "保存" }).click();
    await expect(page.getByText("设置已保存")).toBeVisible();
    expect(
      images.writes.find((w) => w.key === "PUT /platform/image-build-settings")?.body,
    ).toMatchObject({ max_concurrent_per_tenant: 2, scan_min_block_severity: "HIGH" });

    await page
      .getByRole("group", { name: "在线验证频率下限" })
      .getByRole("button", { name: "每次构建" })
      .click();
    await page.getByRole("switch", { name: "允许租户在 Runtime 被拉黑时保留原版本" }).click();
    await page.getByLabel("回退等待上限（小时）").fill("72");
    await page.getByRole("button", { name: "只读" }).click();
    await page.getByTestId("image-build-advanced-ops").getByRole("button").first().click();
    await page.getByRole("switch", { name: "逐次审计仓库令牌的签发" }).click();
    await page.getByLabel("SSH：rootfs 不再被引用后保留（小时）").fill("0");
    await expect(page.getByText("必须是 1–8760 之间的整数")).toBeVisible();
    await expect(page.getByRole("button", { name: "保存" })).toBeDisabled();
    await page.getByLabel("SSH：rootfs 不再被引用后保留（小时）").fill("48");
    await page.getByRole("button", { name: "保存" }).click();
    await expect(page.getByText("设置已保存").first()).toBeVisible();
    expect(
      images.writes.findLast((w) => w.key === "PUT /platform/image-build-settings")?.body,
    ).toMatchObject({
      verification_min_mode: "every_build",
      allow_blocked_runtime_stay: true,
      blocked_runtime_max_grace_hours: 72,
      super_admin_tenant_image_access: "read_only",
      audit_registry_tokens: true,
      notify_existing_k8s_warnings: false,
      node_image_gc: {
        min_idle_minutes: 60,
        max_idle_hours: 168,
        max_cache_gib: 20,
        rootfs_unreferenced_hours: 48,
      },
    });

    seedBlockedImage(images);
    await page.getByRole("tab", { name: "构建队列" }).click();
    await expect(page).toHaveURL(/tab=queue/);
    const row = page.getByRole("row", { name: /cib_seed/ });
    await expect(row).toContainText("Acme");
    await expect(row).toContainText("IMAGE_SCAN_BLOCKED");
    await page.getByRole("combobox", { name: "状态" }).click();
    await page.getByRole("option", { name: "进行中" }).click();
    await expect(page).toHaveURL(/status=active/);
    await expect(page.getByText("没有符合条件的构建")).toBeVisible();
  });

  test("instances using an image come from the server filter; a fallback explains its reason", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    const images = await mockCustomImages(page);
    const { image } = seedBlockedImage(images);
    image.published_revision = 1;
    const base = state.instances[0]!;
    state.instances.push(
      {
        ...base,
        id: "ins_img-user",
        name: "img-user",
        custom_image_id: image.id,
        custom_image_build_id: "cib_ok",
      },
      {
        ...base,
        id: "ins_img-next",
        name: "img-next",
        pending_image: { custom_image_id: image.id },
      },
      {
        ...base,
        id: "ins_fell-back",
        name: "fell-back",
        image_warning: {
          code: "custom_image_unavailable",
          custom_image_id: image.id,
          runtime_version_id: "rtv_2",
          reason: "build_failed",
          occurred_at: "2026-10-23T08:00:00Z",
        },
      },
    );
    const filtered = page.waitForRequest(
      (r) => r.url().includes(`/instances?`) && r.url().includes(`custom_image_id=${image.id}`),
    );
    await page.goto(`./t/acme/config/custom-images/${image.id}?tab=instances`);
    await filtered;
    await expect(page.getByRole("link", { name: "img-user" })).toBeVisible();
    await expect(page.getByRole("link", { name: "img-next" })).toBeVisible();
    await expect(page.getByText("下次启动切换到该镜像")).toBeVisible();
    await expect(page.getByRole("link", { name: "bob-dev" })).toHaveCount(0);
    await expect(page.getByRole("link", { name: "fell-back" })).toHaveCount(0);
  });

  test("project admins see why an instance fell back to the standard image", async ({ page }) => {
    const state = await mockApi(page, { persona: "projectAdmin" });
    const images = await mockCustomImages(page);
    const { image } = seedBlockedImage(images);
    state.instances.push({
      ...state.instances[0]!,
      id: "ins_fell-back",
      name: "fell-back",
      image_warning: {
        code: "custom_image_unavailable",
        custom_image_id: image.id,
        runtime_version_id: "rtv_2",
        reason: "build_failed",
        occurred_at: "2026-10-23T08:00:00Z",
      },
    });
    await page.goto("./t/acme/instances/ins_fell-back");
    await expect(page.getByText("已改用平台标准镜像")).toBeVisible();
    await expect(page.getByText(/构建失败/)).toBeVisible();
  });

  test("super admins outside the tenant are read-only when the platform says so", async ({
    page,
  }) => {
    await mockApi(page, { persona: "superAdmin" });
    const images = await mockCustomImages(page);
    images.buildSettings.super_admin_tenant_image_access = "read_only";
    const { image } = seedBlockedImage(images);
    await page.goto("./t/acme/config/custom-images");
    await expect(page.getByText("只读", { exact: true })).toBeVisible();
    await expect(page.getByRole("link", { name: "新建镜像" })).toHaveCount(0);

    await page.goto(`./t/acme/config/custom-images/${image.id}?tab=builds`);
    await expect(page.getByRole("row", { name: /cib_seed/ })).toBeVisible();
    await expect(page.getByRole("button", { name: "构建", exact: true })).toHaveCount(0);
    await page.getByRole("tab", { name: "设置" }).click();
    const saveButtons = page.getByRole("button", { name: "保存" });
    await expect(saveButtons).toHaveCount(1);
    await expect(saveButtons.first()).toBeDisabled();

    await page.goto("./t/acme/settings?tab=images");
    const sheet = page.getByRole("dialog", { name: "镜像默认与策略" });
    const policy = sheet.getByRole("region", { name: "自定义镜像策略" });
    await expect(policy.getByText("只读", { exact: true })).toBeVisible();
    await expect(
      policy.getByRole("switch", { name: "项目自用镜像的修订需要审批" }),
    ).toHaveAttribute("aria-disabled", "true");
    const sheetSave = sheet.getByRole("button", { name: "保存" });
    await expect(sheetSave).toHaveCount(1);
    await expect(sheetSave).toBeDisabled();
  });

  test("project admins see the menu but cannot create tenant-wide images", async ({ page }) => {
    await mockApi(page, { persona: "projectAdmin" });
    await mockCustomImages(page);
    await page.goto("./t/acme/config/custom-images");
    await expect(page.getByRole("link", { name: "自定义镜像", exact: true }).first()).toBeVisible();
    await page.getByRole("link", { name: "新建镜像" }).click();
    await expect(page).toHaveURL(/\/config\/custom-images\/new$/);
    await expect(page.getByRole("button", { name: "租户公用" })).toBeDisabled();
    await expect(page.getByRole("button", { name: "项目自用" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
  });

  test("launches template builder pre-filled from a starter preset card and launches create instance from standard runtime card", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await mockCustomImages(page);
    await page.goto("./t/acme/config/custom-images");

    const presetsSection = page.getByRole("region", { name: "官方预设" });
    await expect(presetsSection).toBeVisible();
    await presetsSection.getByRole("button", { name: "查看 Python 与 uv 详情" }).click();
    const sheet = page.getByRole("dialog");
    await expect(sheet.getByText("预装工具与依赖")).toBeVisible();
    await sheet.getByRole("link", { name: "使用预设" }).click();

    await expect(page).toHaveURL(/\/config\/custom-images\/new\?preset=python-uv$/);
    await expect(page.getByLabel("名称", { exact: true })).toHaveValue("Python 与 uv");
    await expect(page.getByLabel("Key", { exact: true })).toHaveValue("python-uv");
    await expect(page.getByLabel("系统包（apt）")).toHaveValue("python3-venv");

    await page.goto("./t/acme/config/custom-images?catalog=presets");
    await page
      .getByRole("region", { name: "官方预设" })
      .getByRole("link", { name: "创建实例" })
      .first()
      .click();
    await expect(page).toHaveURL(/\/t\/acme\/instances\?create=true&template=__standard__/);
    await expect(page.getByRole("heading", { name: "新建实例" })).toBeVisible();
    await expect(page.getByRole("radio", { name: /平台标准镜像/ })).toHaveAttribute(
      "aria-checked",
      "true",
    );
  });
});
