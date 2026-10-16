import "~/lib/zodCsp";

import "./index.css";

import { StrictMode } from "react";
import { createRoot } from "react-dom/client";

import { App } from "~/App";
import { initI18n } from "~/i18n";

initI18n();

const root = document.getElementById("root");
if (!root) throw new Error("missing #root");

createRoot(root).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
