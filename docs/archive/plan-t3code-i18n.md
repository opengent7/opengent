# T3 Code 客户端国际化改造实施计划

> 状态：已完成
> 最后核对：2026-11-05（P0 完成后移入 archive；I18N-7 移动端与 I18N-9 上游提案未做，按产品负责人 2026-10-20 的决定保留为待办（`design/decisions.md` D-100）；界面语言的用法见 `runtime/guide-member-client.md`）。此前 2026-10-20（t3code b9dde93f9，opengent7/t3code#35）
> 关联代码：t3code/apps/web/src/AppRoot.tsx、t3code/apps/web/src/hooks/useSettings.ts、t3code/apps/web/src/timestampFormat.ts、t3code/apps/desktop/src/electron/ElectronApp.ts、t3code/packages/contracts/src/settings.ts、t3code/packages/client-runtime/src/state/sharedSettings.ts、t3code/apps/mobile/src/App.tsx

本文把 `docs/design/prd-opengent.md` §10.4、§11.4.5、§11.4.6、§11.6、§11.7、§11.8 的客户端国际化要求拆成可执行任务。M0 的 T3 Code 验证结论见 `docs/design/research-t3code-poc.md`；需求规则以 PRD 和 `AGENTS.md` 为准；T3 Code 的上游同步流程见 `docs/runtime/ops-t3code-sync.md`。

## 〇、进度

| 阶段 | 状态 | 提交 | 备注 |
| --- | --- | --- | --- |
| 方案文档 | 已完成 | — | 待确认两项按推荐值执行：`ClientSettings.locale` 默认 `system`；ICU 只引入 `intl-messageformat`（记录在 `用户待确认下.md`） |
| I18N-0 至 I18N-6、I18N-8 | 已完成 | t3code#35 | `@opengent/i18n`（每种语言 206 个 key，key 与 ICU 参数一致性测试）；OpenGent 文案全部迁移，`opengentText` 移除；共享设置与 `/me` 同步；Web / Electron 接入；`html[lang]` |
| I18N-7 Mobile | 未开始 | — | 随移动端（M5 C 线）一起评估 |
| I18N-9 上游方案 | 未开始 | — | 对外提交需要产品负责人确认 |

## 一、目标与现状

目标是让 OpenGent 新增的客户端界面支持简体中文（`zh-CN`）和英文（`en-US`），并让语言偏好在本地模式、平台模式、Web 和 Electron 之间按需求共享。P0 只覆盖 OpenGent 新增界面；T3 Code 原有界面暂时保持英文，同时准备向上游提交独立的 i18n 基础设施方案。

当前基线有以下限制：

- `t3code` 没有 i18n 框架或 locale 资源；`apps/web` 和 `apps/mobile` 的用户可见文案仍大量硬编码。
- 现有可复用能力主要是 `apps/web/src/timestampFormat.ts` 的 `Intl` 格式化，以及 Desktop IPC 暴露的系统 locale。
- `ClientSettings` 没有语言字段；Web 的客户端设置通过 `apps/web/src/hooks/useSettings.ts` 持久化，Mobile 使用独立偏好存储。
- 直接抽取 T3 全部文案会修改大量上游文件，增加每月同步冲突，不符合 PRD §11.6、§11.8 的改造边界。

## 二、范围与不做事项

### P0 范围

1. 新增 `packages/opengent-i18n`，提供 locale 解析、消息查找、ICU 变量 / 复数和 `Intl` 格式化。
2. OpenGent 登录、实例管理、实例状态横幅、平台设置、OpenGent 错误和通知使用双语资源。
3. 语言偏好进入共享客户端设置；平台模式登录后与 `/me/preferences` 和租户默认语言同步。
4. Web 与 Electron 接入语言解析；Electron 复用已有 `desktopBridge.getSystemLocale()`。
5. 平台模式新增界面继续由 `OPENGENT_REMOTE=1` 构建开关控制，关闭时保持上游本地模式行为。
6. CI 校验中英文 key、ICU 参数和 OpenGent 包中的裸文案。

### P1 或后续评估

