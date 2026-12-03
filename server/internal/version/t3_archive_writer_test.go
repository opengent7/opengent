package version_test

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestT3ArchiveWriterCancellationAndAtomicSwap 覆盖 scripts/t3-version.sh 与 scripts/fetch-t3-runtime.sh 的关键不变量：
//  1. 排队等待 LOCK_EX 期间（含慢启动延迟，经显式就绪握手确认已安装信号处理器并进入等锁分支）收到 SIGTERM 时立即以 143 退出，不启动子进程也不遗留暂存目录；
//  2. 启动截止点前记录到 SIGTERM 时阻止 subprocess.Popen 并以 143 退出；
//  3. 子进程成功后、发布目录交换截止点前记录到 SIGTERM 时阻止目录交换，保留原缓存并以 143 退出；
//  4. 已有缓存目录存在时，正常再次拉取能够原子替换旧归档并清理旧目录与临时目录；
//  5. 镜像提交标签与归档文件名中的 -og-<rev> / .og-<rev> 指向不同提交时一律拒绝且保留原缓存。
func TestT3ArchiveWriterCancellationAndAtomicSwap(t *testing.T) {
	repoRoot, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	scriptsDir := filepath.Join(tmp, "scripts")
	binDir := filepath.Join(tmp, "bin")
	pyHookDir := filepath.Join(tmp, "pyhook")
	for _, d := range []string{scriptsDir, binDir, pyHookDir, filepath.Join(tmp, "runtime", ".build")} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"t3-version.sh", "fetch-t3-runtime.sh", "build-t3-runtime.sh", "build-runtime-multiarch.sh", "publish-t3-runtime.sh"} {
		raw, err := os.ReadFile(filepath.Join(repoRoot, "scripts", name))
		if err != nil {
			t.Fatal(err)
		}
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
import io, os, sys, tarfile
with open(` + strconvQuote(invokedMarker) + `, "a", encoding="utf-8") as fp:
    fp.write("1\n")
cmd = sys.argv[1] if len(sys.argv) > 1 else ""
if cmd == "buildx" and len(sys.argv) > 2 and sys.argv[2] == "inspect":
    print("Driver: docker-container")
    sys.exit(0)
if cmd == "pull" or cmd == "build" or cmd == "push":
    sys.exit(0)
if cmd == "image" and sys.argv[2] == "inspect":
    label = os.environ.get("MOCK_COMMIT_LABEL")
    if label is None:
        label = os.environ["T3_REV"] + "000000000000000000000000000000"
    print(f"sha256:deadbeef|{label}")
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

	// sitecustomize.py 提供两类确定性测试钩子（仅在监督父进程生效）：
	//  1. TEST_LOCK_WAIT_READY_FILE：模拟慢启动（250ms）并在监督进程首次进入 BlockingIOError 等锁 select.select 时写出就绪握手文件；
	//  2. TEST_TRACE_TARGET_FUNC：在进入 launch_child 或 publish_stage 首行（屏蔽信号前）精确投递真实 SIGTERM。
	siteCustomize := `import os, select, signal, sys, time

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
	if err := os.WriteFile(filepath.Join(pyHookDir, "sitecustomize.py"), []byte(siteCustomize), 0o600); err != nil {
		t.Fatal(err)
	}

	baseEnv := append([]string{}, os.Environ()...)
	baseEnv = append(baseEnv, "PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	assertNoStrayBuildFiles := func(t *testing.T) {
		t.Helper()
		entries, err := os.ReadDir(filepath.Join(tmp, "runtime", ".build"))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.Name() != ".t3-archive.lock" && e.Name() != "t3-archive" {
				t.Fatalf("unexpected stray staging file in runtime/.build: %s", e.Name())
			}
		}
	}

	// 1. 排队等锁期间（叠加 250ms 慢启动延迟）收到 SIGTERM：经就绪握手确认已安装信号处理器并进入等锁分支后再发信号，必须以 143 快速退出且不启动 docker。
	lockPath := filepath.Join(tmp, "runtime", ".build", ".t3-archive.lock")
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lockFile.Close()
		t.Fatal(err)
	}
	readyFile := filepath.Join(tmp, "waiter.ready")
	waiter := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
	waiter.Dir = tmp
	waiter.Env = append(append([]string{}, baseEnv...),
		"T3_REV=aaaaaaaaaa",
		"PYTHONPATH="+pyHookDir,
		"TEST_STARTUP_DELAY_MS=250",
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
	if _, err := os.Stat(invokedMarker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("queued waiter invoked child build before acquiring lock")
	}
	assertNoStrayBuildFiles(t)

	// 2. 启动截止点前（进入 launch_child 时尚未调用 Popen）记录到 SIGTERM：必须阻止 Popen 并以 143 退出。
	prePopen := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
	prePopen.Dir = tmp
	prePopen.Env = append(append([]string{}, baseEnv...),
		"T3_REV=bbbbbbbbbb",
		"PYTHONPATH="+pyHookDir,
		"TEST_TRACE_TARGET_FUNC=launch_child",
	)
	prePopenErr := prePopen.Run()
	if exitCodeOf(prePopenErr) != 128+int(syscall.SIGTERM) {
		t.Fatalf("before_popen exit = %v (code %d), want 143", prePopenErr, exitCodeOf(prePopenErr))
	}
	if _, err := os.Stat(invokedMarker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("before_popen still invoked Popen/docker after SIGTERM was recorded")
	}
	assertNoStrayBuildFiles(t)

	// 3. 正常发布初始基线归档 bbbbbbbbbb。
	initRun := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
	initRun.Dir = tmp
	initRun.Env = append(append([]string{}, baseEnv...), "T3_REV=bbbbbbbbbb")
	if out, err := initRun.CombinedOutput(); err != nil {
		t.Fatalf("initial fetch failed: %v (%s)", err, out)
	}
	archiveDir := filepath.Join(tmp, "runtime", ".build", "t3-archive")
	revPath := filepath.Join(archiveDir, ".t3code-rev")
	gotRev, err := os.ReadFile(revPath)
	if err != nil || strings.TrimSpace(string(gotRev)) != "bbbbbbbbbb" {
		t.Fatalf("initial archive rev = %q (%v), want bbbbbbbbbb", gotRev, err)
	}

	// 4. 发布截止点前（子进程已完成，进入 publish_stage 时尚未执行目录交换）记录到 SIGTERM：必须阻止目录交换、保留 bbbbbbbbbb 并以 143 退出。
	preSwap := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
	preSwap.Dir = tmp
	preSwap.Env = append(append([]string{}, baseEnv...),
		"T3_REV=cccccccccc",
		"PYTHONPATH="+pyHookDir,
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
	assertNoStrayBuildFiles(t)

	// 5. 已有缓存目录存在时再次正常发布 dddddddddd：原子替换旧目录、更新内容并清理旧归档与暂存目录。
	swapRun := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
	swapRun.Dir = tmp
	swapRun.Env = append(append([]string{}, baseEnv...), "T3_REV=dddddddddd")
	if out, err := swapRun.CombinedOutput(); err != nil {
		t.Fatalf("swap fetch failed: %v (%s)", err, out)
	}
	gotRevAfterSwap, err := os.ReadFile(revPath)
	if err != nil || strings.TrimSpace(string(gotRevAfterSwap)) != "dddddddddd" {
		t.Fatalf("archive rev after swap = %q (%v), want dddddddddd", gotRevAfterSwap, err)
	}
	if _, err := os.Stat(filepath.Join(archiveDir, "t3-0.1.7-og-dddddddddd-linux-x64.tar.gz")); err != nil {
		t.Fatalf("expected swapped dddddddddd x64 archive: %v", err)
	}
	if _, err := os.Stat(filepath.Join(archiveDir, "t3-0.1.7-og-bbbbbbbbbb-linux-x64.tar.gz")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old bbbbbbbbbb archive should have been swapped out and removed")
	}
	assertNoStrayBuildFiles(t)

	// 6. 镜像标签声明 bbbbbbbbbb… 但归档文件名携带 0.1.7-og-cccccccccc（或 .og-cccccccccc）时一律拒绝，原 dddddddddd 归档保持不变。
	for _, badVer := range []string{"0.1.7-og-cccccccccc", "0.1.7-rc.1.og-cccccccccc"} {
		mismatchRun := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
		mismatchRun.Dir = tmp
		mismatchRun.Env = append(append([]string{}, baseEnv...),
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
		assertNoStrayBuildFiles(t)
	}

	// 7. 精确发布标签产生的纯版本号（不含 og- 后缀）：有匹配镜像提交标签时放行，无镜像提交标签时拒绝。
	noLabelTagRun := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
	noLabelTagRun.Dir = tmp
	noLabelTagRun.Env = append(append([]string{}, baseEnv...),
		"T3_REV=eeeeeeeeee",
		"MOCK_COMMIT_LABEL=",
		"MOCK_ARCHIVE_VER=0.1.7",
	)
	if err := noLabelTagRun.Run(); err == nil {
		t.Fatal("fetch unexpectedly accepted pure release version without org.opengent.t3code.commit label")
	}
	labeledTagRun := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
	labeledTagRun.Dir = tmp
	labeledTagRun.Env = append(append([]string{}, baseEnv...),
		"T3_REV=eeeeeeeeee",
		"MOCK_COMMIT_LABEL=eeeeeeeeee000000000000000000000000000000",
		"MOCK_ARCHIVE_VER=0.1.7",
	)
	if out, err := labeledTagRun.CombinedOutput(); err != nil {
		t.Fatalf("labeled release tag fetch failed: %v (%s)", err, out)
	}
	gotRevAfterTag, err := os.ReadFile(revPath)
	if err != nil || strings.TrimSpace(string(gotRevAfterTag)) != "eeeeeeeeee" {
		t.Fatalf("archive rev after labeled tag fetch = %q (%v), want eeeeeeeeee", gotRevAfterTag, err)
	}
	assertNoStrayBuildFiles(t)

	// 8. fetch 与 build-runtime-multiarch.sh 共用末尾 -og-<rev> / .og-<rev> 精确解析规则：
	//   - 伪造包含 buildlog-bbbbbbbbbb 的 0.1.7-og-cccccccccc+buildlog-bbbbbbbbbb（以及 +buildlog.og-bbbbbbbbbb）在无子模块提交且无归档元数据时仍被拒绝；
	//   - 合法预发布段版本 0.1.7-og-preview.og-bbbbbbbbbb 在 fetch、带元数据多架构构建以及无子模块/无元数据多架构构建中全部通过。
	if err := os.WriteFile(filepath.Join(tmp, "runtime", "Dockerfile"), []byte("FROM scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		archDir := filepath.Join(tmp, "runtime", ".build", "linux-"+arch)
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
	for _, bogusVer := range []string{
		"0.1.7-og-cccccccccc+buildlog-bbbbbbbbbb",
		"0.1.7-og-cccccccccc+buildlog.og-bbbbbbbbbb",
	} {
		bogusFetch := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
		bogusFetch.Dir = tmp
		bogusFetch.Env = append(append([]string{}, baseEnv...),
			"T3_REV=bbbbbbbbbb",
			"MOCK_COMMIT_LABEL=bbbbbbbbbb000000000000000000000000000000",
			"MOCK_ARCHIVE_VER="+bogusVer,
		)
		if err := bogusFetch.Run(); err == nil {
			t.Fatalf("fetch unexpectedly accepted bogus archive version %s", bogusVer)
		}

		// 直接在无子模块提交且无 .t3code-rev / .t3code-version 元数据的目录中植入该伪造归档，直接跑 build-runtime-multiarch.sh。
		if err := os.RemoveAll(archiveDir); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(archiveDir, 0o750); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"x64", "arm64"} {
			writeValidTarGz(t, filepath.Join(archiveDir, "t3-"+bogusVer+"-linux-"+key+".tar.gz"))
		}
		bogusMulti := exec.Command("bash", "scripts/build-runtime-multiarch.sh", "--image", "registry.example.com/opengent/runtime:test", "--dry-run")
		bogusMulti.Dir = tmp
		bogusMulti.Env = append(append([]string{}, baseEnv...), "T3_REV=bbbbbbbbbb")
		if out, err := bogusMulti.CombinedOutput(); err == nil {
			t.Fatalf("build-runtime-multiarch.sh unexpectedly accepted %s without metadata: %s", bogusVer, out)
		}
	}

	previewVer := "0.1.7-og-preview.og-bbbbbbbbbb"
	previewFetch := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
	previewFetch.Dir = tmp
	previewFetch.Env = append(append([]string{}, baseEnv...),
		"T3_REV=bbbbbbbbbb",
		"MOCK_COMMIT_LABEL=bbbbbbbbbb000000000000000000000000000000",
		"MOCK_ARCHIVE_VER="+previewVer,
	)
	if out, err := previewFetch.CombinedOutput(); err != nil {
		t.Fatalf("fetch rejected valid pre-release version %s: %v (%s)", previewVer, err, out)
	}
	previewMultiWithMeta := exec.Command("bash", "scripts/build-runtime-multiarch.sh", "--image", "registry.example.com/opengent/runtime:test", "--dry-run")
	previewMultiWithMeta.Dir = tmp
	previewMultiWithMeta.Env = append(append([]string{}, baseEnv...), "T3_REV=bbbbbbbbbb")
	if out, err := previewMultiWithMeta.CombinedOutput(); err != nil {
		t.Fatalf("build-runtime-multiarch.sh rejected valid pre-release version %s with metadata: %v (%s)", previewVer, err, out)
	}
	if err := os.Remove(filepath.Join(archiveDir, ".t3code-rev")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(archiveDir, ".t3code-version")); err != nil {
		t.Fatal(err)
	}
	previewMultiNoMeta := exec.Command("bash", "scripts/build-runtime-multiarch.sh", "--image", "registry.example.com/opengent/runtime:test", "--dry-run")
	previewMultiNoMeta.Dir = tmp
	previewMultiNoMeta.Env = append(append([]string{}, baseEnv...), "T3_REV=bbbbbbbbbb")
	if out, err := previewMultiNoMeta.CombinedOutput(); err != nil {
		t.Fatalf("build-runtime-multiarch.sh rejected valid pre-release version %s without metadata: %v (%s)", previewVer, err, out)
	}

	// 场景 7：本地检出了 t3code 提交但未拉取发布标签 v1.2.3 时，已校验的发布版归档（1.2.3 + 匹配 .t3code-rev/.t3code-version）仍能直接通过构建检查。
	t3RepoDir := filepath.Join(tmp, "t3code")
	if err := os.MkdirAll(filepath.Join(t3RepoDir, "apps", "server"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(t3RepoDir, "apps", "server", "package.json"), []byte("{\n  \"name\": \"server\",\n  \"version\": \"1.2.3\"\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = t3RepoDir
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

	releaseFetch := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
	releaseFetch.Dir = tmp
	releaseFetch.Env = append(append([]string{}, baseEnv...),
		"T3_REV="+shortRev,
		"MOCK_COMMIT_LABEL="+fullSHA,
		"MOCK_ARCHIVE_VER=1.2.3",
	)
	if out, err := releaseFetch.CombinedOutput(); err != nil {
		t.Fatalf("fetch release archive failed: %v (%s)", err, out)
	}
	untaggedConsumerMulti := exec.Command("bash", "scripts/build-runtime-multiarch.sh", "--image", "registry.example.com/opengent/runtime:test", "--dry-run")
	untaggedConsumerMulti.Dir = tmp
	untaggedConsumerMulti.Env = append(append([]string{}, baseEnv...), "T3_REV="+shortRev)
	if out, err := untaggedConsumerMulti.CombinedOutput(); err != nil {
		t.Fatalf("build-runtime-multiarch.sh failed on verified release archive without local git tag: %v (%s)", err, out)
	}

	// 11) publish-t3-runtime.sh 发布前必须校验全部三份暂存归档的内容完整性：
	//     即使修订元数据与其余两份归档完好，只要 linux-x64 为 0 字节（或损坏），必须在调用 docker build / push 之前失败退出。
	pubVer := "1.2.3-og-" + shortRev
	publishDir := filepath.Join(tmp, "runtime", ".build", "t3-archive")
	if err := os.RemoveAll(publishDir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(publishDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(publishDir, ".t3code-rev"), []byte(shortRev+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(publishDir, ".t3code-version"), []byte(pubVer+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(publishDir, "t3-"+pubVer+"-linux-x64.tar.gz"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	writeValidTarGz(t, filepath.Join(publishDir, "t3-"+pubVer+"-linux-arm64.tar.gz"))
	writeValidWebTarGz(t, filepath.Join(publishDir, "t3-web-opengent-"+pubVer+".tar.gz"))
	_ = os.Remove(invokedMarker)

	badPublish := exec.Command("bash", "scripts/publish-t3-runtime.sh")
	badPublish.Dir = tmp
	badPublish.Env = append([]string{}, baseEnv...)
	if out, err := badPublish.CombinedOutput(); err == nil {
		t.Fatalf("publish-t3-runtime.sh unexpectedly succeeded with zero-byte linux-x64 archive: %s", out)
	} else if !strings.Contains(string(out), "empty cli archive") || !strings.Contains(string(out), "linux-x64") {
		t.Fatalf("publish-t3-runtime.sh failed with unexpected reason: %s", out)
	}
	if _, err := os.Stat(invokedMarker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("publish-t3-runtime.sh invoked docker despite zero-byte linux-x64 archive")
	}

	// 补齐合法 linux-x64 归档后，分别验证：
	//   - 非可执行 0600 CLI 与仅 root 可执行的 0700 CLI（UID 10001 无法执行）；
	//   - 截断 8 字节 gzip 尾；
	//   - Web 归档中重复的 index.html（先 4 字节后 0 字节覆盖）；
	//   - fetch-t3-runtime.sh 对上述全部坏归档一律拒绝。
	x64Path := filepath.Join(publishDir, "t3-"+pubVer+"-linux-x64.tar.gz")
	webPath := filepath.Join(publishDir, "t3-web-opengent-"+pubVer+".tar.gz")
	for _, badMode := range []int64{0o600, 0o700} {
		writeTarGzWithMode(t, x64Path, badMode, []byte("ok"))
		badModePublish := exec.Command("bash", "scripts/publish-t3-runtime.sh")
		badModePublish.Dir = tmp
		badModePublish.Env = append([]string{}, baseEnv...)
		if out, err := badModePublish.CombinedOutput(); err == nil {
			t.Fatalf("publish-t3-runtime.sh unexpectedly accepted CLI mode %#o: %s", badMode, out)
		}
		if _, err := os.Stat(invokedMarker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("publish-t3-runtime.sh invoked docker despite CLI mode %#o", badMode)
		}
	}

	writeValidTarGz(t, x64Path)
	writeDupEmptyWebTarGz(t, webPath)
	dupWebPublish := exec.Command("bash", "scripts/publish-t3-runtime.sh")
	dupWebPublish.Dir = tmp
	dupWebPublish.Env = append([]string{}, baseEnv...)
	if out, err := dupWebPublish.CombinedOutput(); err == nil {
		t.Fatalf("publish-t3-runtime.sh unexpectedly accepted duplicate web index.html ending in 0 bytes: %s", out)
	}
	if _, err := os.Stat(invokedMarker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("publish-t3-runtime.sh invoked docker despite duplicate web index.html")
	}
	writeValidWebTarGz(t, webPath)

	rawValid, err := os.ReadFile(x64Path) //nolint:gosec // 测试临时目录下的固定测试归档路径
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(x64Path, rawValid[:len(rawValid)-8], 0o600); err != nil {
		t.Fatal(err)
	}
	truncPublish := exec.Command("bash", "scripts/publish-t3-runtime.sh")
	truncPublish.Dir = tmp
	truncPublish.Env = append([]string{}, baseEnv...)
	if out, err := truncPublish.CombinedOutput(); err == nil {
		t.Fatalf("publish-t3-runtime.sh unexpectedly accepted truncated gzip trailer: %s", out)
	}
	if _, err := os.Stat(invokedMarker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("publish-t3-runtime.sh invoked docker despite truncated gzip trailer")
	}

	// fetch-t3-runtime.sh 同样必须拒绝全 0 字节成员、非可执行/0700 CLI、重复覆盖的 web index.html、以及截断的 gzip 尾。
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
		badFetch := exec.Command("bash", "scripts/fetch-t3-runtime.sh")
		badFetch.Dir = tmp
		badFetch.Env = append(append([]string{}, baseEnv...), "T3_REV=deadbeef11", tc.env)
		if out, err := badFetch.CombinedOutput(); err == nil {
			t.Fatalf("fetch-t3-runtime.sh unexpectedly accepted %s: %s", tc.name, out)
		}
	}

	_ = os.Remove(invokedMarker)
	writeValidTarGz(t, x64Path)
	// 验证符号链接、./ 前缀、非目录/不可遍历父路径与不一致顶层目录均被拒绝（publish 与 build-runtime-multiarch --dry-run 均覆盖）。
	for _, tc := range []struct {
		name  string
		write func(string)
	}{
		{"symlink-member", func(dst string) { writeSymlinkTarGz(t, dst) }},
		{"dot-slash-cli", func(dst string) { writeDotSlashCliTarGz(t, dst) }},
		{"non-dir-parent", func(dst string) { writeNonDirParentTarGz(t, dst) }},
		{"untraversable-parent", func(dst string) { writeUntraversableParentTarGz(t, dst) }},
		{"mismatched-top-dir", func(dst string) { writeMismatchedTopDirTarGz(t, dst) }},
	} {
		tc.write(x64Path)
		badPublish := exec.Command("bash", "scripts/publish-t3-runtime.sh")
		badPublish.Dir = tmp
		badPublish.Env = append([]string{}, baseEnv...)
		if out, err := badPublish.CombinedOutput(); err == nil {
			t.Fatalf("publish-t3-runtime.sh unexpectedly accepted %s: %s", tc.name, out)
		}
		if _, err := os.Stat(invokedMarker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("publish-t3-runtime.sh invoked docker despite %s", tc.name)
		}
		badMulti := exec.Command("bash", "scripts/build-runtime-multiarch.sh", "--image", "registry.example.com/opengent/runtime:test", "--dry-run")
		badMulti.Dir = tmp
		badMulti.Env = append(append([]string{}, baseEnv...), "T3_REV="+shortRev)
		if out, err := badMulti.CombinedOutput(); err == nil {
			t.Fatalf("build-runtime-multiarch.sh --dry-run unexpectedly accepted %s: %s", tc.name, out)
		}
	}

	writeValidTarGz(t, x64Path)
	goodPublish := exec.Command("bash", "scripts/publish-t3-runtime.sh")
	goodPublish.Dir = tmp
	goodPublish.Env = append([]string{}, baseEnv...)
	if out, err := goodPublish.CombinedOutput(); err != nil {
		t.Fatalf("publish-t3-runtime.sh failed on valid archives: %v (%s)", err, out)
	}
	if _, err := os.Stat(invokedMarker); err != nil {
		t.Fatalf("expected publish-t3-runtime.sh to invoke docker for valid archives: %v", err)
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
