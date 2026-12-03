package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

var version = "dev"

//go:embed install.sh
var installer string

const installedConsole = "/usr/local/bin/naivectl"

func runInstaller(action, target string, report func(string)) error {
	cmd := exec.Command("/bin/bash", "/dev/stdin", action, target)
	cmd.Stdin = strings.NewReader(strings.ReplaceAll(installer, "\r\n", "\n"))
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = cmd.Stdout
	if err = cmd.Start(); err != nil {
		return err
	}
	scanner := bufio.NewScanner(pipe)
	scanner.Split(splitUpdateLine)
	for scanner.Scan() {
		if line := strings.TrimSpace(scanner.Text()); line != "" {
			report(line)
		}
	}
	if err = scanner.Err(); err != nil {
		pipe.Close()
		cmd.Wait()
		return err
	}
	return cmd.Wait()
}

// curl redraws its progress bar with carriage returns even when output is piped.
func splitUpdateLine(data []byte, eof bool) (int, []byte, error) {
	if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
		return i + 1, data[:i], nil
	}
	if eof && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func clientCard(name, domain string, data []byte, copyLink func([]byte)) (*tview.TextView, int, error) {
	links := make(map[string]string, 2)
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		line = strings.TrimSuffix(line, "\r")
		for _, transport := range []string{"https", "quic"} {
			if strings.HasPrefix(line, "naive+"+transport+"://") {
				if strings.ContainsAny(line, " \t\r") || links[transport] != "" {
					return nil, 0, errors.New("Invalid saved client links.")
				}
				endpoint, _, _ := strings.Cut(line, "#")
				links[transport] = endpoint + "#" + name + "-" + transport
			}
		}
	}
	if links["https"] == "" || links["quic"] == "" {
		return nil, 0, errors.New("Missing HTTPS or QUIC link in links.txt.")
	}
	card := tview.NewTextView()
	card.SetBorder(true).SetTitle(" "+name+" · Esc to close ").SetBorderPadding(0, 0, 1, 1)
	body := "H  Copy HTTPS link     Q  Copy QUIC link\n\n" + links["https"] + "\n" + links["quic"] + "\n\n" + clientDetails(name, domain)
	card.SetText(body)
	card.SetInputCapture(func(k *tcell.EventKey) *tcell.EventKey {
		var transport string
		switch k.Rune() {
		case 'h', 'H':
			transport = "https"
		case 'q', 'Q':
			transport = "quic"
		default:
			return k
		}
		copyLink([]byte(links[transport]))
		card.SetText(body + "\n\n" + strings.ToUpper(transport) + " link sent to terminal clipboard.")
		card.ScrollToBeginning()
		return nil
	})
	// Both links are ASCII; add two border cells and two padding cells.
	return card, max(120, len(links["https"])+4, len(links["quic"])+4), nil
}

func clientDetails(name, domain string) string {
	dir := filepath.Join(config, "clients", name)
	changed := "Unavailable"
	if info, e := os.Stat(filepath.Join(dir, "auth.caddy")); e == nil {
		changed = info.ModTime().UTC().Format("2006-01-02 15:04 UTC")
	}
	return fmt.Sprintf("Account        %s\nEndpoint       %s:443\nTransports     HTTPS (HTTP/2), QUIC (HTTP/3)\nCredentials    Updated %s\nClient config  %s\nSaved links    %s", name, domain, changed, filepath.Join(dir, "client.json"), filepath.Join(dir, "links.txt"))
}

func siteStatus(path string) string {
	dir, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "Website directory is missing. Place your site in " + path + "."
	}
	if err != nil {
		return "Cannot inspect website directory: " + err.Error()
	}
	defer dir.Close()
	_, err = dir.Readdirnames(1)
	if errors.Is(err, io.EOF) {
		return "Website directory is empty. Place your index.html in " + path + "."
	}
	if err != nil {
		return "Cannot inspect website directory: " + err.Error()
	}
	return "Website files present in " + path
}

func output(name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, name, args...).Output()
	if len(data) == 0 && err != nil {
		return "Unavailable"
	}
	return strings.TrimSpace(string(data))
}