- Mobile 的完整界面迁移；P0 只要求共享纯 locale 解析模块可被 Mobile 复用。
- T3 原有 Sidebar、Composer、Provider 设置、完整 Settings 和命令面板的全量翻译。
- 向上游提交并被接受后的全局 i18n 基础设施；若方案没有进展，P1 再评估私有镜像全量翻译。

### 明确不做

- 不翻译 Agent 输出、终端输出、用户输入、文件内容和会话正文。
- 不把语言放进某个执行环境的 `ServerSettings`，避免本地 / 平台模式或不同实例之间产生语言漂移。
- 不解析后端错误 `message`；前端按稳定 `code` 和 `details` 选择文案。
- 不在 T3 原有业务组件中散落加入 OpenGent 文案；新增内容集中在 `packages/opengent-*` 和已确认扩展点。
- 控制面错误消息、邮件和站内通知继续由服务端 i18n 按 `Accept-Language` 处理，本计划只负责客户端显示边界。

## 三、目标架构

```mermaid
flowchart LR
  P[用户语言偏好<br/>system / zh-CN / en-US] --> R[locale 解析器]
  T[租户默认语言] --> R
  S[系统或浏览器语言] --> R
  R --> C[当前 Locale 上下文]
  C --> I[OpenGent i18n Provider]
  I --> A[opengent-auth]
  I --> N[opengent-instances]
  I --> B[状态横幅 / 错误 / 通知]
  P --> L[共享客户端设置]
  L -.平台模式同步.-> M[/me/preferences]
```

### 3.1 Locale 模型

客户端设置增加一个三值偏好：

```ts
type LocalePreference = "system" | "zh-CN" | "en-US";
```

`system` 表示用户没有覆盖语言，解析顺序为：

```text
用户明确选择 → 租户默认语言 → 系统 / 浏览器语言 → zh-CN
```

不支持的浏览器或系统 locale 先按语言前缀匹配（例如 `zh-TW` 不匹配时回退到 `zh-CN`），仍无法匹配时使用 `zh-CN`。解析结果始终只能是 `zh-CN` 或 `en-US`。

语言上下文至少提供：

```ts
type I18nContext = {
  locale: "zh-CN" | "en-US";
  t: (key: MessageKey, values?: Record<string, unknown>) => string;
  formatDate: (value: Date, options?: Intl.DateTimeFormatOptions) => string;
  formatNumber: (value: number, options?: Intl.NumberFormatOptions) => string;
};
```

日期、数字、字节大小和相对时间都从上下文格式化，不在组件里直接调用 `toLocaleString()`。`document.documentElement.lang` 在 locale 变化时同步更新。

### 3.2 资源与消息 key

新增包目录约定如下：

```text
t3code/packages/opengent-i18n/
├── package.json
└── src/
    ├── index.ts
    ├── resolveLocale.ts
    ├── format.ts
    ├── provider.tsx
    ├── locales/
    │   ├── en-US/{auth,instances,status,errors,settings}.json
    │   └── zh-CN/{auth,instances,status,errors,settings}.json
    └── *.test.ts
```

消息 key 使用 feature namespace，例如：

```text
auth.login.title
instances.status.waking
instances.actions.restart
errors.INSTANCE_WAKING
settings.language.label
```

资源采用静态打包，首屏不依赖网络加载。ICU 消息使用一个只属于该包的运行时依赖；日期和数字使用原生 `Intl`，不引入 T3 全局 i18n 依赖。`en-US` 作为 key 基准，CI 对比两套资源的递归 key 和 ICU 参数集合。

### 3.3 偏好持久化与模式隔离

- 在 `packages/contracts/src/settings.ts` 的 `ClientSettings` 和 `ClientSettingsPatch` 中增加 `locale`。
- Web / Desktop 沿用 `useSettings` → `ensureLocalApi().persistence` 的本地客户端设置持久化；语言属于两种模式共享的配置区。`packages/client-runtime/src/state/sharedSettings.ts` 同步的是跨环境服务端设置，不承担 `ClientSettings.locale` 的同步。
- 平台模式加载账号和租户信息后，读取用户 locale 与租户默认 locale；用户修改先更新本机共享设置，再异步写入 `/me/preferences`。
- 本地模式不调用平台 API，使用本机偏好、系统语言或浏览器语言。
- 平台账号切换时只切换平台账号对应的服务端偏好和平台数据分区；本机共享语言设置不被清除。
- Mobile 使用自己的持久化适配器，但复用同一个纯 `resolveLocale` 和资源包。

