package version_test

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

type archiveFixture struct {
	dir           string
	pyHookDir     string
	invokedMarker string
	archiveDir    string
	baseEnv       []string
}

func (f *archiveFixture) assertNoStrayBuildFiles(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(f.dir, "runtime", ".build"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != ".t3-archive.lock" && e.Name() != "t3-archive" && e.Name() != "linux-amd64" && e.Name() != "linux-arm64" {
			t.Fatalf("unexpected stray staging file in runtime/.build: %s", e.Name())
		}
	}
}

func (f *archiveFixture) addRuntimeBuildStubs(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, "runtime", "Dockerfile"), []byte("FROM scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		archDir := filepath.Join(f.dir, "runtime", ".build", "linux-"+arch)
		if err := os.MkdirAll(archDir, 0o750); err != nil {
			t.Fatal(err)
		}
		for _, bin := range []string{"og-init", "runtime-agent"} {
			bp := filepath.Join(archDir, bin)
			if err := os.WriteFile(bp, []byte("#!/bin/sh\nexit 0\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(bp, 0o700); err != nil { //nolint:gosec // 测试可执行文件仅当前用户可读写执行
				t.Fatal(err)
			}
		}
	}
}

func (f *archiveFixture) linkT3Repo(t *testing.T, sharedRepo string) {
	t.Helper()
	if err := os.Symlink(sharedRepo, filepath.Join(f.dir, "t3code")); err != nil {
		t.Fatal(err)
	}
}

