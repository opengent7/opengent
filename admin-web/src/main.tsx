import "~/lib/zodCsp";

import "./index.css";

import { StrictMode } from "react";
import { createRoot } from "react-dom/client";

import { App } from "~/App";
import { primeBootSession, shouldPrimeBootSession } from "~/features/auth/session";
import { ensureNamespaces, initI18n, routeNamespacesForPath } from "~/i18n";

const root = document.getElementById("root");
if (!root) throw new Error("missing #root");

if (shouldPrimeBootSession(window.location.pathname, window.location.search)) {
  primeBootSession();
}

// external: Vite/Rolldown pulls lazy route chunks into the initial preload graph when top-level await is used here.
void initI18n(undefined, ["common"]).then(() => {
  void ensureNamespaces(routeNamespacesForPath(window.location.pathname)).catch(() => undefined);
  createRoot(root).render(
    <StrictMode>
      <App />
    </StrictMode>,
  );
});
