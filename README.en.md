# Telegram Download Manager

[简体中文](README.md) · **English**

Sign in to Telegram from the web dashboard and download message attachments your account can access. The service listens on `0.0.0.0:10007` by default. The dashboard supports Simplified Chinese and English.

## Features

| Feature | Description |
|---|---|
| Download from links | Paste one Telegram message link per line and choose one or more destinations. Your browser remembers your last submitted selection. Supports public messages, private messages your account can access, and messages in forum topics. |
| Download message history | Pick a chat and filter by message count, date, or starting message ID. History progress is saved so you can resume after restarting. |
| Automatic chat downloads | Under **Telegram account**, select a chat or add an accessible chat by its public username or link. Choose destinations and select images, videos, audio, or other files. Leave either selection empty to turn off automatic downloads. Re-enabling the rule starts with new messages. You can opt to delete each original message after saving to every destination. Deletion is off by default. |
| Download queue | See per-task download speed, total download speed, and a time-remaining countdown. Pause, retry, and remove tasks. Retries skip destinations that already succeeded. Failed and canceled downloads clean up incomplete temporary files. |
| Download destinations | Save to multiple local, SMB, or WebDAV folders. Local and SMB destinations can opt in to local staging. WebDAV uploads start once the complete file has been staged locally. |
| File manager | Browse the actual folders at each destination, including files you placed there yourself. View image thumbnails, select multiple files, download them in batches, and delete originals after confirmation. |

Completed downloads are kept indefinitely. Deleting a source message in Telegram or removing a queue entry leaves the saved file in place. Use the file manager to delete files when needed.

### Telegram access

Sign in with your own API ID and hash. The service uses Telegram's documented MTProto user API to read history and download attachments. By default, up to five files download at once. Each account shares one regular connection per data center across its downloads and can use one additional dedicated media connection for each file. Link downloads and automatic downloads support collaboration with up to two connections per participating account. Downloads continue over regular connections when dedicated media endpoints are unavailable. Telegram also controls how many files can download concurrently from each data center. The service waits when Telegram returns `FLOOD_WAIT` and skips content that Telegram marks as protected, view-once, or self-destructing. Telegram's terms apply to account activity.