func (f *archiveFixture) seedPublishArchive(t *testing.T, shortRev, pubVer string) (x64Path, webPath string) {
	t.Helper()
	if err := os.RemoveAll(f.archiveDir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(f.archiveDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.archiveDir, ".t3code-rev"), []byte(shortRev+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.archiveDir, ".t3code-version"), []byte(pubVer+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if recipeBytes, err := os.ReadFile(filepath.Join(f.dir, "runtime", "t3", "build.Dockerfile")); err == nil {
		sum := sha256.Sum256(recipeBytes)
		if err := os.WriteFile(filepath.Join(f.archiveDir, ".t3code-recipe-sha"), []byte(hex.EncodeToString(sum[:])+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	x64Path = filepath.Join(f.archiveDir, "t3-"+pubVer+"-linux-x64.tar.gz")
	webPath = filepath.Join(f.archiveDir, "t3-web-opengent-"+pubVer+".tar.gz")
	writeValidTarGz(t, x64Path)
	writeValidTarGz(t, filepath.Join(f.archiveDir, "t3-"+pubVer+"-linux-arm64.tar.gz"))
	writeValidWebTarGz(t, webPath)
	return x64Path, webPath
}

func TestT3ArchiveWriterCancellationAndAtomicSwap(t *testing.T) {
	repoRoot, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	scriptNames := []string{"t3-version.sh", "t3code-preflight.sh", "fetch-t3-runtime.sh", "build-t3-runtime.sh", "build-runtime-multiarch.sh", "publish-t3-runtime.sh"}
	scriptContents := make(map[string][]byte, len(scriptNames))
	for _, name := range scriptNames {
		raw, err := os.ReadFile(filepath.Join(repoRoot, "scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		scriptContents[name] = raw
	}
	runtimeScripts := make(map[string][]byte)
	for _, name := range []string{"detect-controlled-access-v2.py", "write-runtime-manifest.py", "verify-runtime-build-inputs.py"} {
		raw, err := os.ReadFile(filepath.Join(repoRoot, "runtime", "scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		runtimeScripts[name] = raw
	}

	const siteCustomize = `import os, select, signal, sys, time

if os.environ.get("_T3_ARCHIVE_LOCKED") != "ex":
    delay_ms = int(os.environ.get("TEST_STARTUP_DELAY_MS", "0") or "0")
    if delay_ms > 0:
        time.sleep(delay_ms / 1000.0)

    ready_file = os.environ.get("TEST_LOCK_WAIT_READY_FILE", "")
    if ready_file:
        orig_select = select.select
        ready_written = False

        def wrapped_select(rlist, wlist, xlist, timeout=None):
            global ready_written
            if not ready_written:
                ready_written = True
                tmp_ready = ready_file + ".tmp"
                with open(tmp_ready, "w", encoding="utf-8") as fh:
                    fh.write("ready\n")
                os.replace(tmp_ready, ready_file)
            return orig_select(rlist, wlist, xlist, timeout)

        select.select = wrapped_select

    target = os.environ.get("TEST_TRACE_TARGET_FUNC", "")
    if target:
        fired = False

        def call_tracer(frame, event, _arg):
            global fired
            if not fired and event == "call" and frame.f_code.co_filename == "<string>" and frame.f_code.co_name == target:
                fired = True
                os.kill(os.getpid(), signal.SIGTERM)
            return call_tracer

        sys.settrace(call_tracer)
`

	sharedT3Repo := filepath.Join(t.TempDir(), "t3code")
	if err := os.MkdirAll(filepath.Join(sharedT3Repo, "apps", "server"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sharedT3Repo, "apps", "server", "package.json"), []byte("{\n  \"name\": \"server\",\n  \"version\": \"1.2.3\"\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = sharedT3Repo
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, gitErr := cmd.CombinedOutput()
		if gitErr != nil {
			t.Fatalf("git %v: %v (%s)", args, gitErr, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-q")
	runGit("add", "apps/server/package.json")
	runGit("commit", "-q", "-m", "release 1.2.3")
	fullSHA := runGit("rev-parse", "HEAD")
	shortRev := fullSHA[:10]
	pubVer := "1.2.3-og-" + shortRev

	newFixture := func(t *testing.T) *archiveFixture {
		t.Helper()
		tmp := t.TempDir()
		scriptsDir := filepath.Join(tmp, "scripts")
		binDir := filepath.Join(tmp, "bin")
		pyHookDir := filepath.Join(tmp, "pyhook")
		for _, d := range []string{scriptsDir, binDir, pyHookDir, filepath.Join(tmp, "runtime", ".build"), filepath.Join(tmp, "runtime", "t3"), filepath.Join(tmp, "runtime", "scripts")} {
			if err := os.MkdirAll(d, 0o750); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(tmp, "runtime", "t3", "build.Dockerfile"), []byte("FROM scratch\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		for name, raw := range runtimeScripts {
			if err := os.WriteFile(filepath.Join(tmp, "runtime", "scripts", name), raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for name, raw := range scriptContents {
			dst := filepath.Join(scriptsDir, name)
			if err := os.WriteFile(dst, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dst, 0o700); err != nil { //nolint:gosec // 测试可执行脚本仅当前用户可读写执行
				t.Fatal(err)
			}
		}
		invokedMarker := filepath.Join(tmp, "docker-invoked")
		mockDocker := filepath.Join(binDir, "docker")
		mockDockerSrc := `#!/usr/bin/env python3
import hashlib, io, json, os, subprocess, sys, tarfile
with open(` + strconvQuote(invokedMarker) + `, "a", encoding="utf-8") as fp:
    fp.write("1\n")
cmd = sys.argv[1] if len(sys.argv) > 1 else ""
if cmd == "buildx" and len(sys.argv) > 2 and sys.argv[2] == "imagetools" and len(sys.argv) > 3 and sys.argv[3] == "inspect":
    if os.environ.get("MOCK_ARTIFACT_EXISTS") != "1":
        sys.exit(1)
    if "--format" in sys.argv:
        recipe = os.environ.get("MOCK_ARTIFACT_RECIPE")
        if recipe is None and os.path.isfile("runtime/t3/build.Dockerfile"):
            recipe = hashlib.sha256(open("runtime/t3/build.Dockerfile", "rb").read()).hexdigest()
        labels = {}
        if recipe:
            labels["org.opengent.t3code.recipe"] = recipe
        print(json.dumps({"config": {"Labels": labels}}))
    sys.exit(0)
if cmd == "manifest" and len(sys.argv) > 2 and sys.argv[2] == "inspect":
    sys.exit(0 if os.environ.get("MOCK_ARTIFACT_EXISTS") == "1" else 1)
if cmd == "buildx" and len(sys.argv) > 2 and sys.argv[2] == "inspect":
    print("Driver: " + os.environ.get("MOCK_BUILDX_DRIVER", "docker-container"))
    sys.exit(0)
if cmd == "info":
    print(os.environ.get("MOCK_DOCKER_DRIVER_STATUS", ""))
    sys.exit(0)
if cmd == "buildx" and len(sys.argv) > 2 and sys.argv[2] == "build":
    if "--target" in sys.argv:
        target = sys.argv[sys.argv.index("--target") + 1]
        platform = sys.argv[sys.argv.index("--platform") + 1]
        build = dict(sys.argv[i + 1].split("=", 1) for i, arg in enumerate(sys.argv) if arg == "--build-arg")
        with open("runtime-build.log", "a", encoding="utf-8") as log:
            print(target, platform, "push" if "--push" in sys.argv else "local", file=log)
        if target == "runtime-metadata":
            output = sys.argv[sys.argv.index("--output") + 1]
            if not output.startswith("type=local,dest=") or "--push" in sys.argv or "--load" in sys.argv:
                sys.exit("expected local metadata export")
            dest = output.split("dest=", 1)[1]
            os.makedirs(dest, exist_ok=True)
            key = {"linux/amd64": "x64", "linux/arm64": "arm64"}[platform]
            archive = f't3-{build["T3_VERSION"]}-linux-{key}.tar.gz'
            if not os.path.isfile(os.path.join(sys.argv[-1], ".build", "t3-archive", archive)):
                sys.exit("missing staged archive")
            source = os.path.join(os.path.dirname(dest), "SOURCE-" + key)
            with open(source, "w", encoding="utf-8") as fh:
                fh.write("archive " + archive)
            migrations = os.path.join(dest, "MIGRATIONS.json")
            with open(migrations, "w", encoding="utf-8") as fh:
                json.dump([1, 3] if platform == os.getenv("MOCK_MIGRATION_CONFLICT") else [1, 2], fh)
            manifest = os.path.join(dest, "runtime.json")
            subprocess.run([
                sys.executable, os.path.join(sys.argv[-1], "scripts", "write-runtime-manifest.py"),
                build["RUNTIME_VERSION"], build["T3_VERSION"], build.get("MIN_CLIENT_VERSION", ""), build["RUNTIME_FEATURES"],
                "--runtime-agent-version", build["RUNTIME_AGENT_VERSION"],
                "--settings-defaults-digest", build.get("SETTINGS_DEFAULTS_DIGEST", ""),
                "--migrations-file", migrations, "--controlled-access-v2=false",
            ], env=dict(os.environ, OPENGENT_T3_SOURCE_PATH=source, OPENGENT_MANIFEST_OUTPUT_PATH=manifest), check=True)
            sys.exit(0)
        if target in ("full", "base"):
            expected = {"T3_V2_MIGRATIONS": "1,2", "T3_V2_MIGRATIONS_KNOWN": "true",
                        "CONTROLLED_ACCESS_V2": "false", "CONTROLLED_ACCESS_V2_KNOWN": "true"}
            if any(build.get(key) != value for key, value in expected.items()) or not build.get("RUNTIME_MANIFEST_SHA256"):
                sys.exit("final runtime metadata missing or inconsistent")
    meta_file = ""
    for idx, arg in enumerate(sys.argv):
        if arg == "--metadata-file" and idx + 1 < len(sys.argv):
            meta_file = sys.argv[idx + 1]
    digest = os.environ.get("MOCK_PUSH_DIGEST", "")
    if meta_file and digest:
        with open(meta_file, "w", encoding="utf-8") as mf:
            mf.write(f'{{"containerimage.digest": "{digest}"}}\n')
    sys.exit(0)
if cmd == "pull" or cmd == "build" or cmd == "push":
    sys.exit(0)
if cmd == "image" and sys.argv[2] == "inspect":
    label = os.environ.get("MOCK_COMMIT_LABEL")
    if label is None:
        label = os.environ["T3_REV"] + "000000000000000000000000000000"
    recipe = os.environ.get("MOCK_RECIPE_LABEL", "")
    labels = {}
    if label:
        labels["org.opengent.t3code.commit"] = label
    if recipe:
        labels["org.opengent.t3code.recipe"] = recipe
    print(json.dumps({"Id": "sha256:deadbeef", "Config": {"Labels": labels}}))
    sys.exit(0)
if cmd == "create":
    print("cid-123")
    sys.exit(0)
if cmd == "rm":
    sys.exit(0)
if cmd == "cp":
    dst = sys.argv[3].rstrip("/.")
    ver = os.environ.get("MOCK_ARCHIVE_VER") or ("0.1.7-og-" + os.environ["T3_REV"])
    body_bytes = b"" if os.environ.get("MOCK_EMPTY_MEMBERS") == "1" else b"ok"
    cli_mode = int(os.environ.get("MOCK_CLI_MODE", "0755"), 8)
    for arch in ("x64", "arm64"):
        p = os.path.join(dst, f"t3-{ver}-linux-{arch}.tar.gz")
        with tarfile.open(p, "w:gz") as tf:
            for name, mode in (("pkg/t3", cli_mode), ("pkg/client/index.html", 0o644)):
                ti = tarfile.TarInfo(name=name)
                ti.size = len(body_bytes)
                ti.mode = mode
                tf.addfile(ti, fileobj=io.BytesIO(body_bytes))
    wp = os.path.join(dst, f"t3-web-opengent-{ver}.tar.gz")
    with tarfile.open(wp, "w:gz") as tf:
        ti = tarfile.TarInfo(name="index.html")
        ti.size = len(body_bytes)
        ti.mode = 0o644
        tf.addfile(ti, fileobj=io.BytesIO(body_bytes))
        if os.environ.get("MOCK_DUP_EMPTY_WEB") == "1":
            ti2 = tarfile.TarInfo(name="index.html")
            ti2.size = 0
            ti2.mode = 0o644
            tf.addfile(ti2, fileobj=io.BytesIO(b""))
    if os.environ.get("MOCK_TRUNCATE_TRAILER") == "1":
        xp = os.path.join(dst, f"t3-{ver}-linux-x64.tar.gz")
        raw = open(xp, "rb").read()
        open(xp, "wb").write(raw[:-8])
    sys.exit(0)
sys.exit(1)
`
		if err := os.WriteFile(mockDocker, []byte(mockDockerSrc), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(mockDocker, 0o700); err != nil { //nolint:gosec // 测试 mock 可执行脚本仅当前用户可读写执行
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pyHookDir, "sitecustomize.py"), []byte(siteCustomize), 0o600); err != nil {
			t.Fatal(err)
		}
		baseEnv := append([]string{}, os.Environ()...)
		baseEnv = append(baseEnv,
			"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"T3_PUBLISH_FORCE=1",
		)
		return &archiveFixture{
			dir:           tmp,
			pyHookDir:     pyHookDir,
			invokedMarker: invokedMarker,
			archiveDir:    filepath.Join(tmp, "runtime", ".build", "t3-archive"),
			baseEnv:       baseEnv,
		}
	}

	t.Run("queued-lock-waiter", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		lockPath := filepath.Join(fx.dir, "runtime", ".build", ".t3-archive.lock")
		lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			_ = lockFile.Close()
			t.Fatal(err)
		}
		readyFile := filepath.Join(fx.dir, "waiter.ready")
		waiter := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
		waiter.Dir = fx.dir
		waiter.Env = append(append([]string{}, fx.baseEnv...),
			"T3_REV=aaaaaaaaaa",
			"PYTHONPATH="+fx.pyHookDir,
			"TEST_STARTUP_DELAY_MS=30",
			"TEST_LOCK_WAIT_READY_FILE="+readyFile,
		)
		if err := waiter.Start(); err != nil {
			_ = lockFile.Close()
			t.Fatal(err)
		}
		readyDeadline := time.Now().Add(5 * time.Second)
		for {
			if _, err := os.Stat(readyFile); err == nil {
				break
			}
			if time.Now().After(readyDeadline) {
				_ = waiter.Process.Kill()
				_ = waiter.Wait()
				_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
				_ = lockFile.Close()
				t.Fatal("timed out waiting for queued lock waiter to enter lock-wait loop")
			}
			time.Sleep(10 * time.Millisecond)
		}
		startCancel := time.Now()
		_ = waiter.Process.Signal(syscall.SIGTERM)
		waitErr := waiter.Wait()
		cancelElapsed := time.Since(startCancel)
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		_ = lockFile.Close()

		if exitCodeOf(waitErr) != 128+int(syscall.SIGTERM) {
			t.Fatalf("queued waiter exit = %v (code %d), want 143", waitErr, exitCodeOf(waitErr))
		}
		if cancelElapsed > 500*time.Millisecond {
			t.Fatalf("queued waiter took %v to exit under held LOCK_EX", cancelElapsed)
		}
		if _, err := os.Stat(fx.invokedMarker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("queued waiter invoked child build before acquiring lock")
		}
		fx.assertNoStrayBuildFiles(t)
	})

	t.Run("pre-popen-cancel", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		prePopen := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
		prePopen.Dir = fx.dir
		prePopen.Env = append(append([]string{}, fx.baseEnv...),
			"T3_REV=bbbbbbbbbb",
			"PYTHONPATH="+fx.pyHookDir,
			"TEST_TRACE_TARGET_FUNC=launch_child",
		)
		prePopenErr := prePopen.Run()
		if exitCodeOf(prePopenErr) != 128+int(syscall.SIGTERM) {
			t.Fatalf("before_popen exit = %v (code %d), want 143", prePopenErr, exitCodeOf(prePopenErr))
		}
		if _, err := os.Stat(fx.invokedMarker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("before_popen still invoked Popen/docker after SIGTERM was recorded")
		}
		fx.assertNoStrayBuildFiles(t)
	})

	t.Run("atomic-swap-and-pre-swap-cancel", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		initRun := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
		initRun.Dir = fx.dir
		initRun.Env = append(append([]string{}, fx.baseEnv...), "T3_REV=bbbbbbbbbb")
		if out, err := initRun.CombinedOutput(); err != nil {
			t.Fatalf("initial fetch failed: %v (%s)", err, out)
		}
		revPath := filepath.Join(fx.archiveDir, ".t3code-rev")
		gotRev, err := os.ReadFile(revPath)
		if err != nil || strings.TrimSpace(string(gotRev)) != "bbbbbbbbbb" {
			t.Fatalf("initial archive rev = %q (%v), want bbbbbbbbbb", gotRev, err)
		}

		preSwap := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
		preSwap.Dir = fx.dir
		preSwap.Env = append(append([]string{}, fx.baseEnv...),
			"T3_REV=cccccccccc",
			"PYTHONPATH="+fx.pyHookDir,
			"TEST_TRACE_TARGET_FUNC=publish_stage",
		)
		preSwapErr := preSwap.Run()
		if exitCodeOf(preSwapErr) != 128+int(syscall.SIGTERM) {
			t.Fatalf("before_swap exit = %v (code %d), want 143", preSwapErr, exitCodeOf(preSwapErr))
		}
		gotRevAfterCancel, err := os.ReadFile(revPath)
		if err != nil || strings.TrimSpace(string(gotRevAfterCancel)) != "bbbbbbbbbb" {
			t.Fatalf("archive rev after before_swap cancel = %q (%v), want preserved bbbbbbbbbb", gotRevAfterCancel, err)
		}
		fx.assertNoStrayBuildFiles(t)

		swapRun := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
		swapRun.Dir = fx.dir
		swapRun.Env = append(append([]string{}, fx.baseEnv...), "T3_REV=dddddddddd")
		if out, err := swapRun.CombinedOutput(); err != nil {
			t.Fatalf("swap fetch failed: %v (%s)", err, out)
		}
		gotRevAfterSwap, err := os.ReadFile(revPath)
		if err != nil || strings.TrimSpace(string(gotRevAfterSwap)) != "dddddddddd" {
			t.Fatalf("archive rev after swap = %q (%v), want dddddddddd", gotRevAfterSwap, err)
		}
		if _, err := os.Stat(filepath.Join(fx.archiveDir, "t3-0.1.7-og-dddddddddd-linux-x64.tar.gz")); err != nil {
			t.Fatalf("expected swapped dddddddddd x64 archive: %v", err)
		}
		if _, err := os.Stat(filepath.Join(fx.archiveDir, "t3-0.1.7-og-bbbbbbbbbb-linux-x64.tar.gz")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("old bbbbbbbbbb archive should have been swapped out and removed")
		}
		fx.assertNoStrayBuildFiles(t)
	})

	for _, badVer := range []string{"0.1.7-og-cccccccccc", "0.1.7-rc.1.og-cccccccccc"} {
		t.Run("mismatched-archive/"+badVer, func(t *testing.T) {
			t.Parallel()
			fx := newFixture(t)
			if err := os.MkdirAll(fx.archiveDir, 0o750); err != nil {
				t.Fatal(err)
			}
			revPath := filepath.Join(fx.archiveDir, ".t3code-rev")
			if err := os.WriteFile(revPath, []byte("dddddddddd\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			mismatchRun := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
			mismatchRun.Dir = fx.dir
			mismatchRun.Env = append(append([]string{}, fx.baseEnv...),
				"T3_REV=bbbbbbbbbb",
				"MOCK_COMMIT_LABEL=bbbbbbbbbb000000000000000000000000000000",
				"MOCK_ARCHIVE_VER="+badVer,
			)
			if err := mismatchRun.Run(); err == nil {
				t.Fatalf("fetch unexpectedly accepted mismatched archive version %s for rev bbbbbbbbbb", badVer)
			}
			gotRevAfterMismatch, err := os.ReadFile(revPath)
			if err != nil || strings.TrimSpace(string(gotRevAfterMismatch)) != "dddddddddd" {
				t.Fatalf("mismatched archive overwrote existing cache: %q (%v)", gotRevAfterMismatch, err)
			}
			fx.assertNoStrayBuildFiles(t)
		})
	}

	t.Run("release-tag-unlabeled-rejected", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		noLabelTagRun := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
		noLabelTagRun.Dir = fx.dir
		noLabelTagRun.Env = append(append([]string{}, fx.baseEnv...),
			"T3_REV=eeeeeeeeee",
			"MOCK_COMMIT_LABEL=",
			"MOCK_ARCHIVE_VER=0.1.7",
		)
		if err := noLabelTagRun.Run(); err == nil {
			t.Fatal("fetch unexpectedly accepted pure release version without org.opengent.t3code.commit label")
		}
		fx.assertNoStrayBuildFiles(t)
	})

	t.Run("release-tag-labeled-accepted", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		labeledTagRun := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
		labeledTagRun.Dir = fx.dir
		labeledTagRun.Env = append(append([]string{}, fx.baseEnv...),
			"T3_REV=eeeeeeeeee",
			"MOCK_COMMIT_LABEL=eeeeeeeeee000000000000000000000000000000",
			"MOCK_ARCHIVE_VER=0.1.7",
		)
		if out, err := labeledTagRun.CombinedOutput(); err != nil {
			t.Fatalf("labeled release tag fetch failed: %v (%s)", err, out)
		}
		gotRevAfterTag, err := os.ReadFile(filepath.Join(fx.archiveDir, ".t3code-rev"))
		if err != nil || strings.TrimSpace(string(gotRevAfterTag)) != "eeeeeeeeee" {
			t.Fatalf("archive rev after labeled tag fetch = %q (%v), want eeeeeeeeee", gotRevAfterTag, err)
		}
		fx.assertNoStrayBuildFiles(t)
	})

	for _, bogusVer := range []string{
		"0.1.7-og-cccccccccc+buildlog-bbbbbbbbbb",
		"0.1.7-og-cccccccccc+buildlog.og-bbbbbbbbbb",
	} {
		t.Run("bogus-version/"+bogusVer, func(t *testing.T) {
			t.Parallel()
			fx := newFixture(t)
			fx.addRuntimeBuildStubs(t)

			bogusFetch := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
			bogusFetch.Dir = fx.dir
			bogusFetch.Env = append(append([]string{}, fx.baseEnv...),
				"T3_REV=bbbbbbbbbb",
				"MOCK_COMMIT_LABEL=bbbbbbbbbb000000000000000000000000000000",
				"MOCK_ARCHIVE_VER="+bogusVer,
			)
			if err := bogusFetch.Run(); err == nil {
				t.Fatalf("fetch unexpectedly accepted bogus archive version %s", bogusVer)
			}

			if err := os.RemoveAll(fx.archiveDir); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(fx.archiveDir, 0o750); err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"x64", "arm64"} {
				writeValidTarGz(t, filepath.Join(fx.archiveDir, "t3-"+bogusVer+"-linux-"+key+".tar.gz"))
			}
			bogusMulti := exec.Command("bash", "scripts/build-runtime-multiarch.sh", "--image", "registry.example.com/opengent/runtime:test", "--dry-run")
			bogusMulti.Dir = fx.dir
			bogusMulti.Env = append(append([]string{}, fx.baseEnv...), "T3_REV=bbbbbbbbbb")
			if out, err := bogusMulti.CombinedOutput(); err == nil {
				t.Fatalf("build-runtime-multiarch.sh unexpectedly accepted %s without metadata: %s", bogusVer, out)
			}
		})
	}

	t.Run("prerelease-version", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		fx.addRuntimeBuildStubs(t)

		previewVer := "0.1.7-og-preview.og-bbbbbbbbbb"
		previewFetch := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
		previewFetch.Dir = fx.dir
		previewFetch.Env = append(append([]string{}, fx.baseEnv...),
			"T3_REV=bbbbbbbbbb",
			"MOCK_COMMIT_LABEL=bbbbbbbbbb000000000000000000000000000000",
			"MOCK_ARCHIVE_VER="+previewVer,
		)
		if out, err := previewFetch.CombinedOutput(); err != nil {
			t.Fatalf("fetch rejected valid pre-release version %s: %v (%s)", previewVer, err, out)
		}
		previewMultiWithMeta := exec.Command("bash", "scripts/build-runtime-multiarch.sh", "--image", "registry.example.com/opengent/runtime:test", "--dry-run")
		previewMultiWithMeta.Dir = fx.dir
		previewMultiWithMeta.Env = append(append([]string{}, fx.baseEnv...), "T3_REV=bbbbbbbbbb")
		if out, err := previewMultiWithMeta.CombinedOutput(); err != nil {
			t.Fatalf("build-runtime-multiarch.sh rejected valid pre-release version %s with metadata: %v (%s)", previewVer, err, out)
		}
		if err := os.Remove(filepath.Join(fx.archiveDir, ".t3code-rev")); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(fx.archiveDir, ".t3code-version")); err != nil {
			t.Fatal(err)
		}
		previewMultiNoMeta := exec.Command("bash", "scripts/build-runtime-multiarch.sh", "--image", "registry.example.com/opengent/runtime:test", "--dry-run")
		previewMultiNoMeta.Dir = fx.dir
		previewMultiNoMeta.Env = append(append([]string{}, fx.baseEnv...), "T3_REV=bbbbbbbbbb")
		if out, err := previewMultiNoMeta.CombinedOutput(); err != nil {
			t.Fatalf("build-runtime-multiarch.sh rejected valid pre-release version %s without metadata: %v (%s)", previewVer, err, out)
		}
	})

	t.Run("verified-release-without-local-git-tag", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		fx.addRuntimeBuildStubs(t)
		fx.linkT3Repo(t, sharedT3Repo)

		releaseFetch := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
		releaseFetch.Dir = fx.dir
		releaseFetch.Env = append(append([]string{}, fx.baseEnv...),
			"T3_REV="+shortRev,
			"MOCK_COMMIT_LABEL="+fullSHA,
			"MOCK_ARCHIVE_VER=1.2.3",
		)
		if out, err := releaseFetch.CombinedOutput(); err != nil {
			t.Fatalf("fetch release archive failed: %v (%s)", err, out)
		}
		untaggedConsumerMulti := exec.Command("bash", "scripts/build-runtime-multiarch.sh", "--image", "registry.example.com/opengent/runtime:test", "--dry-run")
		untaggedConsumerMulti.Dir = fx.dir
		untaggedConsumerMulti.Env = append(append([]string{}, fx.baseEnv...), "T3_REV="+shortRev)
		if out, err := untaggedConsumerMulti.CombinedOutput(); err != nil {
			t.Fatalf("build-runtime-multiarch.sh failed on verified release archive without local git tag: %v (%s)", err, out)
		}
	})

	t.Run("runtime-manifest-build-args", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		fx.addRuntimeBuildStubs(t)
		fx.linkT3Repo(t, sharedT3Repo)

		releaseFetch := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
		releaseFetch.Dir = fx.dir
		releaseFetch.Env = append(append([]string{}, fx.baseEnv...),
			"T3_REV="+shortRev,
			"MOCK_COMMIT_LABEL="+fullSHA,
			"MOCK_ARCHIVE_VER=1.2.3",
		)
		if out, err := releaseFetch.CombinedOutput(); err != nil {
			t.Fatalf("fetch release archive failed: %v (%s)", err, out)
		}

		cmd := exec.Command("bash", "scripts/build-runtime-multiarch.sh", "--image", "registry.example.com/opengent/runtime:v0.1.15", "--runtime-version", "v0.1.15", "--dry-run")
		cmd.Dir = fx.dir
		cmd.Env = append(append([]string{}, fx.baseEnv...), "T3_REV="+shortRev)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("dry-run failed: %v (%s)", err, out)
		}
		text := strings.ReplaceAll(string(out), `\,`, ",")
		for _, want := range []string{
			"T3_VERSION=1.2.3",
			"RUNTIME_VERSION=v0.1.15",
			"RUNTIME_FEATURES=trusted_issuer,mcp_assertion,ide:code-server,acp:qwen-code,agent-packages,managed_policy",
		} {
			if !strings.Contains(text, want) {
				t.Fatalf("dry-run output missing %q: %s", want, text)
			}
		}

		latestCmd := exec.Command("bash", "scripts/build-runtime-multiarch.sh", "--image", "registry.example.com/opengent/runtime:latest", "--runtime-version", "latest", "--dry-run")
		latestCmd.Dir = fx.dir
		latestCmd.Env = append(append([]string{}, fx.baseEnv...), "T3_REV="+shortRev)
		if out, err := latestCmd.CombinedOutput(); err == nil {
			t.Fatalf("expected latest runtime version to be rejected, got: %s", out)
		}

		dirtyPushCmd := exec.Command("bash", "scripts/build-runtime-multiarch.sh", "--image", "registry.example.com/opengent/runtime:v0.1.15-dirty", "--runtime-version", "v0.1.15-dirty", "--push", "--dry-run")
		dirtyPushCmd.Dir = fx.dir
		dirtyPushCmd.Env = append(append([]string{}, fx.baseEnv...), "T3_REV="+shortRev)
		if out, err := dirtyPushCmd.CombinedOutput(); err == nil {
			t.Fatalf("expected dirty runtime version with --push to be rejected, got: %s", out)
		}
	})

	t.Run("runtime-post-push-automation", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		fx.addRuntimeBuildStubs(t)
		fx.linkT3Repo(t, sharedT3Repo)

		releaseFetch := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
		releaseFetch.Dir = fx.dir
		releaseFetch.Env = append(append([]string{}, fx.baseEnv...),
			"T3_REV="+shortRev,
			"MOCK_COMMIT_LABEL="+fullSHA,
			"MOCK_ARCHIVE_VER=1.2.3",
		)
		if out, err := releaseFetch.CombinedOutput(); err != nil {
			t.Fatalf("fetch release archive failed: %v (%s)", err, out)
		}

		noSnap := exec.Command("bash", "scripts/build-runtime-multiarch.sh", "--image", "registry.example.com/opengent/runtime:v0.1.15", "--runtime-version", "v0.1.15", "--dry-run")
		noSnap.Dir = fx.dir
		noSnap.Env = append(append([]string{}, fx.baseEnv...), "T3_REV="+shortRev, "MOCK_BUILDX_DRIVER=docker")
		if out, err := noSnap.CombinedOutput(); err == nil {
			t.Fatalf("expected docker driver without containerd snapshotter to fail, got: %s", out)
		}

		withSnap := exec.Command("bash", "scripts/build-runtime-multiarch.sh", "--image", "registry.example.com/opengent/runtime:v0.1.15", "--runtime-version", "v0.1.15", "--dry-run")
		withSnap.Dir = fx.dir
		withSnap.Env = append(append([]string{}, fx.baseEnv...), "T3_REV="+shortRev, "MOCK_BUILDX_DRIVER=docker", "MOCK_DOCKER_DRIVER_STATUS=[[driver-type io.containerd.snapshotter.v1]]")
		if out, err := withSnap.CombinedOutput(); err != nil {
			t.Fatalf("expected docker driver with containerd snapshotter to succeed: %v (%s)", err, out)
		}

		for _, flag := range []string{"--update-bootstrap", "--register"} {
			bad := exec.Command("bash", "scripts/build-runtime-multiarch.sh", "--image", "registry.example.com/opengent/runtime:v0.1.15", "--runtime-version", "v0.1.15", flag, "--dry-run")
			bad.Dir = fx.dir
			bad.Env = append(append([]string{}, fx.baseEnv...), "T3_REV="+shortRev)
			if out, err := bad.CombinedOutput(); err == nil {
				t.Fatalf("expected %s without --push to fail, got: %s", flag, out)
			}
		}

		helmDir := filepath.Join(fx.dir, "deploy", "helm", "opengent")
		composeDir := filepath.Join(fx.dir, "deploy", "compose")
		for _, d := range []string{helmDir, composeDir} {
			if err := os.MkdirAll(d, 0o750); err != nil {
				t.Fatal(err)
			}
		}
		helmFile := filepath.Join(helmDir, "values.yaml")
		composeFile := filepath.Join(composeDir, ".env.example")
		if err := os.WriteFile(helmFile, []byte("runtime:\n  bootstrapImageRef: \"\"\n  bootstrapManifestFile: \"\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(composeFile, []byte("# OPENGENT_RUNTIME__BOOTSTRAP_IMAGE_REF=old\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		ogctlLog := filepath.Join(fx.dir, "ogctl-args.txt")
		mockOgctl := filepath.Join(fx.dir, "bin", "ogctl")
		ogctlScript := "#!/usr/bin/env python3\nimport sys\nwith open(" + strconvQuote(ogctlLog) + ", 'w', encoding='utf-8') as f:\n    f.write(' '.join(sys.argv[1:]))\nprint('{\"created\":true}')\n"
		if err := os.WriteFile(mockOgctl, []byte(ogctlScript), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(mockOgctl, 0o700); err != nil { //nolint:gosec // 测试 mock 可执行脚本仅当前用户可读写执行
			t.Fatal(err)
		}
		tokenFile := filepath.Join(fx.dir, "platform.token")
		if err := os.WriteFile(tokenFile, []byte("ogt_test\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		const digest = "sha256:1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef"
		const wantRef = "registry.example.com/opengent/runtime@" + digest

		newPush := func() *exec.Cmd {
			cmd := exec.Command("bash", "scripts/build-runtime-multiarch.sh",
				"--image", "registry.example.com/opengent/runtime:v0.1.15",
				"--runtime-version", "v0.1.15",
				"--push", "--update-bootstrap", "--register", "--no-auto-verify", "--token-file", tokenFile)
			cmd.Dir = fx.dir
			cmd.Env = append(append([]string{}, fx.baseEnv...), "T3_REV="+shortRev, "MOCK_PUSH_DIGEST="+digest)
			return cmd
		}
		buildLog := filepath.Join(fx.dir, "runtime-build.log")
		const exports = "runtime-metadata linux/amd64 local\nruntime-metadata linux/arm64 local\n"
		conflict := newPush()
		conflict.Env = append(conflict.Env, "MOCK_MIGRATION_CONFLICT=linux/arm64")
		if out, err := conflict.CombinedOutput(); err == nil || !strings.Contains(string(out), "T3_V2_MIGRATIONS differs across platforms") {
			t.Fatalf("expected migration conflict before push: %v (%s)", err, out)
		}
		if log, err := os.ReadFile(buildLog); err != nil || string(log) != exports {
			t.Fatalf("expected only local exports on conflict, got %q (%v)", log, err)
		}
		if _, err := os.Stat(ogctlLog); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected registration on conflict: %v", err)
		}
		for _, file := range []string{helmFile, composeFile} {
			if raw, err := os.ReadFile(file); err != nil || strings.Contains(string(raw), wantRef) {
				t.Fatalf("unexpected bootstrap update on conflict for %s: %v", file, err)
			}
		}
		if err := os.Remove(buildLog); err != nil {
			t.Fatal(err)
		}

		pushCmd := newPush()
		var stdout, stderr strings.Builder
		pushCmd.Stdout = &stdout
		pushCmd.Stderr = &stderr
		if err := pushCmd.Run(); err != nil {
			t.Fatalf("push+update-bootstrap+register failed: %v (stdout=%q stderr=%q)", err, stdout.String(), stderr.String())
		}
		if log, err := os.ReadFile(buildLog); err != nil || string(log) != exports+"full linux/amd64,linux/arm64 push\n" {
			t.Fatalf("expected two local exports followed by one push, got %q (%v)", log, err)
		}
		if got := strings.TrimSpace(stdout.String()); got != wantRef {
			t.Fatalf("stdout = %q, want %q (stderr=%q)", got, wantRef, stderr.String())
		}
		helmRaw, err := os.ReadFile(helmFile)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(helmRaw), `bootstrapImageRef: "`+wantRef+`"`) {
			t.Fatalf("values.yaml not updated: %s", helmRaw)
		}
		composeRaw, err := os.ReadFile(composeFile)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(composeRaw), "# OPENGENT_RUNTIME__BOOTSTRAP_IMAGE_REF="+wantRef) {
			t.Fatalf(".env.example not updated: %s", composeRaw)
		}
		ogctlArgs, err := os.ReadFile(ogctlLog)
		if err != nil {
			t.Fatal(err)
		}
		wantArgs := "platform runtime register --from-image " + wantRef + " --no-auto-verify --token-file " + tokenFile
		if got := strings.TrimSpace(string(ogctlArgs)); got != wantArgs {
			t.Fatalf("ogctl args = %q, want %q", got, wantArgs)
		}
	})

	t.Run("publish-rejects-zero-byte-x64", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		fx.linkT3Repo(t, sharedT3Repo)
		x64Path, _ := fx.seedPublishArchive(t, shortRev, pubVer)
		if err := os.WriteFile(x64Path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		badPublish := exec.Command("bash", "scripts/publish-t3-runtime.sh")
		badPublish.Dir = fx.dir
		badPublish.Env = append([]string{}, fx.baseEnv...)
		if out, err := badPublish.CombinedOutput(); err == nil {
			t.Fatalf("publish-t3-runtime.sh unexpectedly succeeded with zero-byte linux-x64 archive: %s", out)
		} else if !strings.Contains(string(out), "empty cli archive") || !strings.Contains(string(out), "linux-x64") {
			t.Fatalf("publish-t3-runtime.sh failed with unexpected reason: %s", out)
		}
		if _, err := os.Stat(fx.invokedMarker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("publish-t3-runtime.sh invoked docker despite zero-byte linux-x64 archive")
		}
	})

	for _, badMode := range []int64{0o600, 0o700} {
		t.Run("publish-rejects-cli-mode-"+strings.TrimPrefix(strconvMode(badMode), "0"), func(t *testing.T) {
			t.Parallel()
			fx := newFixture(t)
			fx.linkT3Repo(t, sharedT3Repo)
			x64Path, _ := fx.seedPublishArchive(t, shortRev, pubVer)
			writeTarGzWithMode(t, x64Path, badMode, []byte("ok"))
			badModePublish := exec.Command("bash", "scripts/publish-t3-runtime.sh")
			badModePublish.Dir = fx.dir
			badModePublish.Env = append([]string{}, fx.baseEnv...)
			if out, err := badModePublish.CombinedOutput(); err == nil {
				t.Fatalf("publish-t3-runtime.sh unexpectedly accepted CLI mode %#o: %s", badMode, out)
			}
			if _, err := os.Stat(fx.invokedMarker); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("publish-t3-runtime.sh invoked docker despite CLI mode %#o", badMode)
			}
		})
	}

	t.Run("publish-rejects-dup-empty-web", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		fx.linkT3Repo(t, sharedT3Repo)
		_, webPath := fx.seedPublishArchive(t, shortRev, pubVer)
		writeDupEmptyWebTarGz(t, webPath)
		dupWebPublish := exec.Command("bash", "scripts/publish-t3-runtime.sh")
		dupWebPublish.Dir = fx.dir
		dupWebPublish.Env = append([]string{}, fx.baseEnv...)
		if out, err := dupWebPublish.CombinedOutput(); err == nil {
			t.Fatalf("publish-t3-runtime.sh unexpectedly accepted duplicate web index.html ending in 0 bytes: %s", out)
		}
		if _, err := os.Stat(fx.invokedMarker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("publish-t3-runtime.sh invoked docker despite duplicate web index.html")
		}
	})

	t.Run("publish-rejects-truncated-trailer", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		fx.linkT3Repo(t, sharedT3Repo)
		x64Path, _ := fx.seedPublishArchive(t, shortRev, pubVer)
		rawValid, err := os.ReadFile(x64Path) //nolint:gosec // 测试临时目录下的固定测试归档路径
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(x64Path, rawValid[:len(rawValid)-8], 0o600); err != nil {
			t.Fatal(err)
		}
		truncPublish := exec.Command("bash", "scripts/publish-t3-runtime.sh")
		truncPublish.Dir = fx.dir
		truncPublish.Env = append([]string{}, fx.baseEnv...)
		if out, err := truncPublish.CombinedOutput(); err == nil {
			t.Fatalf("publish-t3-runtime.sh unexpectedly accepted truncated gzip trailer: %s", out)
		}
		if _, err := os.Stat(fx.invokedMarker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("publish-t3-runtime.sh invoked docker despite truncated gzip trailer")
		}
	})

	for _, tc := range []struct {
		name string
		env  string
	}{
		{"empty-members", "MOCK_EMPTY_MEMBERS=1"},
		{"non-executable-cli", "MOCK_CLI_MODE=0600"},
		{"root-only-0700-cli", "MOCK_CLI_MODE=0700"},
		{"duplicate-empty-web", "MOCK_DUP_EMPTY_WEB=1"},
		{"truncated-trailer", "MOCK_TRUNCATE_TRAILER=1"},
	} {
		t.Run("fetch-rejects/"+tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newFixture(t)
			badFetch := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
			badFetch.Dir = fx.dir
			badFetch.Env = append(append([]string{}, fx.baseEnv...), "T3_REV=deadbeef11", tc.env)
			if out, err := badFetch.CombinedOutput(); err == nil {
				t.Fatalf("fetch-t3-runtime.sh unexpectedly accepted %s: %s", tc.name, out)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		write func(*testing.T, string)
	}{
		{"symlink-member", writeSymlinkTarGz},
		{"dot-slash-cli", writeDotSlashCliTarGz},
		{"non-dir-parent", writeNonDirParentTarGz},
		{"untraversable-parent", writeUntraversableParentTarGz},
		{"mismatched-top-dir", writeMismatchedTopDirTarGz},
	} {
		t.Run("bad-tar-shape/"+tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newFixture(t)
			fx.addRuntimeBuildStubs(t)
			fx.linkT3Repo(t, sharedT3Repo)
			x64Path, _ := fx.seedPublishArchive(t, shortRev, pubVer)
			tc.write(t, x64Path)
			badPublish := exec.Command("bash", "scripts/publish-t3-runtime.sh")
			badPublish.Dir = fx.dir
			badPublish.Env = append([]string{}, fx.baseEnv...)
			if out, err := badPublish.CombinedOutput(); err == nil {
				t.Fatalf("publish-t3-runtime.sh unexpectedly accepted %s: %s", tc.name, out)
			}
			if _, err := os.Stat(fx.invokedMarker); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("publish-t3-runtime.sh invoked docker despite %s", tc.name)
			}
			badMulti := exec.Command("bash", "scripts/build-runtime-multiarch.sh", "--image", "registry.example.com/opengent/runtime:test", "--dry-run")
			badMulti.Dir = fx.dir
			badMulti.Env = append(append([]string{}, fx.baseEnv...), "T3_REV="+shortRev)
			if out, err := badMulti.CombinedOutput(); err == nil {
				t.Fatalf("build-runtime-multiarch.sh --dry-run unexpectedly accepted %s: %s", tc.name, out)
			}
		})
	}

	t.Run("good-publish", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		fx.linkT3Repo(t, sharedT3Repo)
		fx.seedPublishArchive(t, shortRev, pubVer)
		goodPublish := exec.Command("bash", "scripts/publish-t3-runtime.sh")
		goodPublish.Dir = fx.dir
		goodPublish.Env = append([]string{}, fx.baseEnv...)
		if out, err := goodPublish.CombinedOutput(); err != nil {
			t.Fatalf("publish-t3-runtime.sh failed on valid archives: %v (%s)", err, out)
		}
		if _, err := os.Stat(fx.invokedMarker); err != nil {
			t.Fatalf("expected publish-t3-runtime.sh to invoke docker for valid archives: %v", err)
		}
	})

	t.Run("publish-rejects-unpushed-t3code-without-force", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		originBare := filepath.Join(t.TempDir(), "origin.git")
		localT3 := filepath.Join(fx.dir, "t3code")
		for _, args := range [][]string{
			{"init", "--bare", "-b", "main", originBare},
			{"init", "-b", "main", localT3},
			{"-C", localT3, "config", "user.email", "test@example.com"},
			{"-C", localT3, "config", "user.name", "Test"},
			{"-C", localT3, "commit", "--allow-empty", "-m", "pushed-base"},
			{"-C", localT3, "remote", "add", "origin", originBare},
			{"-C", localT3, "push", "-q", "origin", "main"},
			{"-C", localT3, "commit", "--allow-empty", "-m", "unpushed-head"},
		} {
			cmd := exec.Command("git", args...) //nolint:gosec // 测试临时 Git 仓库固定参数
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v (%s)", args, err, out)
			}
		}
		shaOut, err := exec.Command("git", "-C", localT3, "rev-parse", "HEAD").Output() //nolint:gosec // 测试临时目录
		if err != nil {
			t.Fatal(err)
		}
		unpushedRev := strings.TrimSpace(string(shaOut))[:10]
		fx.seedPublishArchive(t, unpushedRev, "0.1.7-og-"+unpushedRev)
		envWithoutForce := make([]string, 0, len(fx.baseEnv))
		for _, kv := range fx.baseEnv {
			if !strings.HasPrefix(kv, "T3_PUBLISH_FORCE=") {
				envWithoutForce = append(envWithoutForce, kv)
			}
		}
		unpushedPublish := exec.Command("bash", "scripts/publish-t3-runtime.sh")
		unpushedPublish.Dir = fx.dir
		unpushedPublish.Env = append(envWithoutForce, "T3_PUBLISH_SKIP_SDK_CHECK=1")
		if out, err := unpushedPublish.CombinedOutput(); err == nil {
			t.Fatalf("publish-t3-runtime.sh unexpectedly succeeded on unpushed t3code commit: %s", out)
		} else if !strings.Contains(string(out), "is not merged/pushed into origin/main") {
			t.Fatalf("expected specific unpushed rejection message, got: %s", out)
		}
		if _, err := os.Stat(fx.invokedMarker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("publish-t3-runtime.sh invoked docker despite unpushed t3code commit")
		}
	})

	t.Run("build-t3-runtime-reuses-verified-local-cache", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		fx.linkT3Repo(t, sharedT3Repo)
		fx.seedPublishArchive(t, shortRev, pubVer)
		cachedBuild := exec.Command("bash", "scripts/build-t3-runtime.sh", "all")
		cachedBuild.Dir = fx.dir
		cachedBuild.Env = append([]string{}, fx.baseEnv...)
		out, err := cachedBuild.CombinedOutput()
		if err != nil {
			t.Fatalf("build-t3-runtime.sh failed on verified local cache: %v (%s)", err, out)
		}
		if !strings.Contains(string(out), "reusing verified local t3") {
			t.Fatalf("expected local cache hit log, got: %s", out)
		}
		if _, err := os.Stat(fx.invokedMarker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected build-t3-runtime.sh cache hit not to invoke docker")
		}
		fx.assertNoStrayBuildFiles(t)

		if err := os.WriteFile(filepath.Join(fx.dir, "runtime", "t3", "build.Dockerfile"), []byte("FROM scratch\n# updated\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		rebuilt := exec.Command("bash", "scripts/build-t3-runtime.sh", "all")
		rebuilt.Dir = fx.dir
		rebuilt.Env = append([]string{}, fx.baseEnv...)
		out2, _ := rebuilt.CombinedOutput()
		if strings.Contains(string(out2), "reusing verified local t3") || !strings.Contains(string(out2), "building t3") {
			t.Fatalf("expected Dockerfile change to bypass local cache and invoke docker build, got: %s", out2)
		}
		if _, err := os.Stat(fx.invokedMarker); err != nil {
			t.Fatalf("expected docker build invocation after Dockerfile change: %v", err)
		}
		fx.assertNoStrayBuildFiles(t)
	})

	t.Run("fetch-t3-runtime-reuses-verified-local-cache", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		fx.seedPublishArchive(t, shortRev, pubVer)
		cachedFetch := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
		cachedFetch.Dir = fx.dir
		cachedFetch.Env = append(append([]string{}, fx.baseEnv...), "T3_REV="+shortRev)
		out, err := cachedFetch.CombinedOutput()
		if err != nil {
			t.Fatalf("fetch-t3-runtime.sh failed on verified local cache: %v (%s)", err, out)
		}
		if !strings.Contains(string(out), "reusing verified local t3") {
			t.Fatalf("expected fetch local cache hit log, got: %s", out)
		}
		if _, err := os.Stat(fx.invokedMarker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected fetch-t3-runtime.sh cache hit not to invoke docker")
		}
		fx.assertNoStrayBuildFiles(t)

		forcedFetch := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
		forcedFetch.Dir = fx.dir
		forcedFetch.Env = append(append([]string{}, fx.baseEnv...),
			"T3_REV="+shortRev,
			"T3_FORCE_FETCH=1",
			"MOCK_COMMIT_LABEL="+fullSHA,
			"MOCK_ARCHIVE_VER="+pubVer,
		)
		if out, err := forcedFetch.CombinedOutput(); err != nil {
			t.Fatalf("fetch-t3-runtime.sh with T3_FORCE_FETCH=1 failed: %v (%s)", err, out)
		}
		if _, err := os.Stat(fx.invokedMarker); err != nil {
			t.Fatalf("expected T3_FORCE_FETCH=1 to invoke docker: %v", err)
		}
		fx.assertNoStrayBuildFiles(t)
	})

	t.Run("publish-skips-when-artifact-already-in-registry", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t)
		originBare := filepath.Join(t.TempDir(), "origin.git")
		localT3 := filepath.Join(fx.dir, "t3code")
		for _, args := range [][]string{
			{"init", "--bare", "-b", "main", originBare},
			{"init", "-b", "main", localT3},
			{"-C", localT3, "config", "user.email", "test@example.com"},
			{"-C", localT3, "config", "user.name", "Test"},
		} {
			cmd := exec.Command("git", args...) //nolint:gosec // 测试临时 Git 仓库固定参数
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v (%s)", args, err, out)
			}
		}
		if err := os.MkdirAll(filepath.Join(localT3, "apps", "server"), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(localT3, "apps", "server", "package.json"), []byte("{\n  \"name\": \"server\",\n  \"version\": \"1.2.3\"\n}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{
			{"-C", localT3, "add", "apps/server/package.json"},
			{"-C", localT3, "commit", "-q", "-m", "pushed-base"},
			{"-C", localT3, "remote", "add", "origin", originBare},
			{"-C", localT3, "push", "-q", "origin", "main"},
		} {
			cmd := exec.Command("git", args...) //nolint:gosec // 测试临时 Git 仓库固定参数
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v (%s)", args, err, out)
			}
		}
		shaOut, err := exec.Command("git", "-C", localT3, "rev-parse", "HEAD").Output() //nolint:gosec // 测试临时目录
		if err != nil {
			t.Fatal(err)
		}
		pushedRev := strings.TrimSpace(string(shaOut))[:10]
		fx.seedPublishArchive(t, pushedRev, "1.2.3-og-"+pushedRev)
		envWithoutForce := make([]string, 0, len(fx.baseEnv))
		for _, kv := range fx.baseEnv {
			if !strings.HasPrefix(kv, "T3_PUBLISH_FORCE=") {
				envWithoutForce = append(envWithoutForce, kv)
			}
		}
		skipPublish := exec.Command("bash", "scripts/publish-t3-runtime.sh")
		skipPublish.Dir = fx.dir
		skipPublish.Env = append(envWithoutForce, "T3_PUBLISH_SKIP_SDK_CHECK=1", "MOCK_ARTIFACT_EXISTS=1")
		out, err := skipPublish.CombinedOutput()
		if err != nil {
			t.Fatalf("publish-t3-runtime.sh failed when artifact already exists: %v (%s)", err, out)
		}
		if !strings.Contains(string(out), "already published") {
			t.Fatalf("expected already published skip message, got: %s", out)
		}
		invocations, err := os.ReadFile(fx.invokedMarker)
		if err != nil {
			t.Fatalf("expected imagetools inspect invocation: %v", err)
		}
		if count := len(strings.Split(strings.TrimSpace(string(invocations)), "\n")); count != 1 {
			t.Fatalf("expected only 1 docker invocation (imagetools inspect), got %d", count)
		}

		stalePublish := exec.Command("bash", "scripts/publish-t3-runtime.sh")
		stalePublish.Dir = fx.dir
		stalePublish.Env = append(envWithoutForce, "T3_PUBLISH_SKIP_SDK_CHECK=1", "MOCK_ARTIFACT_EXISTS=1", "MOCK_ARTIFACT_RECIPE=stale0000000")
		staleOut, err := stalePublish.CombinedOutput()
		if err != nil {
			t.Fatalf("publish-t3-runtime.sh failed on stale recipe: %v (%s)", err, staleOut)
		}
		if !strings.Contains(string(staleOut), "republishing") || !strings.Contains(string(staleOut), "published ") {
			t.Fatalf("expected republish on stale remote recipe, got: %s", staleOut)
		}
	})
}

