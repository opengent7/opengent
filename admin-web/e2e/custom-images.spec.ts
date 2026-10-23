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
    await page.getByRole("link", { name: "自定义镜像" }).click();
    await expect(page).toHaveURL(/\/t\/acme\/config\/custom-images$/);
    await expect(page.getByText("还没有自定义镜像", { exact: true })).toBeVisible();

    // 新建：基本信息 + 规范，右侧实时渲染 Dockerfile。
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
    await expect(page.getByText("规范有效")).toBeVisible();
    await page.getByRole("button", { name: "创建", exact: true }).click();

    await expect(page).toHaveURL(/\/config\/custom-images\/cim_\d+$/);
    await expect(page.getByRole("heading", { name: "Java 21" })).toBeVisible();
    expect(images.writes.find((w) => w.key === "POST /custom-images")?.body).toMatchObject({
      key: "java-21",
      name: "Java 21",
      spec: { version: 1, apt: ["postgresql-client"], run: ["echo ready"] },
    });

    // 构建服务未开启：在对话框中说明原因。
    images.buildError = { status: 503, code: "BUILD_SERVICE_UNAVAILABLE" };
    await page.getByRole("button", { name: "构建", exact: true }).first().click();
    const dialog = page.getByRole("dialog", { name: "构建 Java 21" });
    await dialog.getByRole("button", { name: "开始构建" }).click();
    await expect(dialog.getByRole("alert")).toContainText(
      "部署未开启镜像构建服务，请联系平台管理员。",
    );

    // 构建服务开启后再试一次：排队成功，切到构建标签页并出现在列表中。
    images.buildError = undefined;
    await dialog.getByRole("button", { name: "开始构建" }).click();
    await expect(dialog).toBeHidden();
    await expect(page).toHaveURL(/tab=builds/);
    const row = page.getByRole("row", { name: /cib_\d+/ });
    await expect(row).toContainText("排队中");
    await expect(row).toContainText("rt-1.4.0");
    await expect(row.getByRole("button", { name: "取消构建" })).toBeVisible();

    // 构建详情：SSE 回放日志，结束后状态变为“已构建”。
    await row.getByRole("link", { name: /cib_\d+/ }).click();
    await expect(page).toHaveURL(/\/config\/custom-images\/builds\/cib_\d+$/);
    const log = page.getByRole("log", { name: "构建日志" });
    await expect(log).toContainText(LOG_LINES.join(""), { useInnerText: true });
    await expect(page.getByText("已结束")).toBeVisible();
    await expect(
      page.getByRole("heading", { name: "构建", exact: true, level: 1 }).locator(".."),
    ).toContainText("已构建");
    await expect(page.getByText("产物已推送，尚未判定")).toBeVisible();
    await expect(page.getByRole("button", { name: "取消构建" })).toBeHidden();
  });

  test("a scan-blocked build is waived with a reason, then the revision is published", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const images = await mockCustomImages(page);
    const { image, build } = seedBlockedImage(images);
    await page.goto(`./t/acme/config/custom-images/${image.id}?tab=revisions`);

    // 发布被扫描阻断：对话框说明原因并链接到被阻断构建的漏洞标签页。
    const targets = page.getByRole("table", { name: "各 Runtime 版本上的构建" });
    await expect(targets.getByRole("row", { name: /rt-1\.4\.0/ })).toContainText("被阻断");
    const revision = page.getByRole("row", { name: /^r1\b/ });
    await revision.getByRole("button", { name: "发布" }).click();
    let dialog = page.getByRole("alertdialog", { name: "发布修订 1" });
    await dialog.getByRole("button", { name: "发布" }).click();
    await expect(dialog.getByRole("alert")).toContainText("该修订最近一次构建被漏洞扫描阻断");
    await dialog.getByRole("link", { name: `查看构建 ${build.id}` }).click();
    await expect(page).toHaveURL(new RegExp(`/builds/${build.id}\\?tab=scan$`));

    // 漏洞标签页：按层汇总、阻断的漏洞与基础层漏洞。
    await expect(page.getByText("新增层有 1 个达到阈值的漏洞，构建被阻断")).toBeVisible();
    const findings = page.getByRole("region", { name: "漏洞明细" });
    await expect(findings.getByRole("row", { name: /CVE-2019-10744/ })).toContainText("触发阻断");
    await expect(findings.getByRole("row", { name: /CVE-2023-4911/ })).toContainText("基础层");
    await findings.getByRole("combobox", { name: "所在层" }).click();
    await page.getByRole("option", { name: "新增层" }).click();
    await expect(page).toHaveURL(/layer=added/);
    await expect(findings.getByRole("row", { name: /CVE-2023-4911/ })).toHaveCount(0);

    // 豁免：原因必填，写入请求。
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

    // 回到镜像发布修订：成功后标题显示已发布修订，可用构建出现在各 Runtime 的列表中。
    await page.getByRole("link", { name: image.name }).click();
    await page.getByRole("tab", { name: "修订" }).click();
    await revision.getByRole("button", { name: "发布" }).click();
    dialog = page.getByRole("alertdialog", { name: "发布修订 1" });
    await dialog.getByRole("button", { name: "发布" }).click();
    await expect(dialog).toBeHidden();
    await expect(page.getByText("已发布 r1")).toBeVisible();
    await expect(targets.getByRole("row", { name: /rt-1\.4\.0/ })).toContainText(build.id);
    await expect(revision.getByRole("button", { name: "发布" })).toHaveCount(0);

    // 弃用后可以再次发布（恢复可用）。
    await page.getByRole("button", { name: "弃用" }).click();
    dialog = page.getByRole("alertdialog", { name: "弃用镜像？" });
    await dialog.getByRole("button", { name: "弃用" }).click();
    await expect(dialog).toBeHidden();
    await expect(page.getByRole("heading", { name: image.name }).locator("..")).toContainText(
      "已弃用",
    );
    await expect(revision.getByRole("button", { name: "发布" })).toBeVisible();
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
    await expect(page.getByRole("button", { name: "仅严重" })).toBeDisabled();
    await expect(page.getByRole("switch", { name: "允许豁免" })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    await page.getByRole("button", { name: "中危及以上" }).click();
    await page.getByRole("button", { name: "保存" }).click();
    await expect(page.getByText("设置已保存")).toBeVisible();
    expect(images.writes.find((w) => w.key === "PUT /tenants/acme/image-policy")?.body).toEqual({
      require_project_approval: true,
      scan_block_severity: "MEDIUM",
      scan_block_unfixed: false,
      allow_scan_waiver: false,
    });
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
  });

  test("project admins see the menu but cannot create tenant-wide images", async ({ page }) => {
    await mockApi(page, { persona: "projectAdmin" });
    await mockCustomImages(page);
    await page.goto("./t/acme/config/custom-images");
    await expect(page.getByRole("link", { name: "自定义镜像" })).toBeVisible();
    await page.getByRole("link", { name: "新建镜像" }).click();
    await expect(page).toHaveURL(/\/config\/custom-images\/new$/);
    await expect(page.getByRole("button", { name: "租户公用" })).toBeDisabled();
    await expect(page.getByRole("button", { name: "项目自用" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
  });
});
