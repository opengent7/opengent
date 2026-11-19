import "~/lib/zodCsp";

import "./index.css";

import { StrictMode } from "react";
import { createRoot } from "react-dom/client";

import { App } from "~/App";
import { initI18n } from "~/i18n";

const root = document.getElementById("root");
if (!root) throw new Error("missing #root");

// 文案按语言分包：等当前语言下载完再渲染，避免先显示文案键。这里不用顶层 await：入口模块带顶层 await 时，
// 构建产物会把按路由拆分的分包也列入首屏预加载（实测首屏文件数从 40 个变成 93 个）。
void initI18n().then(() => {
  createRoot(root).render(
    <StrictMode>
      <App />
    </StrictMode>,
  );
});
