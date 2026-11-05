import { createReadStream, existsSync, statSync } from "node:fs";
import { createServer, type Server } from "node:http";
import type { AddressInfo } from "node:net";
import { extname, join, resolve, sep } from "node:path";

import type { ElectronApplication, Page } from "@playwright/test";

// Shared by the desktop specs: the built client served like the app's asset protocol, a free port
// for the app's local backend, and a close that never leaves an Electron process behind.

const MIME: Record<string, string> = {
  ".html": "text/html; charset=utf-8",
  ".js": "text/javascript",
  ".mjs": "text/javascript",
  ".css": "text/css",
  ".json": "application/json",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".ico": "image/x-icon",
  ".wasm": "application/wasm",
  ".woff2": "font/woff2",
  ".map": "application/json",
};

/** Serves the built client with an index.html fallback, like the production asset protocol. */
export async function serveClient(root: string): Promise<Server> {
  const base = resolve(root);
  const server = createServer((req, res) => {
    const pathname = decodeURIComponent(new URL(req.url ?? "/", "http://localhost").pathname);
    let file = resolve(base, `.${pathname}`);
    if (file !== base && !file.startsWith(base + sep)) {
      res.writeHead(400).end();
      return;
    }
    if (!existsSync(file) || statSync(file).isDirectory()) file = join(base, "index.html");
    res.writeHead(200, { "Content-Type": MIME[extname(file)] ?? "application/octet-stream" });
    createReadStream(file).pipe(res);
  });
  await new Promise<void>((done) => server.listen(0, "127.0.0.1", done));
  return server;
}

export type Desktop = { app: ElectronApplication; window: Page };

/** A free loopback port for the app's local backend, so a leftover run cannot block this one. */
export async function freePort(): Promise<number> {
  const server = createServer();
  await new Promise<void>((done) => server.listen(0, "127.0.0.1", done));
  const { port } = server.address() as AddressInfo;
  await new Promise<void>((done) => server.close(() => done()));
  return port;
}

/** Closes the app, and kills it if it does not exit, so no Electron process outlives the run. */
export async function closeDesktop(desktop: Desktop | undefined) {
  if (!desktop) return;
  const child = desktop.app.process();
  if (child.exitCode !== null || child.signalCode !== null) return;
  const closed = await Promise.race([
    desktop.app.close().then(
      () => true,
      () => false,
    ),
    new Promise<boolean>((done) => setTimeout(() => done(false), 15_000)),
  ]);
  if (closed && child.exitCode === null && child.signalCode === null) {
    // close() can return while the macOS app keeps running in the background.
    await new Promise<void>((done) => {
      const timer = setTimeout(done, 5_000);
      child.once("exit", () => {
        clearTimeout(timer);
        done();
      });
    });
  }
  if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL");
}
