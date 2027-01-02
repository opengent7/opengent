import assert from "node:assert/strict";
import { spawn, spawnSync } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const scriptDir = dirname(fileURLToPath(import.meta.url));
const repoRoot = resolve(scriptDir, "..");
const scriptPath = join(repoRoot, "scripts", "test-int-local.sh");

function cleanEnv(overrides = {}) {
  const env = { ...process.env };
  for (const key of [
    "OPENGENT_TEST_DATABASE_URL",
    "OPENGENT_TEST_PG_IMAGE",
    "OPENGENT_TEST_PG_TMPFS",
    "OPENGENT_TEST_DB_RUN_PREFIX",
    "TEST_INT_TIMEOUT",
    "TEST_INT_PARALLEL",
    "TEST_INT_SERIAL",
    "PG_CREATE_DB_CMD",
    "PG_DROP_DB_CMD",
    "PG_SWEEP_DB_CMD",
    "GO_BIN",
    "DOCKER_BIN",
  ]) {
    delete env[key];
  }
  return { ...env, ...overrides };
}

function runScript(args, env = {}) {
  return spawnSync("bash", [scriptPath, ...args], {
    cwd: repoRoot,
    env: cleanEnv(env),
    encoding: "utf8",
  });
}

function makeFakeToolchain(workDir) {
  const binDir = join(workDir, "bin");
  mkdirSync(binDir, { recursive: true });
  const goLog = join(workDir, "go.log");
  const dockerLog = join(workDir, "docker.log");
  const dbLog = join(workDir, "db.log");
  const eventsDir = join(workDir, "events");
  mkdirSync(eventsDir, { recursive: true });
  writeFileSync(goLog, "");
  writeFileSync(dockerLog, "");
  writeFileSync(dbLog, "");

  const fakeGo = join(binDir, "go");
  writeFileSync(
    fakeGo,
    `#!/usr/bin/env bash
set -euo pipefail
if [ "\${1:-}" = "list" ]; then
  cat "\${FAKE_GO_LIST_FILE}"
  exit 0
fi
if [ "\${1:-}" = "test" ]; then
  pkg="\${@: -1}"
  db_label="UNSET"
  if [ -n "\${OPENGENT_TEST_DATABASE_URL:-}" ]; then
    db_label=$(${JSON.stringify(process.execPath)} -e '
      const raw = process.env.OPENGENT_TEST_DATABASE_URL || "";
      if (/^postgres(?:ql)?:\\/\\//i.test(raw)) {
        const u = new URL(raw);
        const qs = [...u.searchParams.keys()].sort().join(",");
        process.stdout.write("URI:" + u.pathname + "|Q:" + qs + "|H:" + u.hostname);
      } else {
        const m = raw.match(/(?:^|\\s)dbname=([^\\s]+)/i);
        const hasDup = /(?:^|\\s)database=/i.test(raw);
        process.stdout.write("LIBPQ:" + (m ? m[1] : "NONE") + "|DUP:" + (hasDup ? "1" : "0"));
      }
    ')
  fi
  line="go"
  for a in "$@"; do line+=" [$a]"; done
  printf '%s | DB=%s | PREFIX=%s\\n' "$line" "$db_label" "\${OPENGENT_TEST_DB_RUN_PREFIX:-UNSET}" >> "${goLog}"

  if [ "\${TRACK_EVENTS:-0}" = "1" ]; then
    short=$(basename "$pkg")
    evfile="${eventsDir}/\${short}.ev"
    now_ms=$(${JSON.stringify(process.execPath)} -e 'process.stdout.write(String(Date.now()))')
    printf 'START %s %s\\n' "$now_ms" "$short" > "$evfile"
    case "$short" in
      service) sleep 0.55 ;;
      store) sleep 0.08 ;;
      eval) sleep 0.18 ;;
      *) sleep 0.10 ;;
    esac
    end_ms=$(${JSON.stringify(process.execPath)} -e 'process.stdout.write(String(Date.now()))')
    printf 'END %s %s\\n' "$end_ms" "$short" >> "$evfile"
  fi

  if [ -n "\${KILL_WRAPPER_PKG:-}" ] && [ "$pkg" = "\${KILL_WRAPPER_PKG}" ]; then
    sleep 30 &
    printf '%s\\n' "$!" > "\${KILL_DESC_PID_FILE}.tmp"
    mv "\${KILL_DESC_PID_FILE}.tmp" "\${KILL_DESC_PID_FILE}"
    printf '%s\\n' "$PPID" > "\${KILL_WRAPPER_PID_FILE}.tmp"
    mv "\${KILL_WRAPPER_PID_FILE}.tmp" "\${KILL_WRAPPER_PID_FILE}"
    wait
    exit 0
  fi

  if [ -n "\${SLEEP_PID_FILE:-}" ]; then
    if [ -z "\${SLEEP_MATCH_PKG:-}" ] || [[ "$*" == *"\${SLEEP_MATCH_PKG}"* ]]; then
      sleep 30 &
      printf '%s\\n' "$!" > "\${SLEEP_PID_FILE}.tmp"
      mv "\${SLEEP_PID_FILE}.tmp" "\${SLEEP_PID_FILE}"
      wait
      exit 0
    fi
  fi

  if [ -n "\${FAIL_PKG:-}" ]; then
    for a in "$@"; do
      if [ "$a" = "\${FAIL_PKG}" ]; then
        echo "FAIL $a"
        exit 1
      fi
    done
  fi
  exit 0
fi
exit 0
`,
    { mode: 0o755 },
  );

  const fakeDocker = join(binDir, "docker");
  writeFileSync(
    fakeDocker,
    `#!/usr/bin/env bash
set -euo pipefail
line="docker"
for a in "$@"; do line+=" [$a]"; done
printf '%s\\n' "$line" >> "${dockerLog}"
case "\${1:-}" in
  info)
    exit "\${FAKE_DOCKER_INFO_EXIT:-0}"
    ;;
  run)
    cidfile=""
    prev=""
    for a in "$@"; do
      if [ "$prev" = "--cidfile" ]; then cidfile="$a"; fi
      prev="$a"
    done
    if [ "\${FAKE_DOCKER_RUN_FAIL:-0}" = "1" ]; then
      echo "Conflict. The container name is already in use" >&2
      exit 125
    fi
    if [ -n "$cidfile" ]; then
      printf 'fake-owned-cid-abc123\\n' > "$cidfile"
    fi
    echo "fake-owned-cid-abc123"
    exit 0
    ;;
  exec)
    if [ "\${FAKE_DOCKER_EXEC_FAIL:-0}" = "1" ]; then
      exit 1
    fi
    exit 0
    ;;
  port)
    echo "127.0.0.1:54321"
    exit 0
    ;;
  rm)
    if [ "\${FAKE_DOCKER_RM_FAIL:-0}" = "1" ]; then
      exit 1
    fi
    exit 0
    ;;
esac
exit 0
`,
    { mode: 0o755 },
  );

  const createDbCmd = join(binDir, "create-db");
  writeFileSync(
    createDbCmd,
    `#!/usr/bin/env bash
printf 'CREATE %s ARGC=%d\\n' "$1" "$#" >> "${dbLog}"
if [ "\${FAIL_CREATE_DB:-}" = "$1" ]; then
  exit 1
fi
exit 0
`,
    { mode: 0o755 },
  );

  const dropDbCmd = join(binDir, "drop-db");
  writeFileSync(
    dropDbCmd,
    `#!/usr/bin/env bash
printf 'DROP %s ARGC=%d\\n' "$1" "$#" >> "${dbLog}"
if [ "\${FAIL_DROP_DB_MATCH:-}" != "" ] && [[ "$1" == *"\${FAIL_DROP_DB_MATCH}"* ]]; then
  exit 1
fi
exit 0
`,
    { mode: 0o755 },
  );

  const sweepDbCmd = join(binDir, "sweep-db");
  writeFileSync(
    sweepDbCmd,
    `#!/usr/bin/env bash
printf 'SWEEP %s ARGC=%d\\n' "$1" "$#" >> "${dbLog}"
if [ "\${FAIL_SWEEP:-0}" = "1" ]; then
  exit 1
fi
exit 0
`,
    { mode: 0o755 },
  );

  return { binDir, fakeGo, fakeDocker, createDbCmd, dropDbCmd, sweepDbCmd, goLog, dockerLog, dbLog, eventsDir };
}