- [Get a Telegram API ID](https://core.telegram.org/api/obtaining_api_id)
- [Telegram API terms](https://core.telegram.org/api/terms)
- [Message history API](https://core.telegram.org/method/messages.getHistory)
- [Telegram file downloads and errors](https://core.telegram.org/api/files)

## Installation

### One-command installation

```sh
(
  installer=$(mktemp) || exit 1
  trap 'rm -f -- "$installer"' EXIT
  curl -fsSL https://raw.githubusercontent.com/josemims31/telegram-download-manager/main/install.sh -o "$installer" &&
  sudo bash "$installer"
)
```

The installer supports Linux x86-64 and ARM64 and requires systemd, curl, OpenSSL 3, and Python 3. It verifies the signed release, installs it in `/opt/telegram-download-manager`, starts the service, and enables it at boot. The first installation prints the generated admin password. From a source checkout you can run `sudo bash install.sh`.

After installation, open `http://<server-ip>:10007/`.

## Startup

### Manage the systemd service

The service is named `tdm.service`. The installer starts it and enables startup at boot.

```sh
# View service status
sudo systemctl status tdm

# Start, stop, or restart the service
sudo systemctl start tdm
sudo systemctl stop tdm
sudo systemctl restart tdm

# Enable or disable startup at boot
sudo systemctl enable tdm
sudo systemctl disable tdm

# Check whether startup at boot is enabled
systemctl is-enabled tdm

# Start now and enable startup at boot
sudo systemctl enable --now tdm

# View service logs
sudo journalctl -u tdm
```

### Run in the foreground

The installer provides the executable. To run it in the foreground, stop the systemd service first and start it as the service user.

```sh
sudo systemctl stop tdm
cd /opt/telegram-download-manager
sudo -u telegram-download-manager ./tdm serve
```

### Configuration

On a fresh installation, the installer copies settings from the [configuration template](config/config.example.json) into `config/config.json` and generates only the `webPassword` value. A regular upgrade preserves the existing configuration. The Telegram sign-in session is stored in `stateDir`. Relative paths are resolved from `config/`. Keep the configuration file at mode 0600.

| Setting | Description |
|---|---|
| `listen` | Defaults to `0.0.0.0:10007`. You can change the address and port. Behind an HTTPS reverse proxy, you can use `127.0.0.1:10007`, set `secureCookies: true`, and forward the original Host header. |
| `telegram` | Use `"12345678"` or `12345678` for `apiID` and a string for `apiHash`. You can also enter both under **Settings → Telegram API**, then sign in under **Telegram account**. |
| `destinations` | Set initial destinations here or manage them under **Settings → Download destinations**. Keep destination IDs and paths stable after adding tasks to the queue. |
| `concurrentDownloads` | Max files downloaded simultaneously, from 1 to 5. Defaults to 5. Also available under **Settings → Download**. |
| `allowedClients` | Optional list of CIDR ranges allowed to access the dashboard. |
| `trustedProxies` | Sources allowed to supply `X-Forwarded-For` and `X-Forwarded-Proto`. Fresh installations trust `127.0.0.1/32`, `10.0.0.0/8`, `172.16.0.0/12`, and `192.168.0.0/16`. |

Example destination list

```json
[
  { "id": "local", "name": "Local", "type": "local", "path": "../data/downloads" },
  { "id": "nas", "name": "NAS", "type": "smb", "path": "//nas/media/telegram", "username": "your-user", "password": "your-password" },
  { "id": "dav", "name": "WebDAV", "type": "webdav", "path": "https://dav.example.net/files/telegram/", "username": "your-user", "password": "your-password" }
]
```

For SMB, create the share and target folder first. For WebDAV, create the target directory and grant `PROPFIND`, `PUT`, and `MOVE` permissions. WebDAV uses HTTPS by default and rejects redirects. Enable `allowPlainHTTP: true` for a specific destination when it requires HTTP. WebDAV uploads begin after the download finishes.

Telegram API credentials, destinations, and download settings saved in the dashboard are written to `stateDir/web-settings.json` with mode 0600. Saving settings reloads them and resumes pending tasks. Set the admin password, bind address, and allowed network ranges in the main configuration file. To switch languages, open **Settings → Language**.

To change the listen address, port, or password, edit `/opt/telegram-download-manager/config/config.json` and run `sudo systemctl restart tdm`.

| Path | Purpose |
|---|---|
| `src/` | Application source and web assets in the GitHub repository |
| `config/` | Configuration template and instance configuration |
| `data/state/` | Database, Telegram session, and dashboard settings |
| `tmp/` | Local staging files for pending transfers |
| `data/downloads/` | Default local download destination |
| `/etc/systemd/system/tdm.service` | System service and boot entry |

Under **Settings → Download destinations → Edit**, enter the final save path and enable **Use local disk cache** for individual local or SMB destinations as needed. Mount the NFS share before adding it as a local destination in the dashboard. For file-based configuration, set `requireNetworkMount: true` to fail downloads when the network mount is unavailable. WebDAV always uses the cache. In the config file, use `stageBeforeSaving: true` on a destination. The cache uses `tmp/` in the installation directory beside `data/` and `config/`. The service removes cached files after all destinations are saved and numbers duplicate file names. If a destination write fails, retrying can reuse the complete cached file.

Enter the absolute path of an existing directory on the server when adding or editing a local destination. The dashboard tests write access as the service account. If the test fails, it shows the reason and relevant permission commands or systemd settings.

The service uses a dedicated system account. To write to another local destination, grant that account access and add the path to `ReadWritePaths` with `systemctl edit tdm`.

### Preview

Run `tdm serve --config preview.json --demo` with a separate configuration file to preview the dashboard on loopback. The demo provides local sample files, chats, and tasks. Set `telegram.apiID` to `0` in the demo configuration.

## Updates

Rerun the [installation command](#one-command-installation) in the server terminal to update. Each run checks GitHub for the latest stable release, verifies the signed package for the machine, replaces the executable, and restarts `tdm`. It preserves the existing configuration, Telegram sign-in sessions, and downloads.

Run `/opt/telegram-download-manager/tdm version` to confirm the installed version.

## Uninstall

```sh
sudo bash /opt/telegram-download-manager/install.sh uninstall
```

Uninstalling stops the service, disables it at boot, and removes the unit and installation directory. This deletes configuration, sessions, the database, and downloads stored in the directory. External destinations remain available separately.
