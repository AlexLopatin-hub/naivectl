# naivectl

## Quick start

Point your domain to the VPS and allow inbound TCP 80/443 and UDP 443. Connect over SSH and run the installer:

```bash
sudo bash -c 'bash <(curl -fsSL https://github.com/AlexLopatin-hub/naivectl/releases/latest/download/install.sh)'
```

Enter your domain when prompted. After installation, run `sudo naivectl` to open the console.

`naivectl` is a keyboard-driven Linux terminal console for running your own NaiveProxy server. Use it over SSH to check server health, issue connection links, rotate a client's password, revoke access, and read the service journal. The installer provisions the console and proxy together. A fresh installation starts with exactly one client named `me`.

Open the console with **`sudo naivectl`**. It starts on Overview. The layout follows the terminal’s rows and columns as you resize the window or zoom the font. Overview always stacks service, network and TLS, and website status vertically. At 100 columns or wider, the journal fills the right column; in narrower windows it appears below the status panels. At 110 columns the client list and account details appear side by side. The selected account previews both links with a masked password. Use H/Q to copy the full HTTPS/QUIC link or Enter to reveal both. In smaller windows press Enter on a client to open its details.

| Screen | Keyboard controls |
| --- | --- |
| **1 Overview** | Check the service, TLS expiry, TCP and UDP listeners, and TCP congestion control. A notice appears when `/var/www/html` is missing or empty. Service status refreshes every 5 seconds; an HTTPS probe checks Cloudflare reachability every 30 seconds. Press `r` to refresh status or `S` for a manual speedtest (10 MB down, 5 MB up). |
| **2 Clients** | Select with Up and Down. Press Enter for the endpoint, credential modification time, and export paths. In the card, press **H** to copy HTTPS or **Q** to copy QUIC. Press Esc to return to the list. Use `a` to add a client, `p` to rotate its password, or `d` to revoke access. Esc closes a dialog. |
| **3 Logs** | Scroll recent service journal entries with the arrow keys or Page Up and Page Down. Logs follow the journal automatically. Space pauses or resumes both journal views. Entries received while paused appear on resume. |
| **4 Updates** | View the installed versions and use Up/Down and Enter to check the TUI, NaiveProxy, or both. The result names the latest release for each successfully checked component. Results appear in the check log. At `[Y/n]`, press Enter or Y to install in the same window, or N to close the window immediately. |

Use Left and Right to switch screens (1–4 are shortcuts) and `q` to quit. Client changes require confirmation and briefly restart the proxy. At least one account must remain.

Copying over SSH uses the local terminal's OSC 52 clipboard support. If your terminal blocks clipboard writes, open the account's `links.txt` locally after securely copying it from the VPS. Each line contains one complete link.

## Install naivectl and NaiveProxy

