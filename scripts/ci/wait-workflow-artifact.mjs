#!/usr/bin/env node
import { execFileSync } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, rmSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const DEFAULT_API_URL = "https://api.github.com";

export function parseNextLink(linkHeader) {
  if (!linkHeader) return null;
  for (const part of String(linkHeader).split(",")) {
    const m = /^\s*<([^>]+)>\s*;\s*rel="next"\s*$/i.exec(part.trim());
    if (m) return m[1];
  }
  return null;
}

async function fetchGitHubJSON(fetchImpl, url, token) {
  const res = await fetchImpl(url, {
    headers: {
      Accept: "application/vnd.github+json",
      Authorization: `Bearer ${token}`,
      "X-GitHub-Api-Version": "2022-11-28",
      "User-Agent": "opengent-ci-wait-workflow-artifact",
    },
  });
  if (!res.ok) {
    const body = await res.text().catch(() => "");
    const err = new Error(`GitHub API GET ${url} failed with HTTP ${res.status}: ${body.slice(0, 300)}`);
    err.status = res.status;
    throw err;
  }
  return {
    data: await res.json(),
    nextUrl: parseNextLink(res.headers.get("link")),
  };
}

async function fetchAllPages(fetchImpl, initialUrl, token, arrayKey) {
  const items = [];
  let url = initialUrl;
  let pages = 0;
  while (url) {
    pages++;
    if (pages > 50) {
      throw new Error(`exceeded pagination safety limit (50 pages) for ${initialUrl}`);
    }
    const { data, nextUrl } = await fetchGitHubJSON(fetchImpl, url, token);
    if (Array.isArray(data?.[arrayKey])) {
      items.push(...data[arrayKey]);
    }
    url = nextUrl;
  }
  return items;
}

export async function findUpstreamJob({ fetchImpl, apiUrl, repo, runId, runAttempt, jobName, token }) {
  const attemptUrl = `${apiUrl}/repos/${repo}/actions/runs/${runId}/attempts/${runAttempt}/jobs?per_page=100`;
  const attemptJobs = await fetchAllPages(fetchImpl, attemptUrl, token, "jobs");
  const inAttempt = attemptJobs.find((j) => j.name === jobName);
  if (inAttempt) {
    return { job: inAttempt, carriedOver: false };
  }
  if (runAttempt > 1) {
    // Re-run failed jobs: upstream job succeeded in an earlier attempt and is omitted from the current attempt's job list.
    const latestUrl = `${apiUrl}/repos/${repo}/actions/runs/${runId}/jobs?filter=latest&per_page=100`;
    const latestJobs = await fetchAllPages(fetchImpl, latestUrl, token, "jobs");
    const carried = latestJobs.find((j) => j.name === jobName);
    if (carried && (carried.run_attempt ?? 1) < runAttempt) {
      return { job: carried, carriedOver: true };
    }
  }
  return { job: null, carriedOver: false };
}

export function selectLatestArtifact(artifacts, artifactName, { minTimestampMs = 0 } = {}) {
  const matching = artifacts.filter((a) => a && a.name === artifactName && !a.expired);
  if (matching.length === 0) return null;
  matching.sort((a, b) => {
    const ta = Date.parse(a.created_at || "") || 0;
    const tb = Date.parse(b.created_at || "") || 0;
    if (tb !== ta) return tb - ta;
    return (Number(b.id) || 0) - (Number(a.id) || 0);
  });
  if (minTimestampMs > 0) {
    const fresh = matching.find((a) => {
      const created = Date.parse(a.created_at || "") || 0;
      const updated = Date.parse(a.updated_at || "") || 0;
      return Math.max(created, updated) >= minTimestampMs;
    });
    return fresh ?? null;
  }
  return matching[0];
}

export async function downloadArtifactZip({ fetchImpl, archiveUrl, token, zipPath }) {
  const first = await fetchImpl(archiveUrl, {
    redirect: "manual",
    headers: {
      Accept: "application/vnd.github+json",
      Authorization: `Bearer ${token}`,
      "X-GitHub-Api-Version": "2022-11-28",
      "User-Agent": "opengent-ci-wait-workflow-artifact",
    },
  });

  let finalRes = first;
  if (first.status >= 300 && first.status < 400) {
    const location = first.headers.get("location");
    if (!location) {
      throw new Error(`artifact download redirect (${first.status}) missing Location header`);
    }
    // Never forward GitHub Authorization header to third-party storage SAS redirect targets.
    finalRes = await fetchImpl(location, {
      redirect: "follow",
      headers: {
        "User-Agent": "opengent-ci-wait-workflow-artifact",
      },
    });
  }
  if (!finalRes.ok) {
    const body = await finalRes.text().catch(() => "");
    const err = new Error(`artifact download failed with HTTP ${finalRes.status}: ${body.slice(0, 300)}`);
    err.status = finalRes.status;
    throw err;
  }
  const buf = Buffer.from(await finalRes.arrayBuffer());
  if (buf.length === 0) {
    throw new Error("downloaded artifact zip is empty");
  }
  writeFileSync(zipPath, buf);
  return buf.length;
}

