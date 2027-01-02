# Admin Web

超级管理员与租户管理员的控制台（React 19 + Vite+ + Base UI + TanStack Router/Query）。工程约定与安全红线见 [`AGENTS.md`](../AGENTS.md)，本文件只说明怎么运行和怎么加一个页面。

## 运行

```bash
pnpm install                 # 仓库根目录，同时安装 sdk/typescript
pnpm -C admin-web dev        # http://localhost:5180/admin/，/api 代理到 OPENGENT_API_URL（默认 http://localhost:8080，即 make dev 的 Gateway）
```

| 命令                          | 作用                                                                                                                         |
| ----------------------------- | ---------------------------------------------------------------------------------------------------------------------------- |
| `pnpm -C admin-web typecheck` | `tsc --noEmit`，包括文案键的类型检查                                                                                         |
| `pnpm -C admin-web lint`      | `vp lint` + 中英文案键一致性（`scripts/check-i18n.mjs`）                                                                     |
| `pnpm -C admin-web test`      | Vitest + Testing Library                                                                                                     |
| `pnpm -C admin-web e2e`       | Playwright（首次先 `pnpm -C admin-web exec playwright install chromium`；shell 设有代理时加 `NO_PROXY=localhost,127.0.0.1`） |
| `pnpm -C admin-web fmt`       | `vp fmt`                                                                                                                     |

工具链与本地平台见 [`docs/runtime/dev-local-dev.md`](../docs/runtime/dev-local-dev.md)。

## 加一个页面

以租户区的审计页为例（`routes/_app/t/$tenantSlug/audit.tsx` 与 `features/audit/`）：

1. **接口**：页面只调用 `server/api/openapi.yaml` 中已有的接口。新接口先改 spec 并 `make gen`，类型随 `@opengent/sdk` 一起更新；不要在 Admin Web 里另写客户端。
2. **数据**：在 `features/<domain>/api.ts` 定义 query key 工厂与 `queryOptions`。租户数据的 key 以 `tenantKeys.all(tenant)` 开头，平台数据以 `platformKeys.all` 开头，切换租户时缓存不串用；mutation 成功后只失效相关的 key。请求统一经 `~/api/client` 的 `api`（自动带租户头、刷新令牌，错误为带 `code` 的 `ApiError`）。
3. **组件**：放在 `features/<domain>/components/`，使用 `PageHeader`、`DataTable`、`StatusBadge`、`ConfirmDialog`、`ErrorAlert` 等通用组件；列表要有空 / 加载（Skeleton）/ 错误三态。
4. **路由**：在 `src/routes/` 下新建文件路由（TanStack Router 自动生成 `routeTree.gen.ts`）。筛选、分页等状态用 `validateSearch`（zod）放进 URL；`validateSearch` 用到的取值常量（如标签页列表）放在 `features/<domain>/search.ts` 这类不含组件的模块里，不要从页面组件模块导入——路由定义属于入口包，那样会把整个页面打进入口；`beforeLoad: requireCan("<action>")` 拦截无权限的访问。
5. **权限**：动作在 `features/access/permissions.ts` 的 `Action` 与 `can` 中定义（按角色和项目判断），组件内用 `useCan(action, { projectId })` 控制按钮显隐。前端只负责体验，鉴权在服务端。
6. **导航**：在 `features/shell/nav.ts` 的 `TenantRoute` / `PlatformRoute` 与 `TENANT_NAV` / `PLATFORM_NAV` 中加一项（带同一个 `action`），侧边栏与 `⌘K` 命令面板共用这份定义。
7. **文案**：在 `src/i18n/locales/zh-CN/` 与 `en-US/` 中加同名 JSON（或在已有命名空间中加键），菜单名在 `nav.json`。新增命名空间时还需在 `src/i18n/bundles/namespaces.ts` 登记并在 `src/i18n/routeNamespaces.ts` 为对应路由预加载；修改或新增键后执行 `pnpm -C admin-web i18n:types` 同步扁平类型声明 `src/i18n/i18next.d.ts`（该声明使用扁平叶子键，不支持 `keyPrefix` 与 `returnObjects: true`）。不要在 JSX 中写死文案或颜色。
8. **测试**：组件交互用 Vitest + Testing Library（与组件同目录 `*.test.tsx`）；关键流程补 Playwright 用例（`e2e/`）。新页面在 `e2e/a11yPages.ts` 的 `A11Y_PAGES` 中加一行：由 `e2e/a11y.spec.ts`（浅色）与 `e2e/a11y-dark.spec.ts`（深色）分别用 axe 按 WCAG 2.1 AA 检查渲染后的页面（对比度、可访问名称、ARIA）；只覆盖页面打开后的初始状态，对话框与菜单里的内容要在各自的用例里检查。

## README 截图

根目录 `README.md` / `README.en.md` 中的界面截图在 `.github/assets/`，由 `scripts/readme-screenshots.spec.ts` 用 `e2e/mockApi.ts` 的示例数据生成（不纳入常规 `e2e/` 分片）。界面有明显变化时重新生成并提交：

```bash
README_SCREENSHOTS=1 pnpm -C admin-web e2e:screenshots
```

## 加一种语言

在 `src/i18n/locales/<语言>/` 下放齐与 `zh-CN` 同名的文件，仿照 `src/i18n/bundles/zh-CN.ts` 加一个同名的分包文件，把语言代码加入 `src/i18n/index.ts` 的 `LOCALES` 并在 `LOCALE_BUNDLES` 与 `ZOD_LOCALES` 中登记，在 `common.json` 的 `locales` 中补上语言的显示名（语言切换器与设置页使用），并在 `public/boot.js`（首屏脚本）的语言判断中加入它。`pnpm lint` 检查各语言的文件与键是否一致。
