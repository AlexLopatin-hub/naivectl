package main

import (
	"bufio"
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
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

func TestClientCardCopy(t *testing.T) {
	endpoint := "me:" + strings.Repeat("a", 48) + "@proxy.some-long-but-ordinary-hostname.example.org:443"
	var copied string
	card, width, err := clientCard("me", "proxy.example.org", []byte("naive+quic://"+endpoint+"#naive-quic\r\nnaive+https://"+endpoint+"#me-https\r\n"), func(data []byte) { copied = string(data) })
	if err != nil {
		t.Fatal(err)
	}
	card.SetRect(0, 0, 35, 16)
	for key, transport := range map[rune]string{'h': "https", 'Q': "quic"} {
		card.GetInputCapture()(tcell.NewEventKey(tcell.KeyRune, key, tcell.ModNone))
		if copied != "naive+"+transport+"://"+endpoint+"#me-"+transport {
			t.Fatal("incorrect clipboard payload")
		}
		if width < len(copied)+4 || !slices.Contains(strings.Split(card.GetText(false), "\n"), copied) {
			t.Fatal("link must occupy its own line and fit the preferred card width")
		}
	}
}

func TestUpdateAvailability(t *testing.T) {
	for _, tc := range []struct{ a, b, want string }{
		{"", "", ""}, {"current", "current", ""}, {"available", "current", "tui"}, {"current", "available", "proxy"},
		{"available", "available", "all"}, {"available", "check failed", "tui"}, {"ahead", "current", ""},
	} {
		checks := map[string]releaseCheck{"tui": {status: tc.a}, "proxy": {status: tc.b}}
		if got := availableTarget("all", checks); got != tc.want {
			t.Errorf("%v: %q", tc, got)
		}
		if got := availableTarget("tui", checks); (got == "tui") != (tc.a == "available") {
			t.Fatal(tc, got)
		}
	}
}

func TestMaskedPreview(t *testing.T) {
	want := "naive+https://me:********@example.org:443#me-https\nnaive+quic://me:********@example.org:443#me-quic"
	if maskedLinks("me", "example.org") != want {
		t.Fatal("unexpected preview")
	}
}

func TestOverviewResize(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	status, tls, site, journal := tview.NewBox(), tview.NewBox(), tview.NewBox(), tview.NewBox()
	grid := overviewGrid(status, tls, site, journal)
	for _, width := range []int{180, 99, 100, 80} {
		screen.SetSize(width, 24)
		grid.SetRect(0, 0, width, 24)
		grid.Draw(screen)
		x, y, w, h := status.GetRect()
		tx, ty, tw, th := tls.GetRect()
		sx, sy, sw, sh := site.GetRect()
		jx, jy, jw, jh := journal.GetRect()
		if tx != x || sx != x || tw != w || sw != w || ty != y+h || sy != ty+th {
			t.Fatalf("status stack at %d columns", width)
		}
		if width >= 100 {
			if jx != x+w || jy != y || jh != 24 || jx+jw != width {
				t.Fatalf("right journal at %d columns", width)
			}
		} else if jx != x || jy != sy+sh || jw != width {
			t.Fatalf("bottom journal at %d columns", width)
		}
	}
}