const SAFE_UNZIP_PY = `
import os, stat, sys, zipfile

zip_path, dest_dir = sys.argv[1], os.path.realpath(sys.argv[2])
os.makedirs(dest_dir, exist_ok=True)
with zipfile.ZipFile(zip_path, "r") as zf:
    infos = zf.infolist()
    if not infos:
        raise SystemExit("downloaded artifact zip contains no entries")
    validated = []
    for info in infos:
        name = info.filename
        if not name or name.startswith(("/", "\\\\")):
            raise SystemExit(f"refusing unsafe zip entry path: {name}")
        norm = name.replace("\\\\", "/")
        parts = [p for p in norm.split("/") if p]
        if not parts or any(p in ("..", ".") or ":" in p for p in parts):
            raise SystemExit(f"refusing unsafe zip entry path: {name}")
        mode = (info.external_attr >> 16) & 0o170000
        if mode == stat.S_IFLNK:
            raise SystemExit(f"refusing symlink zip entry: {name}")
        if mode not in (0, stat.S_IFREG, stat.S_IFDIR):
            raise SystemExit(f"refusing special zip entry (mode {oct(mode)}): {name}")
        target = os.path.realpath(os.path.join(dest_dir, *parts))
        if target != dest_dir and not target.startswith(dest_dir + os.sep):
            raise SystemExit(f"refusing zip entry escaping destination: {name}")
        validated.append((info, target, info.is_dir() or norm.endswith("/")))
    for info, target, is_dir in validated:
        if is_dir:
            os.makedirs(target, exist_ok=True)
            continue
        os.makedirs(os.path.dirname(target), exist_ok=True)
        with zf.open(info, "r") as src, open(target, "wb") as dst:
            while True:
                chunk = src.read(65536)
                if not chunk:
                    break
                dst.write(chunk)
`;

export function extractZipSafely(zipPath, destDir) {
  rmSync(destDir, { recursive: true, force: true });
  mkdirSync(destDir, { recursive: true });
  try {
    execFileSync("python3", ["-c", SAFE_UNZIP_PY, zipPath, destDir], {
      encoding: "utf8",
      stdio: ["ignore", "pipe", "pipe"],
    });
  } catch (err) {
    rmSync(destDir, { recursive: true, force: true });
    const detail = err?.stderr ? String(err.stderr).trim() : err instanceof Error ? err.message : String(err);
    throw new Error(detail || "failed to safely extract artifact zip");
  }
}

function isTransientError(err) {
  if (!err) return false;
  if (typeof err.status === "number") {
    return err.status === 429 || err.status >= 500;
  }
  return true;
}

