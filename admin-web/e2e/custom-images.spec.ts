import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";
import { LOG_LINES, mockCustomImages } from "./mockCustomImages";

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
    await expect(page.getByText("产物已推送，等待扫描与验证")).toBeVisible();
    await expect(page.getByRole("button", { name: "取消构建" })).toBeHidden();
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
