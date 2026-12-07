import "~/lib/zodCsp";

import "./index.css";

import { StrictMode } from "react";
import { createRoot } from "react-dom/client";

import { App } from "~/App";
import { initI18n } from "~/i18n";

const root = document.getElementById("root");
if (!root) throw new Error("missing #root");

// 勿用顶层 await：会导致构建把路由分包列入首屏预加载（实测首屏文件数 40 → 93）。
void initI18n().then(() => {
  createRoot(root).render(
    <StrictMode>
      <App />
    </StrictMode>,
  );
});
