package service

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

//nolint:gosec // Synthetic token and executable mocks confined to t.TempDir verify the generated shell command.
func TestInstallCommandKeepsTokenOutOfArguments(t *testing.T) {
	dir := t.TempDir()
	// The fake installer verifies both the file permissions and contents; argv is saved separately.
	script := `#!/bin/sh
printf '%s\n' "$@" > "$INSTALL_TEST_DIR/args"
while [ "$#" -gt 0 ]; do
 if [ "$1" = --token-file ]; then
  if [ "$(uname -s)" = Darwin ]; then mode=$(stat -f %Lp "$2"); else mode=$(stat -c %a "$2"); fi
  test "$mode" = 600 || exit 9
  cat "$2" > "$INSTALL_TEST_DIR/token"
  printf '%s' "$2" > "$INSTALL_TEST_DIR/path"
 fi
 shift
done
`
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "curl"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Run as a non-root user so the command goes through sudo; as root it runs bash directly.
	if err := os.WriteFile(filepath.Join(dir, "id"), []byte("#!/bin/sh\necho 1000\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	token := "ogn_test'$(exit 8)"
	svc := &TargetService{install: InstallInfo{PublicURL: "https://platform.example", ServerName: "safe'$(exit 7)"}}
	command := svc.installCommand("docker", token)
	cmd := exec.Command("bash", "-c", command) //nolint:gosec // The generated shell command is the subject of this test.
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "INSTALL_TEST_DIR="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("command failed: %v %s", err, out)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	got, _ := os.ReadFile(filepath.Join(dir, "token"))
	path, _ := os.ReadFile(filepath.Join(dir, "path"))
	if strings.Contains(string(args), token) || string(got) != token {
		t.Fatal("registration token leaked into arguments or was corrupted")
	}
	if _, err := os.Stat(string(path)); !os.IsNotExist(err) {
		t.Fatal("token file was not removed")
	}
	// As root the command must not need sudo (minimal hosts often have none).
	_ = os.Remove(filepath.Join(dir, "args"))
	if err := os.WriteFile(filepath.Join(dir, "id"), []byte("#!/bin/sh\necho 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command("bash", "-c", command) //nolint:gosec // The generated shell command is the subject of this test.
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "INSTALL_TEST_DIR="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("command as root failed: %v %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "args")); !os.IsNotExist(err) {
		t.Fatal("root must run the installer without sudo")
	}
	if !strings.Contains(command, "--proto '=https'") {
		t.Fatal("production download must require HTTPS")
	}
	svc.install.PublicURL = "http://127.0.0.1:8080"
	svc.install.Development = true
	if !strings.Contains(svc.installCommand("docker", token), " --development") {
		t.Fatal("loopback development install missing opt-in")
	}
	svc.install.PublicURL = "http://remote.example"
	if strings.Contains(svc.installCommand("docker", token), " --development") {
		t.Fatal("remote HTTP must not be allowed")
	}
}

//nolint:gosec // Synthetic token and executable mock confined to t.TempDir verify the generated shell command.
func TestKubernetesInstallCommandRunsHelmWithTokenFile(t *testing.T) {
	// The fake helm saves argv and the contents of the --set-file source.
	script := `#!/bin/sh
printf '%s\n' "$@" > "$INSTALL_TEST_DIR/args"
for a in "$@"; do
 case "$a" in registration.token=*) f="${a#registration.token=}"; cat "$f" > "$INSTALL_TEST_DIR/token";; esac
done
`
	// The fake curl records its arguments and writes a chart to the -o target.
	curl := `#!/bin/sh
printf '%s\n' "$@" > "$INSTALL_TEST_DIR/curl-args"
while [ "$#" -gt 0 ]; do if [ "$1" = -o ]; then printf chart > "$2"; fi; shift; done
`
	token := "ogn_test'$(exit 8)"
	base := InstallInfo{
		PublicURL: "https://platform.example/", EnrollAddr: "platform.example:8443", HubAddr: "platform.example:8444",
		ServerName: "platform.example", CAFingerprint: "ab12", OperatorChartVersion: "0.2.0",
	}
	mirror := base
	mirror.OperatorChart = "oci://registry.example/charts/opengent-operator"
	cases := []struct {
		name    string
		install InstallInfo
		chart   string
	}{
		// 默认：Gateway 随镜像提供的同版本 Chart，不需要 --version。
		{"gateway chart", base, "/opengent-operator.tgz\n--namespace"},
		// 覆盖为其他 Chart 地址时固定为控制面的版本。
		{"configured chart", mirror, "opengent-operator\noci://registry.example/charts/opengent-operator\n--version\n0.2.0\n--namespace"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "helm"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "curl"), []byte(curl), 0o700); err != nil {
				t.Fatal(err)
			}
			svc := &TargetService{install: c.install}
			cmd := exec.Command("bash", "-c", svc.installCommand("kubernetes", token)) //nolint:gosec // The generated shell command is the subject of this test.
			cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "INSTALL_TEST_DIR="+dir)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("command failed: %v %s", err, out)
			}
			args, _ := os.ReadFile(filepath.Join(dir, "args"))
			got, _ := os.ReadFile(filepath.Join(dir, "token"))
			if strings.Contains(string(args), token) || string(got) != token {
				t.Fatal("registration token leaked into arguments or was corrupted")
			}
			fetched, _ := os.ReadFile(filepath.Join(dir, "curl-args"))
			if (c.install.OperatorChart == "") != strings.Contains(string(fetched), "https://platform.example/install/opengent-operator.tgz") ||
				(c.install.OperatorChart == "" && !strings.Contains(string(fetched), "--proto\n=https\n")) {
				t.Errorf("chart download: %q", fetched)
			}
			for _, want := range []string{
				c.chart, "opengent-system", "platform.enrollAddr=platform.example:8443", "platform.hubAddr=platform.example:8444",
				"platform.caFingerprint=ab12",
			} {
				if !strings.Contains(string(args), want) {
					t.Errorf("helm arguments missing %q:\n%s", want, args)
				}
			}
		})
	}
}
