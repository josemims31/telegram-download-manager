#!/usr/bin/env bash
set -Eeuo pipefail
umask 077

project=/opt/telegram-download-manager
service=tdm.service
unit=/etc/systemd/system/$service
service_user=telegram-download-manager
receipt=$project/.installed
repository=josemims31/telegram-download-manager
public_key=dqBBeCTFk4hiH8kUYc/Bgfm609x0JGJmiils4NvmTpA=
usage='Usage: sudo bash install.sh [install [--lan] | uninstall]'

fail() {
    printf '%s\n' "$1" >&2
    exit 1
}

case "${1:-install}" in
    install)
        action=install
        [[ $# -le 1 || ( $# -eq 2 && $2 == --lan ) ]] || fail "$usage"
        ;;
    uninstall)
        action=uninstall
        [[ $# -eq 1 ]] || fail "$usage"
        ;;
    -h|--help) printf '%s\n' "$usage"; exit ;;
    *) fail "$usage" ;;
esac
enable_lan=${2:-}
[[ $EUID -eq 0 ]] || fail 'Run this script with sudo or as root.'
if [[ $action == install ]]; then
    [[ $(uname -s) == Linux ]] || fail 'This release requires Linux.'
    machine=$(uname -m)
    case "$machine" in
        x86_64|amd64) arch=amd64 ;;
        aarch64|arm64) arch=arm64 ;;
        *) fail "Unsupported Linux architecture: $machine. Available: x86-64 and ARM64." ;;
    esac
fi
for command in systemctl realpath findmnt flock; do
    command -v "$command" >/dev/null || fail "Required command: $command"
done

[[ $(realpath -m -- "$project") == "$project" && ! -L $project ]] || fail 'Unexpected installation path.'
if [[ -e $receipt ]]; then
    [[ -f $receipt && ! -L $receipt && $(stat -c '%u' "$receipt") == 0 &&
        $(cat "$receipt") == "$service" ]] || fail 'Unrecognized installation marker.'
elif [[ -e $project || -e $unit || -L $unit || -e $unit.d || -L $unit.d ]] ||
    [[ $action == install && $(systemctl show -p LoadState --value "$service" 2>/dev/null) != not-found ]]; then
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

for command in curl openssl python3; do
    command -v "$command" >/dev/null || fail "Required command: $command"
done
systemctl show -p Version --value >/dev/null
stage=$(mktemp -d "$project/.install.XXXXXXXX")
trap 'rm -rf -- "$stage"' EXIT
download() {
    local url=$1 output=$2 limit=$3
    shift 3
    curl --fail --silent --show-error --location --proto '=https' --proto-redir '=https' \
        --connect-timeout 15 --max-time 180 --max-filesize "$limit" "$@" --output "$output" "$url"
}

download "https://api.github.com/repos/$repository/releases/latest" "$stage/release.json" 1048576 \
    --header 'Accept: application/vnd.github+json' --header 'Cache-Control: no-cache' ||
    fail 'Could not check the latest GitHub release. Try again later.'
version=$(python3 -c 'import json, sys; print(json.load(sys.stdin)["tag_name"])' < "$stage/release.json") ||
    fail 'Could not read the latest GitHub release tag.'
[[ $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail 'The latest GitHub release tag is not a supported version.'

release="https://github.com/$repository/releases/download/$version"
asset="tdm-install-linux-$arch"
download "$release/$asset.json" "$stage/manifest.json" 16384
download "$release/$asset.sig" "$stage/signature.base64" 200
printf '%s' "MCowBQYDK2VwAyEA$public_key" | openssl base64 -d -A > "$stage/public.der"
openssl base64 -d -A -in "$stage/signature.base64" -out "$stage/signature"
openssl pkeyutl -verify -pubin -keyform DER -inkey "$stage/public.der" -rawin \
    -sigfile "$stage/signature" -in "$stage/manifest.json" >/dev/null
download "$release/$asset" "$stage/tdm" 134217728

source="https://raw.githubusercontent.com/$repository/$version"
download "$source/config/config.example.json" "$stage/config.example.json" 65536
config_file=$project/config/config.json
[[ ! -L $config_file ]] || fail 'The configuration file must not be a symbolic link.'
python3 - "$stage" "$version" "$arch" "$config_file" "$enable_lan" <<'PY'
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
if (manifest.get("Version"), manifest.get("OS"), manifest.get("Arch")) != (sys.argv[2], "linux", sys.argv[3]):
    sys.exit("Update manifest does not match the release or platform.")
if manifest.get("Size") != binary.stat().st_size or manifest.get("SHA256") != checksum.hexdigest():
    sys.exit("The release binary did not pass its size and SHA-256 checks.")
current = Path(sys.argv[4])
if not current.exists():
    config = json.loads((stage / "config.example.json").read_text(encoding="utf-8"))
    config["webPassword"] = secrets.token_urlsafe(24)
    (stage / "config.json").write_text(json.dumps(config, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
elif sys.argv[5] == "--lan":
    config = json.loads(current.read_text(encoding="utf-8"))
    listen_key = next((key for key in reversed(config) if key.lower() == "listen"), "listen")
    if config.get(listen_key) != "0.0.0.0:10007":
        config[listen_key] = "0.0.0.0:10007"
        updated = (json.dumps(config, ensure_ascii=False, indent=2) + "\n").encode("utf-8")
        if len(updated) > 65536:
            sys.exit("The updated configuration exceeds 64 KiB.")
        (stage / "config.lan.json").write_bytes(updated)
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
[[ ! -L $project/tmp ]] || fail 'The staging directory must not be a symbolic link.'
install -d -o "$service_user" -g "$service_user" -m 0700 "$project/tmp"
install -m 0644 "$stage/config.example.json" "$project/config/config.example.json"
first_install=0
if [[ ! -e $config_file ]]; then
    install -o "$service_user" -g "$service_user" -m 0600 "$stage/config.json" "$config_file"
    first_install=1
elif [[ -f $stage/config.lan.json ]]; then
    cp -p -- "$config_file" "$stage/config.previous.json"
    chown --reference="$config_file" "$stage/config.lan.json"
    chmod --reference="$config_file" "$stage/config.lan.json"
    mv -fT -- "$stage/config.lan.json" "$config_file"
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
ReadWritePaths=$project/data $project/tmp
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
start_failed() {
    if [[ -f $stage/config.previous.json ]]; then
        mv -fT -- "$stage/config.previous.json" "$config_file"
        systemctl restart "$service" || fail 'The previous configuration was restored, but the service could not restart.'
    fi
    fail "$1"
}
systemctl restart "$service" || start_failed 'The service could not restart. Use journalctl to inspect the service.'
if (( first_install )) || [[ $enable_lan == --lan ]]; then
    for attempt in {1..30}; do
        if status=$(curl --silent --noproxy '*' --max-time 1 --output /dev/null --write-out '%{http_code}' http://127.0.0.1:10007/health) &&
            [[ $status == 200 || $status == 403 ]]; then
            break
        fi
        (( attempt < 30 )) || start_failed 'The service health check failed. Use journalctl to inspect the service.'
        sleep 1
    done
fi
systemctl is-active --quiet "$service" || start_failed 'The service is inactive. Use journalctl to inspect the service.'
printf 'Telegram Download Manager %s is installed in %s.\n' "$version" "$project"
if (( first_install )) || [[ $enable_lan == --lan ]]; then
    printf 'Web dashboard: http://<server-ip>:10007/\n'
fi
if (( first_install )); then
    printf 'Admin password: '
    python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["webPassword"])' "$config_file"
fi