平台偏好同步失败时保留本机选择，并显示可翻译的保存失败提示；不能因为网络失败回退到另一种语言。

## 四、实施任务

任务编号用于提交信息和 PR 标题。状态在实施过程中更新。

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| I18N-0 | 盘点 OpenGent 入口和文案边界 | 列出登录、实例、状态、平台设置的组件入口；确认不修改 T3 原有大面积组件 | — |
| I18N-1 | Locale 契约与解析器 | `LocalePreference`、优先级解析、前缀匹配、非法值回退均有纯单元测试 | — |
| I18N-2 | `packages/opengent-i18n` | 双语资源、typed `MessageKey`、ICU 变量 / 复数、格式化 helper 和 Provider 可被 Web 引入 | I18N-1 |
| I18N-3 | 共享设置与账号同步 | `ClientSettings.locale` 可读写；平台模式同步 `/me/preferences`；本地模式不产生平台请求 | I18N-1 |
| I18N-4 | Web 接入 | `AppRoot` 接入 Provider；`OPENGENT_REMOTE=1` 控制平台 UI；切换语言后 OpenGent UI、`html[lang]` 和格式化结果立即变化 | I18N-2、I18N-3 |
| I18N-5 | OpenGent P0 文案迁移 | 登录、实例列表 / 操作、状态横幅、错误 / 通知、平台语言设置没有新增裸文案；T3 原有文案保持不变 | I18N-4 |
| I18N-6 | Electron 适配 | 使用 `desktopBridge.getSystemLocale()`；本机设置在本地 / 平台模式间保持；深链登录错误可翻译 | I18N-3、I18N-4 |
| I18N-7 | Mobile 适配（P1） | Mobile 能复用纯 locale 解析和资源包；语言设置与 Web / Desktop 的语义一致 | I18N-2 |
| I18N-8 | CI 与回归测试 | key / ICU 参数校验、locale 测试、Web 测试、平台模式 Playwright 用例通过 | I18N-2 至 I18N-6 |
| I18N-9 | 上游方案 | 形成不包含 OpenGent 业务的 i18n 基础设施提案；记录接受情况和后续 P1 决策 | I18N-2 |

## 五、关键文件边界

### 新增

- `t3code/packages/opengent-i18n/`
- OpenGent 新增包中的 `locales/{zh-CN,en-US}/` 和测试
- 语言包 key / ICU 参数校验脚本

### 预计修改

- `t3code/packages/contracts/src/settings.ts`：客户端语言偏好及 patch 类型
- `t3code/apps/web/src/AppRoot.tsx`：Provider 挂载
- `t3code/apps/web/src/hooks/useSettings.ts`：读取和持久化语言设置
- `t3code/apps/web/index.html`：首屏 `lang` 初始值和可翻译启动壳边界
- `t3code/apps/desktop/src/electron/ElectronApp.ts`：复用系统 locale，不新增第二套系统语言读取
- `t3code/packages/client-runtime/`：放置跨端纯 locale 解析 / 格式化逻辑（如果现有 Web helper 不能直接复用）
- OpenGent Web 路由和新增 UI 包：使用 `t(namespace.key)`

### 暂不修改

- `t3code/apps/web/src/components/settings/SettingsPanels.tsx` 的 T3 原有设置文案
- T3 原有 Sidebar、Composer、Provider 面板、命令面板和 Mobile 全量页面
- Agent / Runtime / Gateway 的会话内容和终端输出

如果 OpenGent 设置页需要展示 T3 Schema annotation，应在 OpenGent renderer 边界做 message-key 映射，不能把全部 `contracts` 的英文 `title` / `description` 批量改成中文。

