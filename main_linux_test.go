package main

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSiteStatus(t *testing.T) {
	dir := t.TempDir()
	if !strings.Contains(siteStatus(dir), "is empty") {
		t.Fatal("missing empty notice")
	}
	if !strings.Contains(siteStatus(filepath.Join(dir, "missing")), "is missing") {
		t.Fatal("missing directory notice")
	}
	if err := os.WriteFile(filepath.Join(dir, ".hidden"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(siteStatus(dir), "files present") {
		t.Fatal("hidden entry counts as content")
	}
}

func TestAccountFiles(t *testing.T) {
	dir := t.TempDir()
	if err := writeAccount(dir, "me", "proxy.example.org", os.Getgid()); err != nil {
		t.Fatal(err)
	}
	read := func(name string, mode os.FileMode) string {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != mode {
			t.Fatal(name, " permissions")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	auth := strings.Fields(read("auth.caddy", 0640))
	if len(auth) != 3 || auth[0] != "basic_auth" || auth[1] != "me" || len(auth[2]) != 48 {
		t.Fatal("bad credentials")
	}
	endpoint := "me:" + auth[2] + "@proxy.example.org:443"
	if read("links.txt", 0600) != "naive+https://"+endpoint+"#me-https\nnaive+quic://"+endpoint+"#me-quic\n" {
		t.Fatal("bad import links")
	}
	if !strings.Contains(read("client.json", 0600), "https://"+endpoint) {
		t.Fatal("bad exported config")
	}
}

func TestUpdateSelection(t *testing.T) {
	// Exercise the embedded Bash dispatcher against a temporary installation.
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "domain"), []byte("example.org\n"), 0600); err != nil {
		t.Fatal(err)
	}
	script := strings.Replace(installer, "readonly config_dir=/etc/naiveproxy", "readonly config_dir=$2", 1)
	script = strings.Split(script, "if [[ ${BASH_SOURCE[0]} == ")[0] + `
begin_operation() { :; }
stage_console() { echo fetch-tui; }
reuse_service() { if (( with_console )); then stage_console; fi; echo fetch-proxy; }
verify_server() { echo verify-proxy; }
install_console() { echo install-tui; }
update_components "$1"
`
	for _, tc := range []struct{ target, want string }{
		{"tui", "fetch-tui\ninstall-tui"},
		{"proxy", "fetch-proxy\nverify-proxy"},
		{"all", "fetch-tui\nfetch-proxy\nverify-proxy\ninstall-tui"},
	} {
		cmd := exec.Command("/bin/bash", "/dev/stdin", tc.target, root)
		cmd.Stdin = strings.NewReader(strings.ReplaceAll(script, "\r\n", "\n"))
		out, err := cmd.CombinedOutput()
		if err != nil || string(out) != tc.want+"\nUpdate check complete.\n" {
			t.Errorf("%s: %v: %s", tc.target, err, out)
		}
	}
}

func TestDownloadOutput(t *testing.T) {
	scan := bufio.NewScanner(strings.NewReader("Downloading\n\r## 10%\r##### 50%\r########## 100%\nVerified"))
	scan.Split(splitUpdateLine)
	var lines []string
	for scan.Scan() {
		if line := scan.Text(); line != "" {
			lines = append(lines, line)
		}
	}
	if !slices.Equal(lines, []string{"Downloading", "## 10%", "##### 50%", "########## 100%", "Verified"}) || scan.Err() != nil {
		t.Fatalf("download output: %q, %v", lines, scan.Err())
	}
}
