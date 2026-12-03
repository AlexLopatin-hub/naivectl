#!/usr/bin/env bash
set -Eeuo pipefail
export LC_ALL=C
umask 077

readonly archive_name=caddy-forwardproxy-naive.tar.xz
readonly config_dir=/etc/naiveproxy
readonly caddyfile=$config_dir/Caddyfile
readonly state_dir=/var/lib/naiveproxy
readonly binary=/usr/local/bin/naiveproxy-caddy
readonly backup=$binary.rollback
readonly unit=/etc/systemd/system/naiveproxy.service
readonly bbr_file=/etc/sysctl.d/99-naiveproxy-bbr.conf
readonly bbr_key=net.ipv4.tcp_congestion_control
readonly ctl=/usr/local/bin/naivectl
readonly ctl_repo=AlexLopatin-hub/naivectl
readonly ctl_release_path=latest
client_user=me
readonly firewall_file=$config_dir/firewall.nft
readonly firewall_unit=/etc/systemd/system/naiveproxy-firewall.service
readonly jail=/etc/fail2ban/jail.d/99-naiveproxy-sshd.local
work=
release=
staged_binary=
update_pending=0
fresh=0
created_user=0
created_config=0
created_binary=0
created_unit=0
created_bbr=0
created_state=0
old_cc=

say() { printf '%s\n' "$*"; }
warn() { printf 'Warning: %s\n' "$*" >&2; }
die() { printf 'Error: %s\n' "$*" >&2; exit 1; }

cleanup() {
    local status=$?
    trap - EXIT
    if (( update_pending )) && [[ -e $backup || -L $backup ]]; then
        if restore_previous_caddy; then
            warn 'The previous server binary was restored and its service is running.'
        else
            warn 'Automatic rollback did not complete. Check journalctl -u naiveproxy.service.'
        fi
    fi
    if (( fresh )); then
        if (( created_unit )); then
            systemctl disable --now naiveproxy.service >/dev/null 2>&1 || true
            rm -f -- "$unit"
            systemctl daemon-reload || true
        fi
        if (( created_bbr )); then rm -f -- "$bbr_file"; fi
        if [[ -n $old_cc ]]; then sysctl -qw "$bbr_key=$old_cc" || true; fi
        if (( created_binary )); then rm -f -- "$binary"; fi
        if (( created_config )); then rm -rf -- "$config_dir"; fi
        if (( created_user )); then userdel naiveproxy || true; fi
        if (( created_state )); then rm -rf -- "$state_dir"; fi
    fi
    if [[ -n $staged_binary ]]; then rm -f -- "$staged_binary"; fi
    if [[ -n $work ]]; then rm -rf -- "$work"; fi
    exit "$status"
}