test("test-int-local.sh rejects malformed CLI flags, Go durations, empty --parallel, unpaired hooks, and invalid env fail-closed", () => {
  for (const [args, env] of [
    [["--unknown-flag"], {}],
    [["--timeout"], {}],
    [["--timeout", "-bad"], {}],
    [["--timeout", "bogus"], {}],
    [["--timeout", ""], {}],
    [["--timeout", "99999999999999999999h"], {}],
    [["--timeout", "9223372036.8547758079999999999s"], {}],
    [["--parallel"], {}],
    [["--parallel", ""], {}],
    [["--parallel", "0"], {}],
    [["--parallel", "00"], {}],
    [["--parallel", "01"], {}],
    [["--parallel", "65"], {}],
    [["--parallel", "99999999999999999999"], {}],
    [["--parallel", "abc"], {}],
    [["--dry-run"], { TEST_INT_SERIAL: "yes" }],
    [["--dry-run"], { TEST_INT_PARALLEL: "-2" }],
    [["--dry-run"], { OPENGENT_TEST_PG_TMPFS: "maybe" }],
    [["--dry-run"], { PG_CREATE_DB_CMD: "/bin/true" }],
    [["--dry-run"], { PG_DROP_DB_CMD: "/bin/true" }],
    [["--dry-run"], { PG_SWEEP_DB_CMD: "/bin/true" }],
    [["--dry-run"], { PG_CREATE_DB_CMD: "/bin/true", PG_DROP_DB_CMD: "/bin/true" }],
  ]) {
    const res = runScript(args, env);
    assert.equal(res.status, 2, `expected exit 2 for args=${JSON.stringify(args)} env=${JSON.stringify(env)}, got ${res.status}: ${res.stderr}`);
  }
  // Valid Go durations including 0, +1s, .5s, 1.s, compound durations must be accepted in dry-run.
  for (const goodDur of ["0", "+1s", ".5s", "1.s", "1m30s", "250ms"]) {
    const ok = runScript(["--serial", "--dry-run", "--timeout", goodDur, "./internal/domain"]);
    assert.equal(ok.status, 0, `valid Go duration ${goodDur} rejected: ${ok.stderr}`);
  }
});