For a standalone server, see [Install NaiveProxy only](#install-naiveproxy-only).

Use an x86-64 VPS with systemd running Ubuntu 24.04 or 26.04 LTS, or Debian 12 or 13. Installation requires a published stable naivectl release for Linux amd64.

1. Point a public domain's DNS A record to the VPS. Add an AAAA record only if the VPS also accepts traffic at that IPv6 address. Use DNS-only records if your DNS provider offers a proxy toggle.
2. In your VPS provider's firewall or security group, allow inbound TCP 80, TCP 443, and UDP 443. Keep access to your existing SSH port.
3. Place your public website in `/var/www/html` when ready. Provide an `index.html` readable by the `naiveproxy` service user. You can install the console and proxy with an empty website directory.
4. Run this command over SSH from Bash as root. The VPS needs `curl` to download the installer from the latest stable naivectl release.

   ```bash
   bash <(curl -fsSL https://github.com/AlexLopatin-hub/naivectl/releases/latest/download/install.sh)
   ```

   If you are signed in as a regular user with sudo access, run:

   ```bash
   sudo bash -c 'bash <(curl -fsSL https://github.com/AlexLopatin-hub/naivectl/releases/latest/download/install.sh)'
   ```

Enter the domain when prompted. The installer configures automatic TLS and TCP BBR, installs `/usr/local/bin/naivectl`, and prints two import links for the initial client.

```text
naive+https://me:PASSWORD@DOMAIN:443#me-https
naive+quic://me:PASSWORD@DOMAIN:443#me-quic
```

Import either link into a compatible client. For the official NaiveProxy CLI, securely copy `/etc/naiveproxy/clients/me/client.json` to your device and run `naive client.json`. The client listens on `127.0.0.1:1080`. Set the JSON proxy scheme to `quic://` to use QUIC with the CLI.

Each client has its own `links.txt` and `client.json` under `/etc/naiveproxy/clients/NAME/`. Both contain credentials and have mode `0600`. Rotating a password replaces both files. Import the new link on that client's device.

## Install NaiveProxy only

Prepare DNS and open the provider firewall ports as described above. Run the same release installer with `--proxy-only` from a root Bash shell:

```bash
bash <(curl -fsSL https://github.com/AlexLopatin-hub/naivectl/releases/latest/download/install.sh) --proxy-only
```

From a regular account with sudo access:

```bash
sudo bash -c 'bash <(curl -fsSL https://github.com/AlexLopatin-hub/naivectl/releases/latest/download/install.sh) --proxy-only'
```

Enter your domain when prompted. On a fresh VPS, this mode creates the client `me` and saves `links.txt` and `client.json` in `/etc/naiveproxy/clients/me/`. Rerun with `--proxy-only` to update just the server. To add the console later, run the full installation command for the same domain. Existing accounts, passwords, and import links are preserved.

## Update naivectl and NaiveProxy

Open **4 Updates** in `sudo naivectl`, check the desired components, then confirm installation if a new version is available. On older servers the first proxy check compares the installed executable with the verified upstream binary to identify a matching release. The update dialog streams download progress, verification, and the final result. After a console upgrade, select Restart now or keep working and reopen it later. Server updates use the existing domain and accounts, with a readiness check and automatic binary rollback. The update menu skips installation prompts and firewall configuration.

Alternatively, run the same installation command again and enter the installed domain. Updates are administrator-initiated. The installer fetches the latest stable console release from this repository and the latest stable proxy server release from `klzgrad/forwardproxy`. It verifies each download against the SHA-256 digest in its GitHub release metadata and checks the console's embedded version.

The installer installs the verified console by atomic replacement after the proxy passes its readiness check. An update that only changes the console leaves a running proxy online. An already-open console uses its original binary until reopened. Check the installed version with `naivectl --version`.

If the server binary has changed, the installer validates the existing configuration, replaces the binary, and briefly restarts the service. Your domain, password, and client links stay the same. If the new binary fails to start or fails its readiness check, the installer restores the previous binary and exits with an error. If the latest binary is already installed and running, the service keeps running without a restart.

Updates preserve all client directories, including password rotations and revocations. The installer checks the proxy using `me` if present or the first remaining account. Installations made with the earlier standalone script use a different credential layout. Back up your files and follow the uninstall instructions before installing this version on such a server. A fresh installation issues new links.

**Publishing a console version.** Push a stable tag such as `v0.1.0`. The GitHub Actions release workflow tests the Go code, checks the installer, and publishes `naivectl-linux-amd64` and `install.sh` together. The released installer selects the console binary from its own tag.

## Firewall and Fail2ban

The installer asks about the firewall and Fail2ban separately. Press Enter to skip either option.

The installer skips firewall setup unless SSH is listening exclusively on TCP 22. NaiveProxy setup and the separate Fail2ban prompt continue.

- **Ubuntu** uses UFW. If UFW is inactive and you opt in, the installer adds `ufw allow OpenSSH` and allows the proxy ports before enabling UFW during the same run. The first activation can briefly interrupt the current SSH session. If UFW is already active, the installer adds proxy rules while preserving the existing SSH rules and policy.
- **Debian** uses a dedicated nftables input table. If you opt in, it allows TCP 22/80/443, UDP 443, and existing connections. It drops other new inbound traffic except loopback, ICMP, and DHCP replies.
- **Fail2ban** protects SSH using the systemd journal. On a remote run, the current SSH client IP is exempted before the jail starts. The installer skips firewall changes or Fail2ban setup when it cannot identify the information needed to protect SSH access or detects a conflicting configuration.

## Uninstall

Remove the proxy service, binary, configuration, client files, and Caddy's certificate storage. Back up anything you want to keep. Your website files in `/var/www/html` are separate.

1. If you enabled the installer-managed firewall on Debian, remove its systemd unit before deleting the proxy configuration. Stopping the unit removes its dedicated nftables table. This also removes the restrictions that table enforced.

   ```bash
   sudo systemctl disable --now naiveproxy-firewall.service &&
     sudo rm -- /etc/systemd/system/naiveproxy-firewall.service
   ```

2. Stop and remove NaiveProxy.

   ```bash
   sudo systemctl disable --now naiveproxy.service &&
     sudo rm -f -- /etc/systemd/system/naiveproxy.service /usr/local/bin/naiveproxy-caddy /usr/local/bin/naiveproxy-caddy.rollback /usr/local/bin/naivectl &&
     sudo systemctl daemon-reload &&
     sudo rm -r -- /etc/naiveproxy /var/lib/naiveproxy &&
     sudo userdel naiveproxy
   ```

3. If you also want to undo the optional or system-wide settings, use the relevant steps below.

   - **Ubuntu UFW.** Review `sudo ufw status numbered`. If the installer added the proxy rules and you no longer need them, remove them with `sudo ufw delete allow 80/tcp`, `sudo ufw delete allow 443/tcp`, and `sudo ufw delete allow 443/udp`. Keep the OpenSSH rule and any rules other services use.
   - **Fail2ban.** If the installer set up a dedicated Fail2ban service and you want to stop SSH protection, run `sudo systemctl disable --now fail2ban.service && sudo rm -- /etc/fail2ban/jail.d/99-naiveproxy-sshd.local`. If you manage other Fail2ban jails on the server, review your existing configuration before removing the SSH settings.
   - **TCP BBR.** Run `sudo rm -- /etc/sysctl.d/99-naiveproxy-bbr.conf` if you no longer want the installer to set BBR at boot. The current kernel setting remains effective until it is changed or the VPS reboots.

## Check the service

```bash
sudo systemctl status naiveproxy.service
sudo journalctl -u naiveproxy.service -b
sysctl net.ipv4.tcp_congestion_control
```

If the readiness check times out, check that DNS points to this VPS and that the provider permits inbound traffic. Then rerun the installer. Readiness uses an authenticated HTTPS request through the local proxy and verifies that Caddy is listening on UDP 443. Test the QUIC link from a separate network to confirm UDP 443 is reachable from outside the VPS.

Upstream references are the [NaiveProxy server documentation](https://github.com/klzgrad/naiveproxy#server-setup) and [Caddy's automatic HTTPS requirements](https://caddyserver.com/docs/automatic-https).