valid_domain() {
    local label
    local -a labels
    [[ ${#1} -le 253 && $1 =~ ^[a-z0-9-]+(\.[a-z0-9-]+)+$ && $1 =~ \.[a-z]([a-z0-9-]*[a-z0-9])?$ ]] || return 1
    IFS=. read -r -a labels <<< "$1"
    for label in "${labels[@]}"; do
        [[ ${#label} -le 63 && $label != -* && $label != *- ]] || return 1
    done
}

ask_yes() {
    local answer
    printf '%s [y/N] ' "$1"
    if ! IFS= read -r answer; then printf '\n'; return 1; fi
    [[ ${answer,,} == y || ${answer,,} == yes ]]
}

apt_install() {
    DEBIAN_FRONTEND=noninteractive apt-get -q -y --no-install-recommends install "$@" </dev/null
}

check_ports() {
    local sockets
    sockets=$(ss -Hltn 'sport = :80 or sport = :443') || die 'Could not inspect TCP listeners.'
    [[ -z $sockets ]] || die 'TCP port 80 or 443 is already in use.'
    sockets=$(ss -Hlun 'sport = :443') || die 'Could not inspect UDP listeners.'
    [[ -z $sockets ]] || die 'UDP port 443 is already in use.'
}

enable_bbr() {
    if [[ " $(sysctl -n net.ipv4.tcp_available_congestion_control) " != *' bbr '* ]]; then
        modprobe tcp_bbr >/dev/null 2>&1 || true
    fi
    old_cc=$(sysctl -n "$bbr_key")
    if ! sysctl -qw "$bbr_key=bbr" || [[ $(sysctl -n "$bbr_key") != bbr ]]; then
        die 'BBR is unavailable on this kernel or the VPS does not permit enabling it.'
    fi
    if [[ ! -e $bbr_file ]]; then
        created_bbr=1
        printf '%s = bbr\n' "$bbr_key" > "$bbr_file"
        chmod 0644 "$bbr_file"
    fi
    say 'TCP BBR is enabled.'
}

download_asset() {
    local -a meter=(--silent)
    if [[ ${updating:-0} == 1 ]]; then meter=(--progress-bar); fi
    curl -q --fail --show-error --location --proto '=https' --proto-redir '=https' \
        --retry 2 --connect-timeout 10 --max-time 120 "${meter[@]}" --output "$2" "$1"
}

lookup_server() {
    local metadata
    say 'Checking GitHub for the latest stable NaiveProxy server release.'
    curl -q --fail --silent --show-error --proto '=https' --retry 2 --connect-timeout 10 --max-time 30 \
        --header 'Accept: application/vnd.github+json' \
        --header 'Cache-Control: no-cache' \
        --output "$work/release.json" 'https://api.github.com/repos/klzgrad/forwardproxy/releases/latest' \
        || die 'Could not look up the latest NaiveProxy server release.'
    metadata=$(jq -er --arg name "$archive_name" '
        select(.draft == false and .prerelease == false)
        | .tag_name as $tag
        | [.assets[] | select(.name == $name and .state == "uploaded")] as $assets
        | select(($assets | length) == 1)
        | [$tag, $assets[0].digest]
        | @tsv
    ' "$work/release.json") || die 'The latest release does not provide the expected server archive.'
    IFS=$'\t' read -r release archive_sha <<< "$metadata"
    [[ $release =~ ^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$ && $archive_sha =~ ^sha256:[0-9a-f]{64}$ ]] \
        || die 'GitHub did not provide a valid release tag and SHA-256 digest.'
}

fetch_caddy() {
    local archive_sha
    lookup_server
    unpack_server
}

unpack_server() {
    local archive=$work/$archive_name candidate
    local -a candidates=()
    say "Downloading NaiveProxy server $release."
    download_asset "https://github.com/klzgrad/forwardproxy/releases/download/$release/$archive_name" "$archive" || die 'Could not download the NaiveProxy server.'
    say 'Verifying the server archive.'
    printf '%s  %s\n' "${archive_sha#sha256:}" "$archive" | sha256sum --status --check \
        || die 'The server archive failed its SHA-256 check.'
    mkdir "$work/unpacked"
    tar -xJf "$archive" -C "$work/unpacked" --no-same-owner --no-same-permissions
    while IFS= read -r -d '' candidate; do
        if [[ $(file -b -- "$candidate") == 'ELF 64-bit LSB '*x86-64* ]]; then
            candidates+=("$candidate")
        fi
    done < <(find "$work/unpacked" -type f -print0)
    (( ${#candidates[@]} == 1 )) || die 'Expected one Linux x86-64 executable in the server archive.'
    chmod 0700 "${candidates[0]}"
    "${candidates[0]}" list-modules | awk '$0 == "http.handlers.forward_proxy" {found=1} END {exit !found}' \
        || die 'The server executable does not provide the forward_proxy module.'
    install -m 0700 "${candidates[0]}" "$work/caddy"
}

validate_caddy() {
    XDG_DATA_HOME=$work XDG_CONFIG_HOME=$work "$1" validate \
        --config "$2" --adapter caddyfile > "$work/caddy-check.log" 2>&1 \
        || die 'The downloaded server rejected the NaiveProxy configuration.'
}

lookup_console() {
    local asset=naivectl-linux-amd64 lookup=$ctl_release_path
    if [[ ${updating:-0} == 1 ]]; then lookup=latest; fi
    say 'Checking the latest stable naivectl release.'
    curl -qfsSL --proto '=https' --proto-redir '=https' --retry 2 --max-time 45 \
        "https://api.github.com/repos/$ctl_repo/releases/$lookup" -o "$work/ctl-release.json" || die 'Could not find a published naivectl release.'
    tag=$(jq -er 'select(.draft == false and .prerelease == false) | .tag_name' "$work/ctl-release.json")
    [[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || die 'Unexpected naivectl release tag.'
    [[ $lookup == latest || $lookup == "tags/$tag" ]] || die 'Mismatched naivectl release.'
    digest=$(jq -er --arg name "$asset" '[.assets[] | select(.name == $name and .state == "uploaded")] | select(length == 1) | .[0].digest' "$work/ctl-release.json")
    [[ $digest =~ ^sha256:[0-9a-f]{64}$ ]] || die 'Missing naivectl asset digest.'
}

stage_console() {
    local digest tag asset=naivectl-linux-amd64
    lookup_console
    say "Downloading naivectl $tag."
    download_asset "https://github.com/$ctl_repo/releases/download/$tag/$asset" "$work/naivectl"
    say 'Verifying the console binary.'
    printf '%s  %s\n' "${digest#sha256:}" "$work/naivectl" | sha256sum --status --check || die 'naivectl failed verification.'
    chmod 0700 "$work/naivectl"
    [[ $("$work/naivectl" --version) == "naivectl $tag" ]] || die 'Unexpected naivectl executable version.'
}

write_server_config() {
    cat > "$work/Caddyfile" <<EOF
{
    admin off
    order forward_proxy before file_server
    servers :443 {
        protocols h1 h2 h3
    }
    log {
        exclude http.log.error
    }
}

:443, $domain {
    @tunnel method CONNECT
    forward_proxy @tunnel {
        import $config_dir/clients/*/auth.caddy
        hide_ip
        hide_via
        acl {
            deny 0.0.0.0/8 10.0.0.0/8 100.64.0.0/10 127.0.0.0/8 169.254.0.0/16 172.16.0.0/12 192.168.0.0/16 198.18.0.0/15 224.0.0.0/4 240.0.0.0/4
            deny ::/128 ::1/128 64:ff9b::/96 64:ff9b:1::/48 fc00::/7 fe80::/10 fec0::/10 ff00::/8
        }
    }
    root * /var/www/html
    file_server
}
EOF
}

install_service() {
    local path
    local -a paths=("$config_dir" "$state_dir" "$unit" "$binary" "$backup" "$bbr_file")
    if (( with_console )); then paths+=("$ctl"); fi
    for path in "${paths[@]}"; do
        [[ ! -e $path && ! -L $path ]] || die "An existing installation path conflicts: $path"
    done
    if getent passwd naiveproxy >/dev/null || getent group naiveproxy >/dev/null; then
        die 'The naiveproxy system account or group already exists.'
    fi
    check_ports
    fresh=1
    apt-get -q update
    apt_install ca-certificates curl file jq openssl xz-utils
    if (( with_console )); then stage_console; fi
    enable_bbr
    fetch_caddy
    useradd --system --user-group --home-dir "$state_dir" --shell /usr/sbin/nologin naiveproxy
    created_user=1
    created_config=1
    install -d -m 0750 -g naiveproxy "$config_dir"
    password=$(openssl rand -hex 24)
    [[ $password =~ ^[0-9a-f]{48}$ ]] || die 'Could not generate proxy credentials.'
    install -d -m 0750 -g naiveproxy "$config_dir/clients" "$config_dir/clients/me"
    printf 'basic_auth me %s\n' "$password" > "$work/auth.caddy"
    install -m 0640 -g naiveproxy "$work/auth.caddy" "$config_dir/clients/me/auth.caddy"
    printf '%s\n' "$domain" > "$config_dir/domain"
    write_client_files
    write_server_config
    validate_caddy "$work/caddy" "$work/Caddyfile"
    install -m 0640 -g naiveproxy "$work/Caddyfile" "$caddyfile"
    created_binary=1
    install -m 0755 "$work/caddy" "$binary"
    created_unit=1
    cat > "$unit" <<EOF
[Unit]
Description=NaiveProxy server
Wants=network-online.target
After=network-online.target

[Service]
Type=notify
User=naiveproxy
Group=naiveproxy
StateDirectory=naiveproxy
StateDirectoryMode=0700
Environment=XDG_DATA_HOME=$state_dir
Environment=XDG_CONFIG_HOME=$state_dir
ExecStartPre=/bin/sh -ec 'grep -Exq "basic_auth [a-z][a-z0-9_-]{0,31} [0-9a-f]{48}" $config_dir/clients/*/auth.caddy'
ExecStart=$binary run --config $config_dir/Caddyfile --adapter caddyfile
TimeoutStartSec=30s
Restart=on-failure
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
UMask=0077

[Install]
WantedBy=multi-user.target
EOF
    chmod 0644 "$unit"
    systemctl daemon-reload
    created_state=1
    systemctl enable --now naiveproxy.service || die 'Could not start naiveproxy.service.'
    fresh=0
}

restore_previous_caddy() {
    [[ -f $backup && ! -L $backup && -O $backup && -x $backup ]] || return 1
    if [[ ! $backup -ef $binary ]]; then
        mv -fT -- "$backup" "$binary" || return 1
    else
        rm -- "$backup" || return 1
    fi
    systemctl reset-failed naiveproxy.service >/dev/null 2>&1 || true
    systemctl restart naiveproxy.service
}

refresh_link_labels() {
    local links account
    for links in "$config_dir"/clients/*/links.txt; do
        [[ -f $links ]] || continue
        account=$(basename "$(dirname "$links")")
        [[ $account =~ ^[a-z][a-z0-9_-]{0,31}$ ]] || die 'Unexpected client directory.'
        if [[ $account != naive ]] && grep -Eq '#naive-(https|quic)$' "$links"; then
            sed -i -E "s/#naive-(https|quic)$/#$account-\\1/" "$links"
        fi
    done
}

reuse_service() {
    local directive extra auth
    local -a accounts
    [[ $(stat -c '%u:%a:%F' "$config_dir/domain") == '0:600:regular file' &&
        -f $unit && -x $binary && -f $bbr_file && -f $caddyfile ]] || die 'The existing NaiveProxy installation is incomplete.'
    [[ $(< "$config_dir/domain") == "$domain" ]] || die 'A different proxy domain is already configured.'
    refresh_link_labels
    accounts=("$config_dir"/clients/*/auth.caddy)
    auth=${accounts[0]}
    if [[ -f $config_dir/clients/me/auth.caddy ]]; then auth=$config_dir/clients/me/auth.caddy; fi
    [[ -f $auth ]] || die 'No configured client was found.'
    read -r directive client_user password extra < "$auth"
    [[ $directive == basic_auth && $client_user =~ ^[a-z][a-z0-9_-]{0,31}$ && $password =~ ^[0-9a-f]{48}$ && -z $extra ]] || die 'Invalid client configuration.'
    [[ $(< "$bbr_file") == "$bbr_key = bbr" ]] || die 'The existing BBR configuration has been changed.'
    if [[ -e $backup || -L $backup ]]; then
        say 'Recovering the previous server from an interrupted update.'
        restore_previous_caddy || die 'Could not recover the previous server. Check journalctl -u naiveproxy.service.'
    fi
    enable_bbr
    if ! systemctl is-active --quiet naiveproxy.service; then check_ports; fi
    if ! command -v jq >/dev/null; then
        apt-get -q update
        apt_install jq
    fi
    if (( with_console )); then stage_console; fi
    fetch_caddy
    if cmp -s -- "$work/caddy" "$binary"; then
        say "NaiveProxy server $release is already installed."
        systemctl enable --now naiveproxy.service || die 'Could not start naiveproxy.service.'
        return
    fi
    validate_caddy "$work/caddy" "$caddyfile"
    say "Updating the NaiveProxy server to $release."
    systemctl enable naiveproxy.service || die 'Could not enable naiveproxy.service.'
    staged_binary=$(mktemp -- "$binary.next.XXXXXXXX")
    install -m 0755 "$work/caddy" "$staged_binary"
    ln -- "$binary" "$backup"
    update_pending=1
    mv -fT -- "$staged_binary" "$binary"
    staged_binary=
    systemctl restart naiveproxy.service || die 'The updated NaiveProxy server failed to start.'
}

check_proxy() {
    local result
    # Keep proxy credentials out of the process command line.
    result=$(printf 'proxy-user = "%s:%s"\n' "$client_user" "$password" |
        curl -q --config - --silent --fail --max-time 6 --noproxy '' \
            --proxy "https://$domain:443" --resolve "$domain:443:127.0.0.1" \
            --output /dev/null --write-out '%{http_connect}' https://example.com/) || return 1
    [[ $result == 200 ]] || return 1
    ss -Hlunp 'sport = :443' | awk '/"naiveproxy-cadd/ {found=1} END {exit !found}'
}

write_client_files() {
    local url="$client_user:$password@$domain:443"
    cat > "$work/config.json" <<EOF
{
    "listen": "socks://127.0.0.1:1080",
    "proxy": "https://$url"
}
EOF
    printf 'naive+https://%s#%s-https\nnaive+quic://%s#%s-quic\n' "$url" "$client_user" "$url" "$client_user" > "$work/links.txt"
    install -m 0600 "$work/config.json" "$config_dir/clients/$client_user/client.json"
    install -m 0600 "$work/links.txt" "$config_dir/clients/$client_user/links.txt"
}

show_client_summary() {
    local -a links
    local account_dir=$config_dir/clients/$client_user
    mapfile -t links < "$account_dir/links.txt"
    printf '\n%s\n' '========================================' 'NaiveProxy is ready' '========================================'
    printf '\n%s\n  %s\n\n%s\n  %s\n' 'HTTPS link' "${links[0]}" 'QUIC link' "${links[1]}"
    printf '\n%-15s %s\n%-15s %s\n' 'Client config' "$account_dir/client.json" 'Saved links' "$account_dir/links.txt"
    if (( with_console )); then printf '%-15s %s\n' 'Console' 'sudo naivectl'; fi
    printf '\n%s\n' 'These links contain the proxy password. Store them securely.'
    printf '\n%s\n' 'Place your website files in /var/www/html, with index.html as the home page.'
}

detect_ssh_ports() {
    local socket_list='' listeners port
    local -a socket_ports=()
    listeners=$(ss -Hltnp) || return 1
    if systemctl is-active --quiet ssh.socket; then
        socket_list=$(systemctl show ssh.socket --property=Listen --value) || return 1
        mapfile -t socket_ports < <(
            awk '{for (i=1; i<NF; i++) if ($(i+1) == "(Stream)") {
                sub(/^.*:/, "", $i)
                if ($i ~ /^[0-9]+$/) print $i
            }}' <<< "$socket_list"
        )
        (( ${#socket_ports[@]} )) || return 1
    fi
    {
        awk '/"sshd"/ {sub(/^.*:/, "", $4); if ($4 ~ /^[0-9]+$/) print $4}' <<< "$listeners"
        for port in "${socket_ports[@]}"; do
            if ! awk -v port="$port" '$4 ~ (":" port "$") && /"(systemd|sshd)"/ {ok=1} END {exit !ok}' <<< "$listeners"; then
                return 1
            fi
            printf '%s\n' "$port"
        done
    } > "$work/ssh-ports"
    mapfile -t ssh_ports < <(sort -nu "$work/ssh-ports")
    (( ${#ssh_ports[@]} ))
}

on_console() {
    local pid=$$ parent name terminal verified=1
    [[ -z ${SSH_CONNECTION:-}${SSH_TTY:-} ]] || return 1
    # sudo may allocate a PTY even when its caller is on the physical or VPS console.
    while (( pid > 1 )); do
        read -r parent name terminal < <(ps -p "$pid" -o ppid=,comm=,tty=) || return 1
        [[ $name != sshd && $name != sshd-session ]] || return 1
        if [[ $terminal =~ ^(tty[0-9]+|ttyS[0-9]+|hvc[0-9]+|xvc[0-9]+|console)$ ]]; then verified=0; fi
        pid=$parent
    done
    return "$verified"
}

ssh_connections() {
    local port
    for port in "${ssh_ports[@]}"; do
        ss -Htnp state established "sport = :$port" || return 1
    done
}

current_ssh_ip() {
    local pid=$$ parent name connections address
    connections=$(ssh_connections) || return 1
    # sudo can strip SSH_CONNECTION. Find this session's server socket by ancestry.
    while (( pid > 1 )); do
        read -r parent name < <(ps -p "$pid" -o ppid=,comm=) || return 1
        if [[ $name == sshd || $name == sshd-session ]]; then
            address=$(awk -v pid="$pid" 'index($0, "pid=" pid ",") {
                peer=$4
                sub(/:[0-9]+$/, "", peer)
                gsub(/[][]/, "", peer)
                print peer
            }' <<< "$connections" | sort -u)
            if [[ $address =~ ^[0-9A-Fa-f:.]+$ ]]; then
                printf '%s\n' "${address#::ffff:}"
                return 0
            fi
        fi
        pid=$parent
    done
    return 1
}

foreign_rules() {
    local mode=$1 tables table save rules service
    for service in firewalld.service nftables.service netfilter-persistent.service; do
        if systemctl is-active --quiet "$service"; then return 0; fi
    done
    tables=$(nft list tables) || return 0
    while IFS= read -r table; do
        case "$table" in
            '') ;;
            'table inet naiveproxy') [[ $mode == debian && -f $firewall_file ]] || return 0 ;;
            'table inet f2b-table') [[ -f $jail ]] || return 0 ;;
            'table ip filter'|'table ip6 filter') [[ $mode == ufw-active ]] || return 0 ;;
            *) return 0 ;;
        esac
    done <<< "$tables"
    for save in iptables-save ip6tables-save iptables-legacy-save ip6tables-legacy-save; do
        if ! command -v "$save" >/dev/null; then continue; fi
        rules=$("$save") || return 0
        if [[ $mode == ufw-active ]]; then
            if awk '
                /^-A (INPUT|OUTPUT|FORWARD) / && $3 == "-j" && $4 ~ /^ufw-/ && NF == 4 {next}
                /^-A ufw-/ {next}
                /^:ufw-/ {next}
                /^-A |^:[^ ]+ - / {foreign=1}
                END {exit !foreign}
            ' <<< "$rules"; then return 0; fi
        elif awk '/^-A |^:[^ ]+ (DROP|REJECT|-) / {foreign=1} END {exit !foreign}' <<< "$rules"; then
            return 0
        fi
    done
    return 1
}

configure_ufw() {
    local status added rule mode=ufw-inactive
    local -a packages=()
    if ! command -v ufw >/dev/null; then packages+=(ufw); fi
    if ! command -v nft >/dev/null; then packages+=(nftables); fi
    if (( ${#packages[@]} )); then apt_install "${packages[@]}" || return 1; fi
    status=$(ufw status) || return 1
    added=$(ufw show added) || return 1
    if [[ $status == 'Status: active'* ]]; then mode=ufw-active; fi
    if foreign_rules "$mode"; then
        warn 'Another firewall or unrecognized packet filter rules are present. UFW was not changed.'
        return 1
    fi
    if [[ $status == 'Status: active'* ]]; then
        # A simple restriction on an unrelated port, such as a rate-limited SSH port, is safe to preserve.
        if awk '
            /^ufw (deny|reject|limit)( |$)/ {
                if (NF == 3 && $3 ~ /^[0-9]+\/(tcp|udp)$/ && $3 !~ /^(80\/tcp|443\/(tcp|udp))$/) next
                conflict=1
            }
            END {exit !conflict}
        ' <<< "$added"; then
            warn 'Existing UFW rules may conflict with the proxy ports. UFW was not changed.'
            return 1
        fi
    elif [[ $status == 'Status: inactive'* ]]; then
        for rule in before.rules before6.rules after.rules after6.rules before.init after.init; do
            if ! cmp -s "/usr/share/ufw/$rule" "/etc/ufw/$rule"; then
                warn 'Inactive UFW has custom startup rules or hooks. UFW was not changed.'
                return 1
            fi
        done
        while IFS= read -r rule; do
            case "$rule" in
                ''|'Added user rules'*|'(None)'|'ufw allow OpenSSH'|'ufw allow 22/tcp'|'ufw allow 80/tcp'|'ufw allow 443/tcp'|'ufw allow 443/udp') continue ;;
            esac
            warn 'Inactive UFW has rules that could affect SSH. UFW was not changed.'
            return 1
        done <<< "$added"
        # With IPv6 disabled in UFW, do not claim to protect a dual-stack VPS.
        if [[ -s /proc/net/if_inet6 ]] && ! awk -F= '$1 == "IPV6" && $2 == "yes" {ok=1} END {exit !ok}' /etc/default/ufw; then
            warn 'UFW IPv6 support is disabled on an IPv6-capable VPS. UFW was not changed.'
            return 1
        fi
        if ! ufw app info OpenSSH | awk '$0 == "  22/tcp" || $0 == "22/tcp" {ok=1} END {exit !ok}'; then
            warn 'The UFW OpenSSH profile is missing or does not allow TCP port 22. UFW was not activated.'
            return 1
        fi
        ufw allow OpenSSH || return 1
    else
        warn 'Could not determine whether UFW is active.'
        return 1
    fi
    for rule in 80/tcp 443/tcp 443/udp; do ufw allow "$rule" || return 1; done
    if [[ $status == 'Status: inactive'* ]]; then
        added=$(ufw show added) || return 1
        if ! awk '$0 == "ufw allow OpenSSH" {ok=1} END {exit !ok}' <<< "$added"; then
            warn 'Could not verify the OpenSSH allow rule. UFW was not activated.'
            return 1
        fi
        if ! ufw --force enable || ! status=$(ufw status) || [[ $status != 'Status: active'* ]]; then
            ufw --force disable || warn 'Could not restore UFW to its original inactive state. Check it from the VPS console.'
            return 1
        fi
    fi
    say 'UFW rules are active.'
}

configure_nft() {
    if ! on_console && ! current_ssh_ip >/dev/null; then
        warn 'Could not confirm the SSH connection for this run. nftables was not changed.'
        return 1
    fi
    if ! command -v nft >/dev/null; then apt_install nftables || return 1; fi
    if foreign_rules debian; then
        warn 'Another firewall or unrecognized packet filter rules are present. nftables was not changed.'
        return 1
    fi
    cat > "$work/firewall.nft" <<EOF
table inet naiveproxy {
    chain input {
        type filter hook input priority filter; policy drop;
        iifname "lo" accept
        ct state established,related accept
        meta l4proto { icmp, ipv6-icmp } accept
        udp sport 67 udp dport 68 accept
        udp sport 547 udp dport 546 accept
        tcp dport { 22, 80, 443 } accept
        udp dport 443 accept
    }
}
EOF
    if [[ -e $firewall_file || -e $firewall_unit ]]; then
        if cmp -s "$work/firewall.nft" "$firewall_file" && systemctl is-active --quiet naiveproxy-firewall.service; then
            say 'The NaiveProxy nftables firewall is already active.'
            return 0
        fi
        warn 'Existing NaiveProxy firewall files differ or the service is inactive. The firewall was not changed.'
        return 1
    fi
    nft --check --file "$work/firewall.nft" || return 1
    cat > "$work/firewall.service" <<EOF
[Unit]
Description=NaiveProxy nftables firewall
DefaultDependencies=no
Wants=network-pre.target
Before=network-pre.target shutdown.target
Conflicts=shutdown.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/sbin/nft --file $firewall_file
ExecStop=/usr/sbin/nft delete table inet naiveproxy

[Install]
WantedBy=multi-user.target
EOF
    if ! install -m 0600 "$work/firewall.nft" "$firewall_file" ||
        ! install -m 0644 "$work/firewall.service" "$firewall_unit" ||
        ! systemctl daemon-reload || ! systemctl enable --now naiveproxy-firewall.service; then
        systemctl disable --now naiveproxy-firewall.service >/dev/null 2>&1 || true
        rm -f -- "$firewall_file" "$firewall_unit"
        systemctl daemon-reload || true
        return 1
    fi
    say 'The NaiveProxy nftables firewall is active.'
}

configure_firewall() {
    if ! detect_ssh_ports; then
        warn 'Could not confirm the SSH listening ports. The firewall was not changed.'
        return 1
    fi
    if [[ ${#ssh_ports[@]} != 1 || ${ssh_ports[0]} != 22 ]]; then
        warn "Nonstandard SSH listening port detected (${ssh_ports[*]}). The firewall was not changed."
        return 1
    fi
    if [[ $os_id == ubuntu ]]; then configure_ufw; else configure_nft; fi
}

show_fail2ban_config() {
    printf '\nFail2ban SSH configuration (%s)\n' "$jail"
    awk '
        /^\[/ {sshd = ($0 == "[sshd]")}
        sshd && (/^\[sshd\]$/ || /^(enabled|backend|journalmatch|port|banaction|ignoreip|findtime|maxretry|bantime)[[:space:]]*=/)
    ' "$jail"
}

configure_fail2ban() {
    local address='' ports config _attempt
    local -a packages=(fail2ban python3-systemd)
    if ! detect_ssh_ports; then
        warn 'Could not confirm the SSH listening ports. Fail2ban was not changed.'
        return 1
    fi
    if ! on_console && ! address=$(current_ssh_ip); then
        warn 'Could not confirm the IP address of this SSH session. Fail2ban was not changed.'
        return 1
    fi
    if systemctl is-active --quiet fail2ban.service; then
        if [[ -f $jail ]] && fail2ban-client status sshd >/dev/null 2>&1; then
            say 'The Fail2ban SSH jail is already active.'
            show_fail2ban_config
            return 0
        fi
        warn 'Fail2ban is already managed on this VPS. Its configuration was not changed.'
        return 1
    fi
    if [[ -e /etc/fail2ban/jail.local ]] || compgen -G '/etc/fail2ban/jail.d/*.local' >/dev/null; then
        warn 'An existing local Fail2ban configuration was found. It was not changed.'
        return 1
    fi
    for config in /etc/fail2ban/jail.d/*.conf; do
        if [[ -e $config && $config != /etc/fail2ban/jail.d/defaults-debian.conf ]]; then
            warn 'An existing Fail2ban jail was found. Fail2ban was not changed.'
            return 1
        fi
    done
    if ! command -v fail2ban-client >/dev/null; then
        # Package installation must not start the stock jail before the SSH IP is exempted.
        systemctl mask --runtime fail2ban.service || return 1
        if ! command -v nft >/dev/null; then packages+=(nftables); fi
        if ! apt_install "${packages[@]}"; then
            systemctl unmask --runtime fail2ban.service || true
            return 1
        fi
        systemctl unmask --runtime fail2ban.service || return 1
    fi
    ports=$(IFS=,; printf '%s' "${ssh_ports[*]}")
    cat > "$work/sshd.local" <<EOF
[sshd]
enabled = true
backend = systemd
journalmatch = _SYSTEMD_UNIT=ssh.service + _COMM=sshd + _COMM=sshd-session
port = $ports
banaction = nftables-multiport
ignoreip = 127.0.0.0/8 ::1 $address
findtime = 10m
maxretry = 5
bantime = 10m
EOF
    if install -m 0644 "$work/sshd.local" "$jail" &&
        fail2ban-client --test >/dev/null &&
        systemctl enable --now fail2ban.service; then
        for _attempt in {1..10}; do
            if fail2ban-client status sshd >/dev/null 2>&1; then
                say 'Fail2ban is active for SSH.'
                show_fail2ban_config
                return 0
            fi
            sleep 0.5
        done
    fi
    systemctl disable --now fail2ban.service >/dev/null 2>&1 || true
    rm -f -- "$jail"
    return 1
}

begin_operation() {
    exec 9>/run/naiveproxy-install.lock
    flock -n 9 || die 'Another NaiveProxy installation is in progress.'
    work=$(mktemp -d)
    trap cleanup EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
    trap 'die "A required command failed at line $LINENO."' ERR
}

verify_server() {
    local deadline ready=0
    say 'Waiting for trusted TLS and checking the local proxy.'
    deadline=$(( SECONDS + 120 ))
    while (( SECONDS < deadline )); do
        if check_proxy; then ready=1; break; fi
        sleep 3
    done
    if (( ! ready )); then
        if (( update_pending )); then die 'The updated server did not pass its readiness check.'; fi
        die 'The proxy did not pass its readiness check. Check DNS and firewall rules, run journalctl -u naiveproxy.service, then rerun the installer.'
    fi
    if (( update_pending )); then
        rm -- "$backup"
        update_pending=0
        say "NaiveProxy server updated to $release."
    fi
    record_server_release

}

install_console() {
    if ! cmp -s -- "$work/naivectl" "$ctl"; then
        staged_binary=$(mktemp -- "$ctl.next.XXXXXXXX")
        install -m 0755 "$work/naivectl" "$staged_binary"
        mv -fT -- "$staged_binary" "$ctl"
        say 'Installed the new console binary.'
        staged_binary=
    fi
    "$ctl" --version
}

record_server_release() {
    staged_binary=$(mktemp "$config_dir/server-release.XXXXXXXX")
    printf '%s\n' "$release" > "$staged_binary"
    mv -fT -- "$staged_binary" "$config_dir/server-release"
    staged_binary=
}

check_component() {
    local component=$1 updating=1 tag digest archive_sha current latest state=current
    begin_operation
    case "$component" in
        tui)
            lookup_console
            current=$("$ctl" --version)
            current=${current#naivectl }
            latest=$tag
            if [[ $current != "$latest" && $(printf '%s\n' "$latest" "$current" | sort -V | tail -1) == "$latest" ]]; then state=available; fi
            ;;
        proxy)
            lookup_server
            latest=$release
            if [[ -s $config_dir/server-release ]]; then
                current=$(< "$config_dir/server-release")
                if [[ $current != "$latest" && $(printf '%s\n' "$latest" "$current" | sort -V | tail -1) == "$latest" ]]; then state=available; fi
            else
                # Older installs recorded no release tag. Compare the verified upstream executable.
                unpack_server
                if cmp -s -- "$work/caddy" "$binary"; then
                    record_server_release
                else
                    state=available
                fi
            fi
            ;;
        *) die 'Choose tui or proxy.' ;;
    esac
    printf 'RESULT %s %s\n' "$state" "$latest"
}

update_components() {
    local target=$1 domain password with_console=0 updating=1
    case "$target" in
        tui|all) with_console=1 ;;
        proxy) ;;
        *) die 'Choose tui, proxy, or all.' ;;
    esac
    begin_operation
    [[ -f $config_dir/domain ]] || die 'No naivectl-managed installation found.'
    if [[ $target == tui ]]; then
        refresh_link_labels
        stage_console
    else
        domain=$(< "$config_dir/domain")
        valid_domain "$domain" || die 'Invalid configured domain.'
        reuse_service
        verify_server
    fi
    if (( with_console )); then install_console; fi
    say 'Update check complete.'
}

main() {
    local os_id domain password with_console=1
    (( EUID == 0 )) || die 'Run this installer with sudo or as root.'
    if [[ $# == 2 && $1 == --check ]]; then
        check_component "$2"
        return
    fi
    if [[ $# == 2 && $1 == --update ]]; then
        update_components "$2"
        return
    fi
    local -a ssh_ports=()
    if (( $# )); then
        [[ $# == 1 && $1 == --proxy-only ]] || die 'Usage: bash install.sh [--proxy-only | --update tui|proxy|all]'
        with_console=0
    fi
    [[ $(uname -m) == x86_64 ]] || die 'This installer requires x86-64.'
    [[ -r /etc/os-release ]] || die 'Could not identify the operating system.'
    # shellcheck disable=SC1091
    source /etc/os-release
    os_id=${ID:-}
    case "$os_id:${VERSION_ID:-}" in
        ubuntu:24.04|ubuntu:26.04|debian:12|debian:13) ;;
        *) die 'Supported systems are Ubuntu 24.04/26.04 LTS and Debian 12/13.' ;;
    esac
    [[ -d /run/systemd/system ]] || die 'A running systemd instance is required.'
    printf 'Enter the proxy domain: '
    IFS= read -r domain || die 'A domain is required.'
    domain=${domain,,}
    valid_domain "$domain" || die 'Enter a public DNS name such as proxy.example.com.'
    timeout 15 getent ahosts "$domain" >/dev/null || die 'The domain did not resolve. Check its A or AAAA records.'
    begin_operation
    if [[ -f $config_dir/credentials ]]; then die 'Legacy installation detected. Back up your files and uninstall the old server before a fresh install.'; fi
    if [[ -f $config_dir/domain ]]; then reuse_service; else install_service; fi
    printf '\n%s\n' 'Inbound ports allowed by the firewall setup' \
        '  TCP 22       SSH' '  TCP 80, 443  HTTP and HTTPS' '  UDP 443      QUIC'
    if [[ $os_id == ubuntu ]]; then
        say 'Existing UFW rules and policy are kept.'
    fi
    if ask_yes 'Configure the firewall?'; then
        configure_firewall || warn 'The optional firewall setup did not complete.'
    fi
    if ask_yes 'Configure Fail2ban for SSH?'; then
        configure_fail2ban || warn 'The optional Fail2ban setup did not complete.'
    fi
    verify_server
    if (( with_console )); then install_console; fi
    show_client_summary
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
    main "$@"
fi