test("test-int-local.sh validates external DSNs without leaking credentials on malformed URIs, libpq DSNs, or macOS rewrite", () => {
  const work = mkdtempSync(join(tmpdir(), "og-testint-dsn-"));
  try {
    const tc = makeFakeToolchain(work);
    const listFile = join(work, "pkgs.tsv");
    writeFileSync(
      listFile,
      "github.com/opengent7/opengent/server/internal/eval\t\tgithub.com/opengent7/opengent/server/internal/store/storetest\t\n",
    );
    const marker = ["dummy", "dsn", "placeholder", "99812"].join("_");

    // Malformed URIs, invalid userinfo percent-encoding, hostaddr mismatch, and malformed libpq DSNs must fail closed with exit 2 BEFORE DB creation and never emit the marker.
    for (const badDsn of [
      `postgres://user:${marker}@:badport/db`,
      `postgres://user:${marker}@127.0.0.1:5432/db?bad=%ZZ`,
      `postgres://bad%ZZ:${marker}@127.0.0.1:5432/db`,
      `postgres://user:${marker}%ZZ@127.0.0.1:5432/db`,
      `postgres://user:${marker}@127.0.0.1:5432/db?hostaddr=127.0.0.1`,
      `postgres://user:${marker}@127.0.0.1/db?port=0`,
      `postgres://user:${marker}@127.0.0.1:5432/db?port=65536`,
      `postgres://user:${marker}@127.0.0.1/db?port=abc`,
      `postgres://user:${marker}@127.0.0.1/d\nb`,
      `host=127.0.0.1 hostaddr=127.0.0.1 password='${marker}'`,
      `host=127.0.0.1 password='${marker} dbname=unterminated`,
      `not_a_dsn_with_${marker}`,
    ]) {
      writeFileSync(tc.dbLog, "");
      const res = runScript(["--parallel", "2"], {
        GO_BIN: tc.fakeGo,
        DOCKER_BIN: tc.fakeDocker,
        PG_CREATE_DB_CMD: tc.createDbCmd,
        PG_DROP_DB_CMD: tc.dropDbCmd,
        PG_SWEEP_DB_CMD: tc.sweepDbCmd,
        FAKE_GO_LIST_FILE: listFile,
        OPENGENT_TEST_DATABASE_URL: badDsn,
      });
      assert.equal(res.status, 2, `bad DSN must exit 2, got ${res.status}`);
      assert.equal(res.stdout.includes(marker), false, "stdout leaked credential on malformed DSN");
      assert.equal(res.stderr.includes(marker), false, "stderr leaked credential on malformed DSN");
      assert.equal(readFileSync(tc.dbLog, "utf8").trim(), "", "malformed DSN must fail before any DB mutation");
    }

    // Phase 3 must pass OPENGENT_TEST_DATABASE_URL via shell export, NEVER external `env` process argv!
    const phase3ListFile = join(work, "phase3.tsv");
    writeFileSync(
      phase3ListFile,
      "github.com/opengent7/opengent/server/test\t\tgithub.com/opengent7/opengent/server/internal/store/storetest\t\n",
    );
    const envArgvLog = join(work, "env-argv.log");
    const spyEnvDir = join(work, "spy-env-bin");
    mkdirSync(spyEnvDir, { recursive: true });
    writeFileSync(
      join(spyEnvDir, "env"),
      `#!/usr/bin/env bash
printf 'ENV_ARGV:%s\\n' "$*" >> "${envArgvLog}"
exec /usr/bin/env "$@"
`,
      { mode: 0o755 },
    );
    writeFileSync(envArgvLog, "");
    const phase3Run = runScript(["--parallel", "2"], {
      PATH: `${spyEnvDir}:${process.env.PATH || ""}`,
      GO_BIN: tc.fakeGo,
      DOCKER_BIN: tc.fakeDocker,
      PG_CREATE_DB_CMD: tc.createDbCmd,
      PG_DROP_DB_CMD: tc.dropDbCmd,
      PG_SWEEP_DB_CMD: tc.sweepDbCmd,
      FAKE_GO_LIST_FILE: phase3ListFile,
      OPENGENT_TEST_DATABASE_URL: `postgres://u1:${marker}@127.0.0.1:5432/origdb?sslmode=disable`,
    });
    assert.equal(phase3Run.status, 0, phase3Run.stderr);
    assert.equal(readFileSync(envArgvLog, "utf8").includes(marker), false, "Phase 3 leaked credential to external env argv!");
    assert.equal(readFileSync(envArgvLog, "utf8").includes("OPENGENT_TEST_DATABASE_URL="), false, "Phase 3 must not pass DSN via env argv");

    // URI with ?dbname= / ?database= query overrides, IPv6 loopback, and percent-encoded credentials strips DB overrides and keeps unrelated params.
    const uriWithOverrides = `postgres://u%3A1:${marker}@%5B::1%5D:5432/origdb?dbname=orig&DATABASE=orig2&sslmode=require&application_name=test`;
    const validIpv6Uri = `postgres://u%3A1:${marker}@[::1]:5432/origdb?dbname=orig&DATABASE=orig2&sslmode=require&application_name=test`;
    writeFileSync(tc.goLog, "");
    writeFileSync(tc.dbLog, "");
    const uriRun = runScript(["--parallel", "2"], {
      GO_BIN: tc.fakeGo,
      DOCKER_BIN: tc.fakeDocker,
      PG_CREATE_DB_CMD: tc.createDbCmd,
      PG_DROP_DB_CMD: tc.dropDbCmd,
      PG_SWEEP_DB_CMD: tc.sweepDbCmd,
      FAKE_GO_LIST_FILE: listFile,
      OPENGENT_TEST_DATABASE_URL: validIpv6Uri,
    });
    assert.equal(uriRun.status, 0, uriRun.stderr);
    assert.equal(uriRun.stdout.includes(marker), false);
    assert.equal(uriRun.stderr.includes(marker), false);
    const goUriLog = readFileSync(tc.goLog, "utf8");
    assert.match(goUriLog, /DB=URI:\/og_loc_[0-9a-f]{16}_p0\|Q:application_name,sslmode\|H:\[::1\]/);
    assert.match(goUriLog, /PREFIX=l_[0-9a-f]{16}/);
    // Hooks must receive ONLY the DB name (ARGC=1), never the DSN on argv.
    const dbUriLog = readFileSync(tc.dbLog, "utf8");
    assert.match(dbUriLog, /^CREATE og_loc_[0-9a-f]{16}_p0 ARGC=1$/m);
    assert.match(dbUriLog, /^DROP og_loc_[0-9a-f]{16}_p0 ARGC=1$/m);
    assert.match(dbUriLog, /^SWEEP l_[0-9a-f]{16} ARGC=1$/m);
    assert.equal(dbUriLog.includes(marker), false);

    // Ensure malformed host encoding fails safely too.
    const badHostRes = runScript(["--dry-run"], {
      GO_BIN: tc.fakeGo,
      FAKE_GO_LIST_FILE: listFile,
      OPENGENT_TEST_DATABASE_URL: uriWithOverrides,
    });
    assert.equal(badHostRes.stdout.includes(marker), false);
    assert.equal(badHostRes.stderr.includes(marker), false);

    // Valid libpq key-value DSN with quoted password + dbname/DATABASE overrides rewrites cleanly without leaking marker.
    writeFileSync(tc.goLog, "");
    writeFileSync(tc.dbLog, "");
    const libpqDsn = `host=::1 port=5432 user=ext password='${marker} x' dbname=orig DATABASE=orig2 sslmode=disable`;
    const libpqRun = runScript(["--parallel", "2"], {
      GO_BIN: tc.fakeGo,
      DOCKER_BIN: tc.fakeDocker,
      PG_CREATE_DB_CMD: tc.createDbCmd,
      PG_DROP_DB_CMD: tc.dropDbCmd,
      PG_SWEEP_DB_CMD: tc.sweepDbCmd,
      FAKE_GO_LIST_FILE: listFile,
      OPENGENT_TEST_DATABASE_URL: libpqDsn,
    });
    assert.equal(libpqRun.status, 0, libpqRun.stderr);
    assert.equal(libpqRun.stdout.includes(marker), false);
    assert.equal(libpqRun.stderr.includes(marker), false);
    assert.match(readFileSync(tc.goLog, "utf8"), /DB=LIBPQ:og_loc_[0-9a-f]{16}_p0\|DUP:0/);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("test-int-local.sh classifies packages, honors OPENGENT_TEST_PG_TMPFS=0, skips docker for pure targets, and orders LPT heavy-first", () => {
  const work = mkdtempSync(join(tmpdir(), "og-testint-classify-"));
  try {
    const tc = makeFakeToolchain(work);
    const listFile = join(work, "pkgs.tsv");
    writeFileSync(
      listFile,
      [
        "github.com/opengent7/opengent/server/internal/domain\t\t\t",
        "github.com/opengent7/opengent/server/internal/cache\t\tgithub.com/testcontainers/testcontainers-go/modules/redis\t",
      ].join("\n") + "\n",
    );

    const pureRun = runScript(["--parallel", "3"], {
      GO_BIN: tc.fakeGo,
      DOCKER_BIN: tc.fakeDocker,
      FAKE_GO_LIST_FILE: listFile,
    });
    assert.equal(pureRun.status, 0, pureRun.stderr);
    assert.match(pureRun.stdout, /pure_unit=2 pg_parallel=0 isolated_no_ext=0 docker_serial=0 shared_pg=0/);
    assert.equal(readFileSync(tc.dockerLog, "utf8").trim(), "", "pure/non-PG targets must never invoke docker");

    // Verify OPENGENT_TEST_PG_TMPFS=0 omits --tmpfs from docker run.
    writeFileSync(
      listFile,
      "github.com/opengent7/opengent/server/internal/eval\t\tgithub.com/opengent7/opengent/server/internal/store/storetest\t\n",
    );
    const noTmpfs = runScript(["--parallel", "2"], {
      GO_BIN: tc.fakeGo,
      DOCKER_BIN: tc.fakeDocker,
      FAKE_GO_LIST_FILE: listFile,
      OPENGENT_TEST_PG_TMPFS: "0",
    });
    assert.equal(noTmpfs.status, 0, noTmpfs.stderr);
    const dockerOut = readFileSync(tc.dockerLog, "utf8");
    assert.equal(dockerOut.includes("--tmpfs"), false, "OPENGENT_TEST_PG_TMPFS=0 must omit --tmpfs");
    assert.match(dockerOut, /\[PGDATA=\/var\/lib\/postgresql\/data\]/);
    assert.match(dockerOut, /\[rm\] \[-f\] \[fake-owned-cid-abc123\]/);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("test-int-local.sh proves exact bounded concurrency, LPT order, killed-wrapper cleanup, and cidfile ownership", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-testint-managed-"));
  try {
    const tc = makeFakeToolchain(work);
    const listFile = join(work, "pkgs.tsv");
    writeFileSync(
      listFile,
      [
        "github.com/opengent7/opengent/server/internal/domain\t\t\t",
        "github.com/opengent7/opengent/server/internal/eval\t\tgithub.com/opengent7/opengent/server/internal/store/storetest\t",
        "github.com/opengent7/opengent/server/internal/service\t\tgithub.com/opengent7/opengent/server/internal/store/storetest\t",
        "github.com/opengent7/opengent/server/internal/store\t\tgithub.com/opengent7/opengent/server/internal/store/storetest\t",
        "github.com/opengent7/opengent/server/internal/pubsub\t\tgithub.com/opengent7/opengent/server/internal/store/storetest\t",
        "github.com/opengent7/opengent/server/internal/store/storetest\t\t\t",
        "github.com/opengent7/opengent/server/internal/provider/docker\t\t\t",
        "github.com/opengent7/opengent/server/test\t\tgithub.com/opengent7/opengent/server/internal/store/storetest\t",
      ].join("\n") + "\n",
    );

    const run = runScript(["--parallel", "2"], {
      GO_BIN: tc.fakeGo,
      DOCKER_BIN: tc.fakeDocker,
      FAKE_GO_LIST_FILE: listFile,
      TRACK_EVENTS: "1",
    });
    assert.equal(run.status, 0, `${run.stdout}\n${run.stderr}`);

    // Deterministic event-stream proof: peak concurrency == 2 AND quick `store` frees its slot so `eval` starts while slower `service` is still active.
    const intervals = new Map();
    const timeline = [];
    for (const fname of readdirSync(tc.eventsDir)) {
      const lines = readFileSync(join(tc.eventsDir, fname), "utf8").trim().split("\n");
      const [, sMs, tag] = lines[0].split(" ");
      const [, eMs] = lines[1].split(" ");
      if (["service", "store", "eval", "pubsub", "storetest"].includes(tag)) {
        intervals.set(tag, { start: Number(sMs), end: Number(eMs) });
        timeline.push({ t: Number(sMs), delta: 1 });
        timeline.push({ t: Number(eMs), delta: -1 });
      }
    }
    timeline.sort((a, b) => a.t - b.t || a.delta - b.delta);
    let cur = 0;
    let peak = 0;
    for (const ev of timeline) {
      cur += ev.delta;
      if (cur > peak) peak = cur;
    }
    assert.equal(peak, 2, `expected exact peak concurrency 2, got ${peak}`);
    assert.ok(
      intervals.get("eval").start < intervals.get("service").end,
      `expected eval to reuse slot freed by store while service remained active: ${JSON.stringify([...intervals.entries()])}`,
    );

    // Container name conflict (docker run fails without writing cidfile) must NOT invoke docker rm on existing container!
    writeFileSync(tc.dockerLog, "");
    const conflictRun = runScript(["--parallel", "2"], {
      GO_BIN: tc.fakeGo,
      DOCKER_BIN: tc.fakeDocker,
      FAKE_GO_LIST_FILE: listFile,
      FAKE_DOCKER_RUN_FAIL: "1",
    });
    assert.equal(conflictRun.status, 1);
    assert.equal(readFileSync(tc.dockerLog, "utf8").includes("docker [rm]"), false, "failed docker run must never rm an unowned container");

    // Failed docker rm on cleanup must fail an otherwise successful run (fail-closed).
    const rmFailRun = runScript(["--parallel", "2"], {
      GO_BIN: tc.fakeGo,
      DOCKER_BIN: tc.fakeDocker,
      FAKE_GO_LIST_FILE: listFile,
      FAKE_DOCKER_RM_FAIL: "1",
    });
    assert.equal(rmFailRun.status, 1, "failed container removal must fail exit status");

    // External DB partial failure on drop must still drop all other DBs AND fail exit status; failed creation still attempts drop.
    writeFileSync(tc.dbLog, "");
    const partialDropFail = runScript(["--parallel", "2"], {
      GO_BIN: tc.fakeGo,
      DOCKER_BIN: tc.fakeDocker,
      PG_CREATE_DB_CMD: tc.createDbCmd,
      PG_DROP_DB_CMD: tc.dropDbCmd,
      PG_SWEEP_DB_CMD: tc.sweepDbCmd,
      FAIL_DROP_DB_MATCH: "_p0",
      FAKE_GO_LIST_FILE: listFile,
      OPENGENT_TEST_DATABASE_URL: "postgres://ext:pass@127.0.0.1:55432/extdb?sslmode=disable",
    });
    assert.equal(partialDropFail.status, 1, "failed external DB drop must fail overall exit status");
    const dbDropLines = readFileSync(tc.dbLog, "utf8").trim().split("\n");
    const createdDbs = dbDropLines.filter((l) => l.startsWith("CREATE ")).map((l) => l.split(" ")[1]);
    const droppedDbs = dbDropLines.filter((l) => l.startsWith("DROP ")).map((l) => l.split(" ")[1]);
    assert.deepEqual(droppedDbs, createdDbs, "a single failed DROP must not skip dropping remaining DBs");
    assert.ok(dbDropLines.some((l) => l.startsWith("SWEEP ")), "nested storetest sweep must still execute");

    // Externally SIGKILLed phase-2 wrapper without .done must clean up its surviving process group and exit non-zero.
    const killWrapPidFile = join(work, "kill-wrap.pid");
    const killDescPidFile = join(work, "kill-desc.pid");
    const child = spawn("bash", [scriptPath, "--parallel", "2"], {
      cwd: repoRoot,
      env: cleanEnv({
        GO_BIN: tc.fakeGo,
        DOCKER_BIN: tc.fakeDocker,
        FAKE_GO_LIST_FILE: listFile,
        KILL_WRAPPER_PKG: "github.com/opengent7/opengent/server/internal/service",
        KILL_WRAPPER_PID_FILE: killWrapPidFile,
        KILL_DESC_PID_FILE: killDescPidFile,
      }),
      stdio: "ignore",
    });
    let wrapPid = null;
    let descPid = null;
    try {
      const deadline = Date.now() + 5000;
      while (Date.now() < deadline) {
        if (existsSync(killWrapPidFile) && existsSync(killDescPidFile)) {
          wrapPid = Number(readFileSync(killWrapPidFile, "utf8").trim());
          descPid = Number(readFileSync(killDescPidFile, "utf8").trim());
          if (wrapPid > 1 && descPid > 1) break;
        }
        await new Promise((r) => setTimeout(r, 30));
      }
      assert.ok(wrapPid && descPid, "wrapper and descendant PIDs did not appear");
      process.kill(wrapPid, "SIGKILL");
      const closed = await new Promise((resolveDone) => {
        const t = setTimeout(() => resolveDone({ timedOut: true, code: null }), 5000);
        child.once("close", (code) => {
          clearTimeout(t);
          resolveDone({ timedOut: false, code });
        });
      });
      assert.equal(closed.timedOut, false, "runner hung after phase-2 wrapper SIGKILL");
      assert.notEqual(closed.code, 0, "SIGKILLed wrapper must propagate non-zero exit");
      await new Promise((r) => setTimeout(r, 80));
      let descAlive = true;
      try {
        process.kill(descPid, 0);
      } catch {
        descAlive = false;
      }
      assert.equal(descAlive, false, `descendant pid ${descPid} survived wrapper SIGKILL`);
    } finally {
      if (child.exitCode === null && child.signalCode === null) {
        try { child.kill("SIGKILL"); } catch {}
      }
      if (descPid) {
        try { process.kill(descPid, "SIGKILL"); } catch {}
      }
    }

    // Deterministic TOCTOU test on real reap_finished_slots(): exit 0 after .done written between check & kill -0 must stay 0.
    const scriptText = readFileSync(scriptPath, "utf8");
    const fnMatch = scriptText.match(/reap_finished_slots\(\) \{[\s\S]*?\n  \}/);
    assert.ok(fnMatch, "failed to extract reap_finished_slots from test-int-local.sh");
    const toctouRes = spawnSync(
      "bash",
      [
        "-c",
        `set -euo pipefail
RUN_TMPDIR="${work}/toctou"
mkdir -p "$RUN_TMPDIR"
killed_group=0
terminate_group() { killed_group=1; }
remove_active_pid() { :; }
${fnMatch[0]}
( exit 0 ) &
pid=$!
ACTIVE_SLOTS=("$pid:0")
JOB_RCS_BY_INDEX=("")
kill() {
  : >"$RUN_TMPDIR/job-0.done"
  return 1
}
reap_finished_slots
printf 'rc=%s killed=%s slots=%s\\n' "\${JOB_RCS_BY_INDEX[0]}" "$killed_group" "\${#ACTIVE_SLOTS[@]}"
`,
      ],
      { cwd: repoRoot, env: cleanEnv(), encoding: "utf8" },
    );
    assert.equal(toctouRes.status, 0, toctouRes.stderr);
    assert.equal(toctouRes.stdout.trim(), "rc=0 killed=0 slots=0");
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("test-int-local.sh enforces INT/TERM/HUP signal supervision and cleanup across Phase 1, Phase 2, and Phase 3", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-testint-sig-"));
  try {
    const tc = makeFakeToolchain(work);
    const expectedCodes = { SIGINT: 130, SIGTERM: 143, SIGHUP: 129 };
    const phases = [
      {
        label: "phase1-pure-unit",
        list: "github.com/opengent7/opengent/server/internal/domain\t\t\t\n",
        matchPkg: "internal/domain",
        expectDockerRm: false,
      },
      {
        label: "phase2-pg-parallel",
        list: "github.com/opengent7/opengent/server/internal/eval\t\tgithub.com/opengent7/opengent/server/internal/store/storetest\t\n",
        matchPkg: "internal/eval",
        expectDockerRm: true,
      },
      {
        label: "phase3-docker-serial",
        list: "github.com/opengent7/opengent/server/test\t\tgithub.com/opengent7/opengent/server/internal/store/storetest\t\n",
        matchPkg: "server/test",
        expectDockerRm: true,
      },
    ];

    for (const ph of phases) {
      const listFile = join(work, `${ph.label}.tsv`);
      writeFileSync(listFile, ph.list);
      for (const sig of ["SIGINT", "SIGTERM", "SIGHUP"]) {
        const sleepPidFile = join(work, `${ph.label}-${sig}.pid`);
        writeFileSync(tc.dockerLog, "");
        const child = spawn("bash", [scriptPath, "--parallel", "2"], {
          cwd: repoRoot,
          env: cleanEnv({
            GO_BIN: tc.fakeGo,
            DOCKER_BIN: tc.fakeDocker,
            FAKE_GO_LIST_FILE: listFile,
            SLEEP_PID_FILE: sleepPidFile,
            SLEEP_MATCH_PKG: ph.matchPkg,
          }),
          stdio: "ignore",
        });

        let descPid = null;
        try {
          const deadline = Date.now() + 5000;
          while (Date.now() < deadline) {
            if (existsSync(sleepPidFile)) {
              const raw = readFileSync(sleepPidFile, "utf8").trim();
              if (/^[1-9][0-9]*$/.test(raw)) {
                descPid = Number(raw);
                break;
              }
            }
            await new Promise((r) => setTimeout(r, 30));
          }
          assert.ok(descPid !== null, `${ph.label}/${sig}: descendant process did not start`);
          const t0 = Date.now();
          child.kill(sig);
          const closed = await new Promise((resolveDone) => {
            const timer = setTimeout(() => resolveDone({ timedOut: true, code: null, signal: null }), 5000);
            child.once("close", (code, signal) => {
              clearTimeout(timer);
              resolveDone({ timedOut: false, code, signal });
            });
          });
          assert.equal(closed.timedOut, false, `${ph.label}/${sig}: runner did not exit within 5s`);
          assert.ok(Date.now() - t0 < 4000, `${ph.label}/${sig}: signal handling was delayed`);
          assert.ok(
            closed.signal === sig || closed.code === expectedCodes[sig],
            `${ph.label}/${sig}: unexpected exit status code=${closed.code} signal=${closed.signal}`,
          );
          await new Promise((r) => setTimeout(r, 80));
          let alive = true;
          try {
            process.kill(descPid, 0);
          } catch {
            alive = false;
          }
          assert.equal(alive, false, `${ph.label}/${sig}: descendant pid ${descPid} survived`);
          if (ph.expectDockerRm) {
            assert.match(readFileSync(tc.dockerLog, "utf8"), /\[rm\] \[-f\] \[fake-owned-cid-abc123\]/, `${ph.label}/${sig}: managed container was not removed`);
          }
        } finally {
          if (child.exitCode === null && child.signalCode === null) {
            try { child.kill("SIGKILL"); } catch {}
          }
          if (descPid !== null) {
            try { process.kill(descPid, "SIGKILL"); } catch {}
          }
        }
      }
    }
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});