func overview(domain string) (string, string, string) {
	cert := "Unavailable"
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 2 * time.Second}, "tcp", "127.0.0.1:443", &tls.Config{ServerName: domain, MinVersion: tls.VersionTLS12})
	if err == nil {
		cert = conn.ConnectionState().PeerCertificates[0].NotAfter.UTC().Format("2006-01-02 15:04 UTC")
		conn.Close()
	}
	listener := func(flag string) string {
		s := output("ss", flag, "sport = :443")
		if s == "Unavailable" {
			return s
		}
		if s == "" {
			return "Closed"
		}
		return "Listening"
	}
	site := siteStatus("/var/www/html")
	tone := "gold"
	if strings.HasPrefix(site, "Website files present") {
		tone = "lightgreen"
	}
	names, err := clientNames(config)
	count := "Unavailable"
	if err == nil {
		count = fmt.Sprint(len(names))
	}
	serviceInfo := fmt.Sprintf("Domain        %s\nService       %s\nActive since  %s\nClients       %s", domain, output("systemctl", "is-active", service), output("systemctl", "show", service, "-p", "ActiveEnterTimestamp", "--value"), count)
	networkInfo := fmt.Sprintf("TCP 443         %s\nUDP 443         %s\nTCP congestion  %s\nTLS expires     %s", listener("-Hltn"), listener("-Hlun"), output("sysctl", "-n", "net.ipv4.tcp_congestion_control"), cert)
	return serviceInfo, networkInfo, "[" + tone + "]" + tview.Escape(site) + "[-]"

}

func maskedLinks(name, domain string) string {
	return fmt.Sprintf("naive+https://%s:********@%s:443#%s-https\nnaive+quic://%s:********@%s:443#%s-quic", name, domain, name, name, domain, name)
}

func installedVersions() (string, string) {
	tui := strings.TrimPrefix(output(installedConsole, "--version"), "naivectl ")
	if tui == "Unavailable" {
		tui = version
	}
	marker, err := os.ReadFile(config + "/server-release")
	if err == nil {
		return tui, strings.TrimSpace(string(marker))
	}
	return tui, "Caddy " + output("/usr/local/bin/naiveproxy-caddy", "version") + " (release unrecorded)"
}

type releaseCheck struct{ status, latest string }

func availableTarget(target string, checks map[string]releaseCheck) string {
	if target != "all" {
		if checks[target].status == "available" {
			return target
		}
		return ""
	}
	a, b := availableTarget("tui", checks), availableTarget("proxy", checks)
	if a != "" && b != "" {
		return "all"
	}
	return a + b
}

func (r releaseCheck) summary(component string) string {
	switch r.status {
	case "current":
		return fmt.Sprintf("%s: the latest version (%s) is installed.", component, r.latest)
	case "ahead":
		return fmt.Sprintf("%s: the installed version is newer than the latest stable release (%s).", component, r.latest)
	case "available":
		return fmt.Sprintf("%s: a new version is available (%s).", component, r.latest)
	default:
		return component + ": could not check for updates."
	}
}

func overviewGrid(status, network, site, events tview.Primitive) *tview.Grid {
	grid := tview.NewGrid().SetRows(6, 7, 4, -1).SetColumns(-2, -3)
	for row, pane := range []tview.Primitive{status, network, site} {
		grid.AddItem(pane, row, 0, 1, 2, 0, 0, false)
		grid.AddItem(pane, row, 0, 1, 1, 0, 100, false)
	}
	grid.AddItem(events, 3, 0, 1, 2, 0, 0, true)
	grid.AddItem(events, 0, 1, 4, 1, 0, 100, true)
	return grid
}

