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

func updateComponents(target string, report func(string)) error {
	cmd := exec.Command("/bin/bash", "/dev/stdin", "--update", target)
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

func overview(domain string) string {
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
	return fmt.Sprintf("[aqua::b]PROXY[-:-:-]\nDomain          %s\nService         %s\nActive since    %s\nTLS expires     %s\n\n[aqua::b]NETWORK[-:-:-]\nTCP 443         %s\nUDP 443         %s\nTCP congestion  %s\n\n[aqua::b]WEBSITE[-:-:-]\n[%s]%s[-]", tview.Escape(domain), output("systemctl", "is-active", service), output("systemctl", "show", service, "-p", "ActiveEnterTimestamp", "--value"), cert, listener("-Hltn"), listener("-Hlun"), output("sysctl", "-n", "net.ipv4.tcp_congestion_control"), tone, tview.Escape(site))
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
	status, logs := panel("Server health"), panel("Service journal")
	status.SetDynamicColors(true)
	clients := tview.NewList().ShowSecondaryText(false)
	clients.SetBorder(true).SetTitle(" Clients ")
	updates := tview.NewList().ShowSecondaryText(false)
	updates.SetBorder(true).SetTitle(" Updates ")
	for _, list := range []*tview.List{clients, updates} {
		list.SetSelectedBackgroundColor(tcell.ColorTeal).SetSelectedTextColor(tcell.ColorWhite)
		list.SetTitleAlign(tview.AlignLeft).SetBorderPadding(0, 0, 1, 1)
	}
	details := panel("Account details")
	clients.SetChangedFunc(func(_ int, name, _ string, _ rune) { details.SetText(clientDetails(name, domain)) })
	// The grid places details beside the list only when both columns fit.
	accounts := tview.NewGrid().SetColumns(0, 0).SetRows(0)
	accounts.AddItem(clients, 0, 0, 1, 2, 0, 0, true)
	accounts.AddItem(clients, 0, 0, 1, 1, 0, 110, true)
	accounts.AddItem(details, 0, 1, 1, 1, 0, 110, false)
	body.AddPage("4", updates, true, false)
	body.AddPage("1", status, true, true).AddPage("2", accounts, true, false).AddPage("3", logs, true, false)
	frame := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(header, 1, 0, false).AddItem(body, 0, 1, true).AddItem(footer, 2, 0, false)
	pages.AddPage("main", frame, true, true)
	tab := "1"
	var dialogGrid *tview.Grid
	openDialog := func(content tview.Primitive) {
		dialogGrid = tview.NewGrid().AddItem(content, 1, 1, 1, 1, 0, 0, true)
		pages.AddPage("dialog", dialogGrid, true, true)
		app.SetFocus(content)
	}
	app.SetBeforeDrawFunc(func(screen tcell.Screen) bool {
		w, h := screen.Size()
		if dialogGrid != nil {
			dw, dh := min(w, 96), min(h, 26)
			dialogGrid.SetColumns((w-dw)/2, dw, w-dw-(w-dw)/2).SetRows((h-dh)/2, dh, h-dh-(h-dh)/2)
		}

		tabs := []string{"1 Overview", "2 Clients", "3 Logs", "4 Updates"}
		for i, label := range tabs {
			if label[:1] == tab {
				tabs[i] = "[black:teal:b] " + label + " [-:-:-]"
			}
		}
		heading := "[aqua::b] naivectl [-:-:-]  " + strings.Join(tabs, "  ")
		if w >= 90 {
			heading += "     " + tview.Escape(domain) + "  ·  " + version
		}
		if w < 64 {
			heading = "[aqua::b] naivectl [-:-:-]    ‹ " + tabs[int(tab[0]-'1')] + " ›"
		}
		header.SetText(heading)
		return false
	})
	refresh := func() {
		footer.SetText(" ←/→ Pages   r Refresh   q Quit")
		body.SwitchToPage(tab)
		switch tab {
		case "1":
			status.SetText(overview(domain))
			app.SetFocus(status)
		case "2":
			index := clients.GetCurrentItem()
			clients.Clear()
			details.SetText("")
			names, e := clientNames(config)
			for _, n := range names {
				clients.AddItem(n, "", 0, nil)
			}
			if len(names) > 0 {
				clients.SetCurrentItem(min(max(0, index), len(names)-1))
				n, _ := clients.GetItemText(clients.GetCurrentItem())
				details.SetText(clientDetails(n, domain))
			}
			clients.SetTitle(fmt.Sprintf(" Clients · %d ", len(names)))
			footer.SetText(" ↑↓ Select   Enter Details   a Add   p Rotate   d Revoke   ←/→ Pages   q Quit")
			if e != nil {
				footer.SetText(e.Error())
			}
			app.SetFocus(clients)
		case "4":
			footer.SetText(" Up/Down Select   Enter Review update   ←/→ Pages   q Quit")
			app.SetFocus(updates)
		case "3":
			logs.SetText(output("journalctl", "-u", service, "-n", "150", "--no-pager", "-o", "short-iso"))
			logs.ScrollToEnd()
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
		{"Update TUI", "tui"}, {"Update NaiveProxy", "proxy"}, {"Update everything", "all"},
	} {
		updates.AddItem(item.label, "", 0, func() {
			prompt := item.label + " to the latest stable release?"
			if item.target != "tui" {
				prompt += " A server upgrade briefly restarts the proxy."
			}
			m := tview.NewModal().SetText(prompt).AddButtons([]string{"Cancel", "Update"})
			m.SetDoneFunc(func(i int, _ string) {
				if i != 1 {
					dismiss()
					return
				}
				busy = true
				logView := tview.NewTextView().SetWrap(true)
				hint := tview.NewTextView().SetTextColor(tcell.ColorAqua).SetText(" Download and verification in progress…")
				box := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(logView, 0, 1, true).AddItem(hint, 2, 0, false)
				box.SetBorder(true).SetTitle(" "+item.label+" ").SetBorderPadding(1, 0, 1, 1)
				openDialog(box)
				var history strings.Builder
				before, _ := os.Stat(installedConsole)
				go func() {
					err := updateComponents(item.target, func(line string) {
						app.QueueUpdateDraw(func() {
							// Keep the latest progress frame in place, and the full stage history.
							if strings.HasPrefix(line, "#") || strings.HasSuffix(line, "%") {
								hint.SetText(line)
							} else {
								history.WriteString(line + "\n")
								logView.SetText(history.String()).ScrollToEnd()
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
							if item.target != "proxy" && after != nil && (before == nil || !os.SameFile(before, after)) {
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
			})
			pages.AddPage("dialog", m, true, true)
			app.SetFocus(m)
		})
	}
	app.SetInputCapture(func(k *tcell.EventKey) *tcell.EventKey {
		if busy {
			return nil
		}
		front, _ := pages.GetFrontPage()
		if front == "dialog" {
			if k.Key() == tcell.KeyEsc {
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
		switch k.Rune() {
		case '1', '2', '3', '4':
			tab = string(k.Rune())
			refresh()
			return nil
		case 'q':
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
			openDialog(box)
			app.SetFocus(input)
			return nil
		}
		if clients.GetItemCount() == 0 {
			return k
		}
		name, _ := clients.GetItemText(clients.GetCurrentItem())
		if k.Key() == tcell.KeyEnter {
			file := filepath.Join(config, "clients", name, "links.txt")
			links, e := os.ReadFile(file)
			if e != nil {
				message(e.Error())
			} else {
				card := panel(name + " · Esc to close")
				display := strings.ReplaceAll(string(links), "#naive-", "#"+name+"-")
				card.SetText(clientDetails(name, domain) + "\n\n" + display)
				openDialog(card)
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
