import "~/lib/zodCsp";

import "./index.css";

import { StrictMode } from "react";
import { createRoot } from "react-dom/client";

import { App } from "~/App";
import { initI18n } from "~/i18n";

const root = document.getElementById("root");
if (!root) throw new Error("missing #root");

// external: Vite/Rolldown pulls lazy route chunks into the initial preload graph when top-level await is used here.
void initI18n().then(() => {
  createRoot(root).render(
    <StrictMode>
      <App />
    </StrictMode>,
  );
});
