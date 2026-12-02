package main

import (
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
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

var version = "dev"

//go:embed install.sh
var installer string

func updateComponents(target string) (string, error) {
	cmd := exec.Command("/bin/bash", "/dev/stdin", "--update", target)
	cmd.Stdin = strings.NewReader(strings.ReplaceAll(installer, "\r\n", "\n"))
	log, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(log)), err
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
	return fmt.Sprintf("Domain          %s\nService         %s\nActive since    %s\nTLS expires     %s\nTCP 443         %s\nUDP 443         %s\nTCP congestion  %s\n\n%s", domain, output("systemctl", "is-active", service), output("systemctl", "show", service, "-p", "ActiveEnterTimestamp", "--value"), cert, listener("-Hltn"), listener("-Hlun"), output("sysctl", "-n", "net.ipv4.tcp_congestion_control"), siteStatus("/var/www/html"))
}

func run() error {
	data, err := os.ReadFile(config + "/domain")
	if err != nil {
		return err
	}
	domain := strings.TrimSpace(string(data))
	app := tview.NewApplication()
	pages := tview.NewPages()
	body := tview.NewPages()
	header := tview.NewTextView().SetDynamicColors(true)
	footer := tview.NewTextView().SetWrap(true)
	panel := func(title string) *tview.TextView {
		v := tview.NewTextView()
		v.SetBorder(true).SetTitle(" " + title + " ")
		return v
	}
	status, logs := panel("Overview"), panel("Service journal")
	clients := tview.NewList().ShowSecondaryText(false)
	clients.SetBorder(true).SetTitle(" Clients ")
	updates := tview.NewList().ShowSecondaryText(false)
	updates.SetBorder(true).SetTitle(" Updates ")
	body.AddPage("4", updates, true, false)
	body.AddPage("1", status, true, true).AddPage("2", clients, true, false).AddPage("3", logs, true, false)
	frame := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(header, 1, 0, false).AddItem(body, 0, 1, true).AddItem(footer, 2, 0, false)
	pages.AddPage("main", frame, true, true)
	tab := "1"
	refresh := func() {
		tabs := []string{"1 Overview", "2 Clients", "3 Logs", "4 Updates"}
		for i, label := range tabs {
			if label[:1] == tab {
				tabs[i] = "[black:teal:b] " + label + " [-:-:-]"
			}
		}
		header.SetText(" naivectl   " + strings.Join(tabs, "   ") + "     " + tview.Escape(domain))
		footer.SetText(" 1-4 Navigate   r Refresh   q Quit")
		body.SwitchToPage(tab)
		switch tab {
		case "1":
			status.SetText(overview(domain))
			app.SetFocus(status)
		case "2":
			index := clients.GetCurrentItem()
			clients.Clear()
			names, e := clientNames(config)
			for _, n := range names {
				clients.AddItem(n, "", 0, nil)
			}
			if len(names) > 0 {
				clients.SetCurrentItem(min(max(0, index), len(names)-1))
			}
			footer.SetText(" ↑↓ Select   Enter Links   a Add   p Rotate   d Revoke   1-4 Navigate   q Quit")
			if e != nil {
				footer.SetText(e.Error())
			}
			app.SetFocus(clients)
		case "4":
			footer.SetText(" Up/Down Select   Enter Review update   1-4 Navigate   q Quit")
			app.SetFocus(updates)
		case "3":
			logs.SetText(output("journalctl", "-u", service, "-n", "150", "--no-pager", "-o", "short-iso"))
			logs.ScrollToEnd()
			app.SetFocus(logs)
		}
	}
	dismiss := func() { pages.RemovePage("dialog"); refresh() }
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
				wait := tview.NewModal().SetText("Checking releases and applying the selected update...")
				pages.AddPage("dialog", wait, true, true)
				app.SetFocus(wait)
				go func() {
					result, err := updateComponents(item.target)
					app.QueueUpdateDraw(func() {
						busy = false
						if err != nil {
							result = "Update failed (" + err.Error() + ").\n" + result
						} else if item.target != "proxy" {
							result += "\nReopen naivectl to use the installed version."
						}
						view := panel(" Update result - Esc to close ")
						view.SetText(result)
						pages.AddPage("dialog", view, true, true)
						app.SetFocus(view)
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
			pages.AddPage("dialog", box, true, true)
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
				card.SetText(string(links) + "\nClient files: " + filepath.Dir(file))
				pages.AddPage("dialog", card, true, true)
				app.SetFocus(card)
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
	return app.SetRoot(pages, true).Run()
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