func strconvMode(m int64) string {
	switch m {
	case 0o600:
		return "0600"
	case 0o700:
		return "0700"
	default:
		return "other"
	}
}

func writeValidWebTarGz(t *testing.T, dst string) {
	t.Helper()
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) //nolint:gosec // 测试临时目录下的固定测试归档路径
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	body := []byte("<html>ok</html>")
	if err := tw.WriteHeader(&tar.Header{Name: "index.html", Mode: 0o644, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeDupEmptyWebTarGz(t *testing.T, dst string) {
	t.Helper()
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) //nolint:gosec // 测试临时目录下的固定测试归档路径
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	first := []byte("ok!!")
	if err := tw.WriteHeader(&tar.Header{Name: "index.html", Mode: 0o644, Size: int64(len(first))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(first); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "./index.html", Mode: 0o644, Size: 0}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeValidTarGz(t *testing.T, dst string) {
	t.Helper()
	writeTarGzWithMode(t, dst, 0o755, []byte("ok"))
}

func writeSymlinkTarGz(t *testing.T, dst string) {
	t.Helper()
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) //nolint:gosec // 测试临时目录下的固定测试归档路径
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	body := []byte("ok")
	for _, item := range []struct {
		name string
		mode int64
	}{
		{"pkg/t3", 0o755},
		{"pkg/client/index.html", 0o644},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: item.name, Mode: item.mode, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.WriteHeader(&tar.Header{
		Name:     "pkg/link",
		Typeflag: tar.TypeSymlink,
		Linkname: "/etc/passwd",
		Mode:     0o777,
	}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeDotSlashCliTarGz(t *testing.T, dst string) {
	t.Helper()
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) //nolint:gosec // 测试临时目录下的固定测试归档路径
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	body := []byte("ok")
	for _, item := range []struct {
		name string
		mode int64
	}{
		{"./pkg/t3", 0o755},
		{"./pkg/client/index.html", 0o644},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: item.name, Mode: item.mode, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeNonDirParentTarGz(t *testing.T, dst string) {
	t.Helper()
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) //nolint:gosec // 测试临时目录下的固定测试归档路径
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	body := []byte("ok")
	for _, item := range []struct {
		name string
		mode int64
	}{
		{"pkg/t3", 0o755},
		{"pkg/client", 0o644},
		{"pkg/client/index.html", 0o644},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: item.name, Mode: item.mode, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeUntraversableParentTarGz(t *testing.T, dst string) {
	t.Helper()
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) //nolint:gosec // 测试临时目录下的固定测试归档路径
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	if err := tw.WriteHeader(&tar.Header{Name: "pkg/client/", Typeflag: tar.TypeDir, Mode: 0o700}); err != nil {
		t.Fatal(err)
	}
	body := []byte("ok")
	for _, item := range []struct {
		name string
		mode int64
	}{
		{"pkg/t3", 0o755},
		{"pkg/client/index.html", 0o644},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: item.name, Mode: item.mode, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeMismatchedTopDirTarGz(t *testing.T, dst string) {
	t.Helper()
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) //nolint:gosec // 测试临时目录下的固定测试归档路径
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	body := []byte("ok")
	for _, item := range []struct {
		name string
		mode int64
	}{
		{"pkg-a/t3", 0o755},
		{"pkg-b/client/index.html", 0o644},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: item.name, Mode: item.mode, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeTarGzWithMode(t *testing.T, dst string, cliMode int64, body []byte) {
	t.Helper()
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) //nolint:gosec // 测试临时目录下的固定测试归档路径
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	for _, item := range []struct {
		name string
		mode int64
	}{
		{"pkg/t3", cliMode},
		{"pkg/client/index.html", 0o644},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: item.name, Mode: item.mode, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func exitCodeOf(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

func strconvQuote(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}