export async function waitForWorkflowArtifact({
  apiUrl = DEFAULT_API_URL,
  repo,
  runId,
  runAttempt = 1,
  jobName,
  artifactName,
  destDir,
  requireFile = "",
  token,
  timeoutMs = 300_000,
  pollMs = 3_000,
  artifactGraceMs = 30_000,
  fetchImpl = globalThis.fetch,
  sleepImpl = (ms) => new Promise((r) => setTimeout(r, ms)),
  nowImpl = () => Date.now(),
  extractImpl = extractZipSafely,
  logImpl = (msg) => process.stderr.write(`${msg}\n`),
}) {
  if (!repo || !runId || !jobName || !artifactName || !destDir || !token) {
    throw new Error("repo, runId, jobName, artifactName, destDir, and token are all required");
  }
  const startMs = nowImpl();
  const deadlineMs = startMs + timeoutMs;
  let completedJob = null;
  let lastStatus = "pending";

  while (nowImpl() <= deadlineMs) {
    try {
      const { job, carriedOver } = await findUpstreamJob({
        fetchImpl,
        apiUrl,
        repo,
        runId,
        runAttempt,
        jobName,
        token,
      });
      if (!job) {
        lastStatus = "not_found";
      } else if (job.status === "completed") {
        if (job.conclusion !== "success") {
          throw Object.assign(
            new Error(`upstream job "${jobName}" completed with conclusion "${job.conclusion || "unknown"}"`),
            { terminal: true },
          );
        }
        completedJob = { job, carriedOver };
        break;
      } else {
        lastStatus = `${job.status} (id=${job.id})`;
      }
    } catch (err) {
      if (err?.terminal || !isTransientError(err)) {
        throw err;
      }
      logImpl(`wait-workflow-artifact: transient error polling job "${jobName}": ${err.message}`);
    }

    const remaining = deadlineMs - nowImpl();
    if (remaining <= 0) break;
    await sleepImpl(Math.min(pollMs, remaining));
  }

  if (!completedJob) {
    throw new Error(
      `timed out after ${Math.round((nowImpl() - startMs) / 1000)}s waiting for upstream job "${jobName}" (last status: ${lastStatus})`,
    );
  }

  const waitedJobSec = ((nowImpl() - startMs) / 1000).toFixed(1);
  logImpl(
    `wait-workflow-artifact: upstream job "${jobName}" succeeded (attempt=${completedJob.job.run_attempt ?? runAttempt}, ` +
      `carriedOver=${completedJob.carriedOver}, waited=${waitedJobSec}s)`,
  );

  // When the upstream job ran in the current attempt (>1), reject stale artifacts created before this attempt started.
  const startedMs =
    !completedJob.carriedOver && runAttempt > 1 && completedJob.job.started_at
      ? Math.max(0, (Date.parse(completedJob.job.started_at) || 0) - 5_000)
      : 0;

  const artifactDeadlineMs = Math.min(deadlineMs, nowImpl() + artifactGraceMs);
  let artifact = null;
  while (nowImpl() <= artifactDeadlineMs) {
    try {
      const artifactsUrl = `${apiUrl}/repos/${repo}/actions/runs/${runId}/artifacts?name=${encodeURIComponent(artifactName)}&per_page=100`;
      const artifacts = await fetchAllPages(fetchImpl, artifactsUrl, token, "artifacts");
      artifact = selectLatestArtifact(artifacts, artifactName, { minTimestampMs: startedMs });
      if (artifact) break;
    } catch (err) {
      if (!isTransientError(err)) throw err;
      logImpl(`wait-workflow-artifact: transient error listing artifacts: ${err.message}`);
    }
    const remaining = artifactDeadlineMs - nowImpl();
    if (remaining <= 0) break;
    await sleepImpl(Math.min(pollMs, remaining));
  }

  if (!artifact) {
    throw new Error(
      `upstream job "${jobName}" succeeded, but non-expired artifact "${artifactName}" was not found for run ${runId}`,
    );
  }

  const tmpDir = mkdtempSync(join(tmpdir(), "og-artifact-"));
  const zipPath = join(tmpDir, `${artifactName}.zip`);
  try {
    let bytes = 0;
    let lastErr = null;
    for (let attempt = 1; attempt <= 3; attempt++) {
      try {
        bytes = await downloadArtifactZip({
          fetchImpl,
          archiveUrl: artifact.archive_download_url,
          token,
          zipPath,
        });
        lastErr = null;
        break;
      } catch (err) {
        lastErr = err;
        if (!isTransientError(err) || attempt === 3) throw err;
        logImpl(`wait-workflow-artifact: transient download failure (attempt ${attempt}/3): ${err.message}`);
        await sleepImpl(Math.min(pollMs, 2_000));
      }
    }
    if (lastErr) throw lastErr;

    extractImpl(zipPath, destDir);

    if (requireFile) {
      const checkPath = join(destDir, requireFile);
      if (!existsSync(checkPath) || statSync(checkPath).size === 0) {
        throw new Error(`extracted artifact "${artifactName}" is missing non-empty required file "${requireFile}"`);
      }
    }
    const totalSec = ((nowImpl() - startMs) / 1000).toFixed(1);
    logImpl(
      `wait-workflow-artifact: downloaded "${artifactName}" (id=${artifact.id}, ${bytes} bytes) -> ${destDir} in ${totalSec}s`,
    );
    return { artifactId: artifact.id, bytes, carriedOver: completedJob.carriedOver };
  } finally {
    rmSync(tmpDir, { recursive: true, force: true });
  }
}

function parseArgs(argv) {
  const opts = {
    apiUrl: process.env.GITHUB_API_URL || DEFAULT_API_URL,
    repo: process.env.GITHUB_REPOSITORY || "",
    runId: process.env.GITHUB_RUN_ID || "",
    runAttempt: Number(process.env.GITHUB_RUN_ATTEMPT || "1"),
    jobName: "",
    artifactName: "",
    destDir: "",
    requireFile: "",
    timeoutMs: 300_000,
    pollMs: 3_000,
  };
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    switch (arg) {
      case "--api-url":
        opts.apiUrl = argv[++i] ?? "";
        break;
      case "--repo":
        opts.repo = argv[++i] ?? "";
        break;
      case "--run-id":
        opts.runId = argv[++i] ?? "";
        break;
      case "--run-attempt":
        opts.runAttempt = Number(argv[++i]);
        break;
      case "--job":
        opts.jobName = argv[++i] ?? "";
        break;
      case "--artifact":
        opts.artifactName = argv[++i] ?? "";
        break;
      case "--dest":
        opts.destDir = argv[++i] ?? "";
        break;
      case "--require-file":
        opts.requireFile = argv[++i] ?? "";
        break;
      case "--timeout-sec":
        opts.timeoutMs = Number(argv[++i]) * 1000;
        break;
      case "--poll-sec":
        opts.pollMs = Number(argv[++i]) * 1000;
        break;
      default:
        throw new Error(`unknown argument: ${arg}`);
    }
  }
  return opts;
}

async function main() {
  const opts = parseArgs(process.argv.slice(2));
  const token = process.env.GITHUB_TOKEN || process.env.GH_TOKEN || "";
  if (!token) {
    throw new Error("GITHUB_TOKEN is required to query workflow jobs and download artifacts");
  }
  await waitForWorkflowArtifact({ ...opts, token });
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main().catch((err) => {
    process.stderr.write(`wait-workflow-artifact error: ${err instanceof Error ? err.message : String(err)}\n`);
    process.exit(1);
  });
}
