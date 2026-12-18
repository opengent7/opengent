(() => {
  // external: Zod 4 probes the Function constructor during object schema creation (triggering CSP reports) before chunks load.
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
