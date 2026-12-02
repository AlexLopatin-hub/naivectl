package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const config = "/etc/naiveproxy"
const service = "naiveproxy.service"

var validName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

func clientNames(root string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(root, "clients"))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() || !validName.MatchString(entry.Name()) {
			return nil, errors.New("Unexpected entry in the client directory")
		}
		names = append(names, entry.Name())
	}
	return names, nil
}

func writeAccount(dir, name, domain string, gid int) error {
	secret := make([]byte, 24)
	if _, err := rand.Read(secret); err != nil {
		return err
	}
	password := hex.EncodeToString(secret)
	endpoint := name + ":" + password + "@" + domain + ":443"
	auth := filepath.Join(dir, "auth.caddy")
	if err := os.WriteFile(auth, []byte("basic_auth "+name+" "+password+"\n"), 0600); err != nil {
		return err
	}
	if err := os.Chown(auth, -1, gid); err != nil {
		return err
	}
	if err := os.Chmod(auth, 0640); err != nil {
		return err
	}
	if err := os.Chown(dir, -1, gid); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0750); err != nil {
		return err
	}
	links := "naive+https://" + endpoint + "#" + name + "-https\nnaive+quic://" + endpoint + "#" + name + "-quic\n"
	if err := os.WriteFile(filepath.Join(dir, "links.txt"), []byte(links), 0600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "client.json"), []byte(fmt.Sprintf("{\n  \"listen\": \"socks://127.0.0.1:1080\",\n  \"proxy\": %q\n}\n", "https://"+endpoint)), 0600)
}

func changeClient(action, name string) error {
	if !validName.MatchString(name) {
		return errors.New("Use 1-32 lowercase letters, digits, hyphens or underscores, starting with a letter.")
	}
	lock, err := os.OpenFile("/run/naiveproxy-install.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return errors.New("Another update is in progress. Try again shortly.")
	}
	names, err := clientNames(config)
	if err != nil {
		return err
	}
	dest := filepath.Join(config, "clients", name)
	exists := false
	for _, n := range names {
		if n == name {
			exists = true
		}
	}
	if action == "Add" && exists {
		return errors.New("This client already exists.")
	}
	if action != "Add" && !exists {
		return errors.New("The selected client no longer exists.")
	}
	if action == "Revoke" && len(names) == 1 {
		return errors.New("Add another client before revoking the last account.")
	}
	tmp, err := os.MkdirTemp(config, ".change-")
	if err != nil {
		return err
	}
	clean := true
	defer func() {
		if clean {
			os.RemoveAll(tmp)
		}
	}()
	stage := filepath.Join(tmp, "account")
	if action != "Revoke" {
		domain, err := os.ReadFile(filepath.Join(config, "domain"))
		if err != nil {
			return err
		}
		info, err := os.Stat(filepath.Join(config, "clients"))
		if err != nil {
			return err
		}
		if err = os.Mkdir(stage, 0700); err != nil {
			return err
		}
		if err = writeAccount(stage, name, strings.TrimSpace(string(domain)), int(info.Sys().(*syscall.Stat_t).Gid)); err != nil {
			return err
		}
	}
	var undo func() error
	switch action {
	case "Add":
		err = os.Rename(stage, dest)
		undo = func() error { return os.Rename(dest, stage) }
	case "Revoke":
		err = os.Rename(dest, stage)
		undo = func() error { return os.Rename(stage, dest) }
	case "Rotate":
		undo = func() error { return unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, dest, unix.RENAME_EXCHANGE) }
		err = undo()
	default:
		return errors.New("Unknown client operation")
	}
	if err != nil {
		return err
	}
	validate := exec.Command("/usr/local/bin/naiveproxy-caddy", "validate", "--config", config+"/Caddyfile", "--adapter", "caddyfile")
	validate.Env = append(os.Environ(), "XDG_DATA_HOME="+tmp, "XDG_CONFIG_HOME="+tmp)
	err = validate.Run()
	validated := err == nil
	if validated {
		err = exec.Command("systemctl", "restart", service).Run()
	}
	if err == nil {
		return nil
	}
	if undoErr := undo(); undoErr != nil {
		clean = false
		return fmt.Errorf("Rollback failed. Recovery files: %s (%w)", tmp, undoErr)
	}
	if validated {
		if restartErr := exec.Command("systemctl", "restart", service).Run(); restartErr != nil {
			return errors.New("Previous configuration restored. Check the service journal before retrying.")
		}
	}
	return fmt.Errorf("Change failed. Previous configuration restored (%w)", err)
}
