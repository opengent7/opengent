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