## 六、验证与验收

### 单元和静态检查

- `resolveLocale` 覆盖用户设置、租户默认、系统语言、浏览器语言、非法 locale 和最终回退。
- 中英文资源 key 完全一致；相同消息的 ICU 变量集合一致。
- `t()` 遇到未知 key 在测试环境失败，生产环境显示稳定的通用缺失文案并记录 key。
- 数字、日期、相对时间在 `zh-CN` / `en-US` 下使用各自 locale，不出现组件私有格式化。
- OpenGent 包中新增用户可见文案全部通过 `t()`，但不对整个 T3 上游目录启用裸文案 lint。

### Web / Electron 验收

1. 未登录 Web：浏览器为中文时默认中文，其他语言回退英文或中文规则符合实现约定。
2. 平台登录后：用户 locale 覆盖租户默认；切换后登录页、实例页、状态横幅和错误提示立即变化。
3. Electron：系统 locale 来自 `desktopBridge.getSystemLocale()`，不受打包 Chromium 的 `en-US` 默认值影响。
4. 本地模式：语言切换不请求 OpenGent API，不影响本地环境和线程数据。
5. 平台 / 本地模式切换：语言、主题、快捷键、通知偏好保留；环境、线程、凭据和平台登录态仍按模式隔离。
6. API 返回 `INSTANCE_WAKING`、`INSTANCE_STOPPED` 等错误码时，客户端按 code 和 details 显示双语文案，不展示未翻译的内部 message 作为主文案。

### 命令

实施后先运行受影响包的定向检查，不运行 T3 仓库全量检查：

```bash
cd t3code
vp test run packages/opengent-i18n/src
vp run --filter @t3tools/web typecheck
vp test run apps/web/src/<affected-test>.test.tsx
```

平台模式真实实例和 Electron 流程使用 Playwright 做一次集成回归；每次上游同步后重复该回归。具体命令按 T3 Code 的测试 harness 确认后补入执行记录，不用 sleep 或轮询代替状态等待。

## 七、推进顺序

```text
I18N-0
  ├─ I18N-1 → I18N-2 → I18N-4 → I18N-5
  ├─ I18N-1 → I18N-3 → I18N-6
  └─ I18N-2 → I18N-7（P1）

I18N-2 → I18N-8
I18N-2 → I18N-9
```

第一阶段只交付 `opengent-i18n`、共享设置和 Web 登录 / 实例 / 状态文案。第二阶段接入 Electron 双模式和平台账号同步。Mobile 和上游全量翻译不阻塞 P0。

## 八、风险与待确认事项

| 风险 / 待确认项 | 应对 |
| --- | --- |
| `/me/preferences` 当前实现和 locale 更新接口可能尚未完整 | 先确认 `plan-api-and-data-model.md` 的契约；缺失时补 API 任务，不把同步逻辑塞进 T3 组件 |
| 本机设置和账号偏好同时修改 | 本机立即生效，服务端异步保存；以最后一次修改为准，并在同步失败时保留本机值 |
| 上游同步把 OpenGent 文案改动带入核心组件 | 只允许新增包和扩展点修改；每次同步后运行真实 Web / Electron 回归 |
| ICU 运行时增加包体积 | 只在 `opengent-i18n` 引入；资源静态打包；合并前检查 Web 和 Desktop 产物大小 |
| T3 原有页面仍显示英文 | P0 的已确认边界；若产品要求全站双语，必须另立 P1 范围并评估上游方案是否接受 |

实现前需要确认两项：

1. `ClientSettings.locale` 的默认值是否固定为 `system`，以及 `/me/preferences` 是否已有更新时间字段可用于最后写入胜出。
2. ICU 运行时依赖是否接受；默认采用单一 `intl-messageformat` 依赖，若依赖审查不通过再调整实现，不先引入 `react-i18next` 到 T3 全局。

计划实施完成后，仍有效的行为和长期决策应分别沉淀到 `docs/runtime/` 与 `docs/design/decisions.md`，本文按 `docs/README.md` 的生命周期规则归档或删除。