func run() error {
	data, err := os.ReadFile(config + "/domain")
	if err != nil {
		return err
	}
	domain := strings.TrimSpace(string(data))
	tview.Styles.PrimitiveBackgroundColor = tcell.ColorBlack
	tview.Styles.ContrastBackgroundColor = tcell.ColorDarkSlateGray
	tview.Styles.BorderColor = tcell.ColorDarkCyan
	tview.Styles.TitleColor = tcell.ColorAqua
	tview.Styles.PrimaryTextColor = tcell.ColorWhite
	tview.Styles.SecondaryTextColor = tcell.ColorSilver
	app := tview.NewApplication()
	restart := false
	pages := tview.NewPages()
	body := tview.NewPages()
	header := tview.NewTextView().SetDynamicColors(true)
	footer := tview.NewTextView().SetWrap(true).SetTextColor(tcell.ColorSilver)
	panel := func(title string) *tview.TextView {
		v := tview.NewTextView()
		v.SetBorder(true).SetTitle(" "+title+" ").SetTitleAlign(tview.AlignLeft).SetBorderPadding(0, 0, 1, 1)
		return v
	}
	status, logs := panel("Server health"), panel("Service journal · Live")
	network, site, events := panel("Network and TLS"), panel("Website"), panel("Recent events · Live")
	site.SetDynamicColors(true)
	dashboard := overviewGrid(status, network, site, events)
	clients := tview.NewList().ShowSecondaryText(false)
	clients.SetBorder(true).SetTitle(" Clients ")
	updates := tview.NewList().ShowSecondaryText(false)
	updates.SetBorder(true).SetTitle(" Updates ")
	versions := panel("Installed versions")
	updatePage := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(versions, 4, 0, false).AddItem(updates, 0, 1, true)
	for _, list := range []*tview.List{clients, updates} {
		list.SetSelectedBackgroundColor(tcell.ColorTeal).SetSelectedTextColor(tcell.ColorWhite)
		list.SetTitleAlign(tview.AlignLeft).SetBorderPadding(0, 0, 1, 1)
	}
	details := panel("Account details")
	preview := panel("Connection links")
	showSelected := func(name string) {
		masked := maskedLinks(name, domain)
		details.SetText(clientDetails(name, domain) + "\n\n" + masked)
		preview.SetText(masked)
	}
	clients.SetChangedFunc(func(_ int, name, _ string, _ rune) { showSelected(name) })
	// The grid places details beside the list only when both columns fit.
	accounts := tview.NewGrid().SetColumns(31, 0).SetRows(0, 4)
	accounts.AddItem(clients, 0, 0, 1, 2, 0, 0, true)
	accounts.AddItem(clients, 0, 0, 2, 1, 0, 110, true)
	accounts.AddItem(details, 0, 1, 2, 1, 0, 110, false)
	accounts.AddItem(preview, 1, 0, 1, 2, 0, 0, false).AddItem(preview, 0, 0, 0, 0, 0, 110, false)
	body.AddPage("4", updatePage, true, false)
	body.AddPage("1", dashboard, true, true).AddPage("2", accounts, true, false).AddPage("3", logs, true, false)
	frame := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(header, 1, 0, false).AddItem(body, 0, 1, true).AddItem(footer, 2, 0, false)
	pages.AddPage("main", frame, true, true)
	tab := "1"
	var terminal tcell.Screen
	var dialogGrid *tview.Grid
	var dialogWidth int
	openDialog := func(content tview.Primitive, width int) {
		dialogWidth = width
		dialogGrid = tview.NewGrid().AddItem(content, 1, 1, 1, 1, 0, 0, true)
		pages.AddPage("dialog", dialogGrid, true, true)
		app.SetFocus(content)
	}
	app.SetBeforeDrawFunc(func(screen tcell.Screen) bool {
		terminal = screen
		w, h := screen.Size()

		if dialogGrid != nil {
			dw, dh := min(w, dialogWidth), min(h, 26)
			if dialogWidth == 0 {
				dw = min(w, max(72, w*4/5))
				dh = min(h, max(18, h*3/4))
			}
			dialogGrid.SetColumns((w-dw)/2, dw, w-dw-(w-dw)/2).SetRows((h-dh)/2, dh, h-dh-(h-dh)/2)
		}

		tabs := []string{"1 Overview", "2 Clients", "3 Logs", "4 Updates"}
		for i, label := range tabs {
			if label[:1] == tab {
				tabs[i] = "[black:teal:b] " + label + " [-:-:-]"
			}
		}
		brand := "[aqua::b] naivectl[-:-:-] [gray]" + tview.Escape(version) + "[-]"
		heading := brand + "   " + strings.Join(tabs, "  ")
		if w < 64 {
			heading = brand + "   ‹ " + tabs[int(tab[0]-'1')] + " ›"
		}

		header.SetText(heading)
		return false
	})
	ctx, stopMonitoring := context.WithCancel(context.Background())
	defer stopMonitoring()
	var journal journalBuffer
	paused := false
	flushJournal := func() {
		if text := journal.drain(paused); text != "" {
			fmt.Fprint(logs, text)
			fmt.Fprint(events, text)
			logs.ScrollToEnd()
			events.ScrollToEnd()
		}
	}
	requestStatus := make(chan struct{}, 1)
	var cancelTest context.CancelFunc
	refresh := func() {
		footer.SetText(" ←/→ Pages   r Refresh   q Quit")
		body.SwitchToPage(tab)
		switch tab {
		case "1":
			select {
			case requestStatus <- struct{}{}:
			default:
			}
			footer.SetText(" ←/→ Pages   S Speedtest   Space Pause/resume logs   R Refresh   Q Quit")
			app.SetFocus(events)
		case "2":
			index := clients.GetCurrentItem()
			clients.Clear()
			details.SetText("")
			preview.SetText("")
			names, e := clientNames(config)
			for _, n := range names {
				clients.AddItem(n, "", 0, nil)
			}
			if len(names) > 0 {
				clients.SetCurrentItem(min(max(0, index), len(names)-1))
				n, _ := clients.GetItemText(clients.GetCurrentItem())
				showSelected(n)
			}
			clients.SetTitle(fmt.Sprintf(" Clients · %d ", len(names)))
			footer.SetText(" ↑↓ Select   Enter Details   H/Q Copy   a Add   p Rotate   d Revoke   ←/→ Pages")
			if e != nil {
				footer.SetText(e.Error())
			}
			app.SetFocus(clients)
		case "4":
			tui, proxy := installedVersions()
			versions.SetText("TUI         " + tui + "\nNaiveProxy  " + proxy)
			footer.SetText(" ↑↓ Select   Enter Check   ←/→ Pages   q Quit")
			app.SetFocus(updates)
		case "3":
			flushJournal()
			footer.SetText(" ←/→ Pages   Space Pause/resume logs   ↑↓ Scroll   Q Quit")
			app.SetFocus(logs)
		}
	}
	dismiss := func() { dialogGrid = nil; pages.RemovePage("dialog"); refresh() }
	message := func(s string) {
		m := tview.NewModal().SetText(s).AddButtons([]string{"Close"}).SetDoneFunc(func(int, string) { dismiss() })
		pages.AddPage("dialog", m, true, true)
		app.SetFocus(m)
	}
	change := func(action, name string) {
		dismiss()
		if err := changeClient(action, name); err != nil {
			message(err.Error())
			return
		}
		refresh()
	}
	confirm := func(action, name string) {
		m := tview.NewModal().SetText(action + " client " + name + "? Applying the change briefly restarts the proxy.").AddButtons([]string{"Cancel", action})
		m.SetDoneFunc(func(i int, _ string) {
			if i == 1 {
				change(action, name)
			} else {
				dismiss()
			}
		})
		pages.AddPage("dialog", m, true, true)
		app.SetFocus(m)
	}
	busy := false
	for _, item := range []struct{ label, target string }{
		{"Check updates for TUI", "tui"}, {"Check updates for NaiveProxy", "proxy"}, {"Check updates for both", "all"},
	} {
		updates.AddItem(item.label, "", 0, func() {
			busy = true
			logView := tview.NewTextView().SetWrap(true)
			hint := tview.NewTextView().SetTextColor(tcell.ColorAqua).SetText(" Checking releases…")
			box := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(logView, 0, 1, true).AddItem(hint, 2, 0, false)
			box.SetBorder(true).SetTitle(" Checking releases ").SetBorderPadding(1, 0, 1, 1)
			openDialog(box, 0)
			app.SetFocus(logView)
			var history strings.Builder
			appendLine := func(line string) { fmt.Fprintln(&history, line); logView.SetText(history.String()).ScrollToEnd() }
			startUpdate := func(target string) {
				busy = true
				logView.SetInputCapture(nil)
				box.SetTitle(" Installing update ")
				hint.SetText(" Working…")
				appendLine("Starting update.")
				before, _ := os.Stat(installedConsole)
				go func() {
					err := runInstaller("--update", target, func(line string) {
						app.QueueUpdateDraw(func() {
							// Keep the latest progress frame in place, and the full stage history.
							if strings.HasPrefix(line, "#") || strings.HasSuffix(line, "%") {
								hint.SetText(line)
							} else {
								appendLine(line)
								hint.SetText(" Working…")
							}
						})
					})
					app.QueueUpdateDraw(func() {
						busy = false
						hint.SetText(" Esc Close   ↑↓ Scroll")
						after, _ := os.Stat(installedConsole)
						if err != nil {
							box.SetTitle(" Update failed ").SetTitleColor(tcell.ColorSalmon)
							fmt.Fprintln(&history, err)
						} else {
							box.SetTitle(" Update complete ").SetTitleColor(tcell.ColorLightGreen)
							if target != "proxy" && after != nil && (before == nil || !os.SameFile(before, after)) {
								hint.SetText(" Restart naivectl now?   R Restart now   Esc Later")
								logView.SetInputCapture(func(k *tcell.EventKey) *tcell.EventKey {
									if k.Rune() == 'r' || k.Rune() == 'R' {
										restart = true
										app.Stop()
										return nil
									}
									return k
								})
							}
						}
						logView.SetText(history.String()).ScrollToEnd()
						app.SetFocus(logView)
					})
				}()
			}
			keys := []string{item.target}
			if item.target == "all" {
				keys = []string{"tui", "proxy"}
			}
			go func() {
				checks := map[string]releaseCheck{}
				for _, key := range keys {
					var result releaseCheck
					err := runInstaller("--check", key, func(line string) {
						if fields := strings.Fields(line); len(fields) == 3 && fields[0] == "RESULT" {
							result = releaseCheck{fields[1], fields[2]}
							return
						}
						app.QueueUpdateDraw(func() { appendLine(line) })
					})
					if err != nil || result.latest == "" {
						result = releaseCheck{status: "check failed"}
						if err != nil {
							app.QueueUpdateDraw(func() { appendLine(err.Error()) })
						}
					}
					checks[key] = result
					name := "TUI"
					if key == "proxy" {
						name = "NaiveProxy"
					}
					app.QueueUpdateDraw(func() { appendLine(result.summary(name)) })
				}
				app.QueueUpdateDraw(func() {
					busy = false
					box.SetTitle(" Check results ")
					hint.SetText(" Esc Close   ↑↓ Scroll")
					target := availableTarget(item.target, checks)
					if target == "" {
						return
					}
					label := map[string]string{"tui": "TUI", "proxy": "NaiveProxy", "all": "TUI and NaiveProxy"}[target]
					if target != "tui" {
						appendLine("Installing a server update briefly restarts the proxy.")
					}
					prompt := "Install the update for " + label + "? [Y/n]"
					hint.SetText(prompt)
					logView.SetInputCapture(func(k *tcell.EventKey) *tcell.EventKey {
						switch {
						case k.Key() == tcell.KeyEnter || k.Rune() == 'y' || k.Rune() == 'Y':
							appendLine(prompt + " Y")
							startUpdate(target)
						case k.Rune() == 'n' || k.Rune() == 'N':
							dismiss()
						default:
							return k
						}
						return nil
					})
				})
			}()
		})
	}
	app.SetInputCapture(func(k *tcell.EventKey) *tcell.EventKey {
		if busy {
			return nil
		}
		front, _ := pages.GetFrontPage()
		if front == "dialog" {
			if k.Key() == tcell.KeyEsc {
				if cancelTest != nil {
					cancelTest()
					cancelTest = nil
				}
				dismiss()
				return nil
			}
			return k
		}
		if k.Key() == tcell.KeyLeft || k.Key() == tcell.KeyRight {
			step := 1
			if k.Key() == tcell.KeyLeft {
				step = 3
			}
			tab = string(rune('1' + (int(tab[0]-'1')+step)%4))
			refresh()
			return nil
		}
		if (tab == "1" || tab == "3") && k.Rune() == ' ' {
			paused = !paused
			suffix := " · Live "
			if paused {
				suffix = " · Paused "
			}
			logs.SetTitle(" Service journal" + suffix)
			events.SetTitle(" Recent events" + suffix)
			flushJournal()
			return nil
		}
		if tab == "1" && (k.Rune() == 's' || k.Rune() == 'S') {
			m := tview.NewModal().SetText("Test this VPS connection to speed.cloudflare.com? Download: 10 MB. Upload: 5 MB.").AddButtons([]string{"Cancel", "Run test"})
			m.SetDoneFunc(func(i int, _ string) {
				if i != 1 {
					dismiss()
					return
				}
				testCtx, cancel := context.WithCancel(ctx)
				cancelTest = cancel
				view := panel(" VPS speedtest · Esc to cancel ")
				openDialog(view, 0)
				go func() {
					report := func(line string) {
						app.QueueUpdateDraw(func() {
							if testCtx.Err() == nil {
								fmt.Fprintln(view, line)
								view.ScrollToEnd()
							}
						})
					}
					err := speedTest(testCtx, measurementHost, report)
					app.QueueUpdateDraw(func() {
						if testCtx.Err() != nil {
							return
						}
						if err != nil {
							fmt.Fprintln(view, "Test failed:", err)
						}
						view.SetTitle(" Speedtest result · Esc to close ")
						cancelTest = nil
						cancel()
					})
				}()
			})
			pages.AddPage("dialog", m, true, true)
			app.SetFocus(m)
			return nil
		}
		switch k.Rune() {
		case '1', '2', '3', '4':
			tab = string(k.Rune())
			refresh()
			return nil
		case 'q':
			if tab == "2" {
				break
			}
			app.Stop()
			return nil
		case 'r':
			refresh()
			return nil
		}
		if tab != "2" {
			return k
		}
		if k.Rune() == 'a' {
			input := tview.NewInputField().SetLabel(" New client name: ").SetFieldWidth(32)
			input.SetDoneFunc(func(key tcell.Key) {
				if key == tcell.KeyEnter {
					name := input.GetText()
					dismiss()
					confirm("Add", name)
				}
			})
			box := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(input, 1, 0, true)
			box.SetBorder(true).SetTitle(" Add client · Enter to continue · Esc to cancel ")
			openDialog(box, 96)
			app.SetFocus(input)
			return nil
		}
		if clients.GetItemCount() == 0 {
			return k
		}
		name, _ := clients.GetItemText(clients.GetCurrentItem())
		if k.Key() == tcell.KeyEnter || strings.ContainsRune("hHqQ", k.Rune()) {
			file := filepath.Join(config, "clients", name, "links.txt")
			links, e := os.ReadFile(file)
			if e != nil {
				message(e.Error())
			} else {
				card, width, err := clientCard(name, domain, links, terminal.SetClipboard)
				if err != nil {
					message(err.Error())
					return nil
				}
				if k.Key() != tcell.KeyEnter {
					card.GetInputCapture()(k)
					footer.SetText(" Link sent to terminal clipboard.")
					return nil
				}
				openDialog(card, width)
			}
			return nil
		}
		switch k.Rune() {
		case 'd':
			confirm("Revoke", name)
			return nil
		case 'p':
			confirm("Rotate", name)
			return nil
		}
		return k
	})
	go followJournal(ctx, &journal)
	go func() {
		ticker := time.NewTicker(400 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if journal.hasPendingLine() {
					app.QueueUpdateDraw(flushJournal)
				}
			}
		}
	}()
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		var probeAt time.Time
		var online string
		for {
			select {
			case <-ctx.Done():
				return
			case <-requestStatus:
			case <-ticker.C:
			}
			svc, netInfo, siteInfo := overview(domain)
			if time.Since(probeAt) >= 30*time.Second {
				online = internetStatus(ctx)
				probeAt = time.Now()
			}
			if ctx.Err() != nil {
				return
			}
			app.QueueUpdateDraw(func() {
				status.SetText(svc)
				network.SetText(netInfo + "\nInternet        " + online)
				site.SetText(siteInfo)
			})
		}
	}()
	refresh()
	if err := app.SetRoot(pages, true).Run(); err != nil {
		return err
	}
	if restart {
		return syscall.Exec(installedConsole, []string{installedConsole}, os.Environ())
	}
	return nil
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println("naivectl", version)
		return
	}
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "Usage: naivectl [--version]")
		os.Exit(2)
	}
	if os.Geteuid() != 0 {
		fmt.Fprintln(os.Stderr, "Run sudo naivectl to manage the proxy.")
		os.Exit(1)
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
