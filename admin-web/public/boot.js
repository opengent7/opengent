// 首屏前同步设置主题与语言以防闪烁（与 src/theme/theme.ts、src/i18n/index.ts 的键与取值一致）。
// 平台 CSP 禁止内联脚本，因此以独立脚本加载。
(() => {
  // Zod 4 在构造 object schema 时就探测 Function 构造器（受 CSP 限制，会产生违规报告）。模块顶层创建 schema 的
  // 分包可能先于 src/lib/zodCsp.ts 执行，所以在任何模块加载前写入 Zod 读取的全局配置。
  globalThis.__zod_globalConfig = { ...globalThis.__zod_globalConfig, jitless: true };
  const root = document.documentElement;
  let mode = "system";
  let color = "zinc";
  try {
    const v = JSON.parse(localStorage.getItem("opengent:theme") || "null") || {};
    if (["light", "dark", "system"].includes(v.mode)) mode = v.mode;
    if (["zinc", "slate", "blue", "violet", "green", "orange"].includes(v.color)) color = v.color;
  } catch {}
  let dark = mode === "dark";
  if (mode === "system") {
    try {
      dark = matchMedia("(prefers-color-scheme: dark)").matches;
    } catch {}
  }
  root.classList.toggle("dark", dark);
  if (color !== "zinc") root.dataset.theme = color;
  try {
    const lang = localStorage.getItem("opengent:locale");
    if (lang === "zh-CN" || lang === "en-US") root.lang = lang;
  } catch {}
})();
