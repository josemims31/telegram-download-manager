#!/usr/bin/env bash
set -Eeuo pipefail
umask 077

project=/opt/telegram-download-manager
service=telegram-download-manager.service
unit=/etc/systemd/system/$service
service_user=telegram-download-manager
receipt=$project/.installed
repository=josemims31/telegram-download-manager
version=v0.1.3
public_key=dqBBeCTFk4hiH8kUYc/Bgfm609x0JGJmiils4NvmTpA=

fail() {
    printf '%s\n' "$1" >&2
    exit 1
}

case "${1:-install}" in
    install|uninstall) action=${1:-install} ;;
    -h|--help) printf 'Usage: sudo bash install.sh [install|uninstall]\n'; exit ;;
    *) fail 'Usage: sudo bash install.sh [install|uninstall]' ;;
esac
[[ $# -le 1 ]] || fail 'Usage: sudo bash install.sh [install|uninstall]'
[[ $EUID -eq 0 ]] || fail 'Run this script with sudo or as root.'
for command in systemctl realpath findmnt flock; do
    command -v "$command" >/dev/null || fail "Required command: $command"
done

[[ $(realpath -m -- "$project") == "$project" && ! -L $project ]] || fail 'Unexpected installation path.'
if [[ -e $receipt ]]; then
    [[ -f $receipt && ! -L $receipt && $(stat -c '%u' "$receipt") == 0 &&
        $(cat "$receipt") == "$service" ]] || fail 'Unrecognized installation marker.'
elif [[ -e $project || -e $unit || -L $unit ]]; then
    fail 'An existing directory or service is outside the scope of this installer.'
elif [[ $action == uninstall ]]; then
    printf 'Telegram Download Manager is already uninstalled.\n'
    exit 0
else
    install -d -m 0755 "$project"
    printf '%s\n' "$service" > "$receipt"
fi

exec 9< "$project"
flock -n 9 || fail 'Another installation or removal is in progress.'
if [[ $action == uninstall ]]; then
    mounts=$(findmnt -rn -o TARGET)
    if grep -Eq "^$project(/|$)|^$unit\.d(/|$)" <<< "$mounts"; then
        fail "Unmount filesystems inside $project before uninstalling."
    fi
    if [[ -e $unit ]]; then
        systemctl disable --now "$service"
        [[ $(systemctl show -p ActiveState --value "$service") == inactive ]] || fail 'The service has not stopped.'
        rm -- "$unit"
    fi
    rm -rf --one-file-system -- "$unit.d"
    systemctl daemon-reload
    if [[ -f $project/.service-user ]]; then
        if getent passwd "$service_user" >/dev/null; then
            userdel "$service_user"
        fi
        if getent group "$service_user" >/dev/null; then
            groupdel "$service_user"
        fi
    fi
    cd /
    rm -rf --one-file-system -- "$project"
    printf 'Telegram Download Manager was uninstalled.\n'
    exit 0
fi

[[ $(uname -s) == Linux && $(uname -m) == x86_64 ]] || fail 'This release requires Linux x86-64.'
for command in curl openssl python3; do
    command -v "$command" >/dev/null || fail "Required command: $command"
done
systemctl show -p Version --value >/dev/null
stage=$(mktemp -d "$project/.install.XXXXXXXX")
trap 'rm -rf -- "$stage"' EXIT
download() {
    curl --fail --silent --show-error --location --proto '=https' --proto-redir '=https' \
        --connect-timeout 15 --max-time 180 --max-filesize "$3" --output "$2" "$1"
}

release="https://github.com/$repository/releases/download/$version"
download "$release/tdm-linux-amd64.json" "$stage/manifest.json" 16384
download "$release/tdm-linux-amd64.sig" "$stage/signature.base64" 200
printf '%s' "MCowBQYDK2VwAyEA$public_key" | openssl base64 -d -A > "$stage/public.der"
openssl base64 -d -A -in "$stage/signature.base64" -out "$stage/signature"
openssl pkeyutl -verify -pubin -keyform DER -inkey "$stage/public.der" -rawin \
    -sigfile "$stage/signature" -in "$stage/manifest.json" >/dev/null
download "$release/tdm-linux-amd64" "$stage/tdm" 134217728

source="https://raw.githubusercontent.com/$repository/$version"
download "$source/config/config.example.json" "$stage/config.example.json" 65536
python3 - "$stage" "$version" "$repository" "$public_key" <<'PY'
import hashlib
import json
import secrets
import sys
from pathlib import Path

stage = Path(sys.argv[1])
manifest = json.loads((stage / "manifest.json").read_text())
binary = stage / "tdm"
checksum = hashlib.sha256()
with binary.open("rb") as stream:
    for block in iter(lambda: stream.read(1024 * 1024), b""):
        checksum.update(block)
if (manifest.get("Version"), manifest.get("OS"), manifest.get("Arch")) != (sys.argv[2], "linux", "amd64"):
    sys.exit("Update manifest does not match the release or platform.")
if manifest.get("Size") != binary.stat().st_size or manifest.get("SHA256") != checksum.hexdigest():
    sys.exit("The release binary did not pass its size and SHA-256 checks.")
config = json.loads((stage / "config.example.json").read_text(encoding="utf-8"))
config["webPassword"] = secrets.token_urlsafe(24)
config["updates"] = {"mode": "manual", "repository": sys.argv[3], "publicKey": sys.argv[4]}
(stage / "config.json").write_text(json.dumps(config, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
PY

if [[ -f $project/.service-user ]]; then
    id "$service_user" >/dev/null
else
    if getent passwd "$service_user" >/dev/null || getent group "$service_user" >/dev/null; then
        fail "The system account $service_user already exists."
    fi
    useradd --system --user-group --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin "$service_user"
    touch "$project/.service-user"
fi

install -d -o root -g "$service_user" -m 0750 "$project/config"
install -d -o "$service_user" -g "$service_user" -m 0700 "$project/data"
install -m 0644 "$stage/config.example.json" "$project/config/config.example.json"
first_install=0
if [[ ! -e $project/config/config.json ]]; then
    install -o "$service_user" -g "$service_user" -m 0600 "$stage/config.json" "$project/config/config.json"
    first_install=1
fi
if [[ ! ${BASH_SOURCE[0]} -ef $project/install.sh ]]; then
    install -m 0755 "${BASH_SOURCE[0]}" "$project/install.sh"
fi
chmod 0755 "$stage/tdm"
mv -fT -- "$stage/tdm" "$project/tdm"

cat > "$stage/$service" <<EOF
[Unit]
Description=Telegram Download Manager
Wants=network-online.target
After=network-online.target

[Service]
Type=simple
User=$service_user
Group=$service_user
WorkingDirectory=$project
ExecStart=$project/tdm serve --config $project/config/config.json
ReadWritePaths=$project/data
UMask=0077
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=strict
ProtectHome=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictSUIDSGID=yes
Restart=on-failure
RestartSec=5
TimeoutStopSec=45

[Install]
WantedBy=multi-user.target
EOF
install -m 0644 "$stage/$service" "$unit"
systemctl daemon-reload
systemctl enable "$service"
systemctl restart "$service"
if (( first_install )); then
    for attempt in {1..30}; do
        if curl --fail --silent --noproxy '*' --max-time 1 http://127.0.0.1:10007/health >/dev/null; then
            break
        fi
        (( attempt < 30 )) || fail 'The service health check failed. Use journalctl to inspect the service.'
        sleep 1
    done
fi
systemctl is-active --quiet "$service"
printf 'Telegram Download Manager %s is installed in %s.\n' "$version" "$project"
if (( first_install )); then
    printf 'Web dashboard: http://127.0.0.1:10007/\nAdmin password: '
    python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["webPassword"])' "$project/config/config.json"
fi
