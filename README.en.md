# Telegram Download Manager

[简体中文](README.md) · **English**

Sign in to Telegram from the web dashboard and download message attachments your account can access. The service listens on `0.0.0.0:10007` by default. The dashboard supports Simplified Chinese and English.

## Features

| Feature | Description |
|---|---|
| Download from links | Paste one Telegram message link per line and choose one or more destinations. Supports public messages, private messages your account can access, and messages in forum topics. |
| Download message history | Pick a chat and filter by message count, date, or starting message ID. History progress is saved so you can resume after restarting. |
| Automatic chat downloads | Under **Telegram account**, select a chat or add an accessible chat by its public username or link. Choose one or more destinations and select images, videos, audio, or other files. You can opt to delete each original message after saving to every destination. Deletion is off by default. |
| Download queue | See per-task download speed, total download speed, and a time-remaining countdown. Pause, retry, and remove tasks. Retries skip destinations that already succeeded. Failed and canceled downloads clean up incomplete temporary files. |
| Download destinations | Save to multiple local, SMB, or WebDAV folders. Local and SMB destinations can opt in to local staging. WebDAV uploads start once the complete file has been staged locally. |
| File manager | Browse the actual folders at each destination, including files you placed there yourself. View image thumbnails, select multiple files, download them in batches, and delete originals after confirmation. |

Completed downloads are kept indefinitely. Deleting a source message in Telegram or removing a queue entry leaves the saved file in place. Use the file manager to delete files when needed.

### Telegram access

Sign in with your own API ID and hash. The service uses Telegram's documented MTProto user API to read history and download attachments. By default, up to five files download at once. Each file starts on one connection and scales up to eight based on throughput. You can adjust both limits under **Settings → Download**. Downloads from the same Telegram data center also follow server-configured concurrency limits. It waits when Telegram returns `FLOOD_WAIT` and skips content that Telegram marks as protected, view-once, or self-destructing. Telegram's terms apply to account activity.

- [Get a Telegram API ID](https://core.telegram.org/api/obtaining_api_id)
- [Telegram API terms](https://core.telegram.org/api/terms)
- [Message history API](https://core.telegram.org/method/messages.getHistory)
- [Telegram file downloads and errors](https://core.telegram.org/api/files)

## Installation

### One-command installation

```sh
installer=$(mktemp)
curl -fsSL https://raw.githubusercontent.com/josemims31/telegram-download-manager/refs/heads/main/install.sh -o "$installer" && sudo bash "$installer"
rm -f "$installer"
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

The installer creates `config/config.json` from the [configuration template](config/config.example.json) and generates an admin password. The password comes from `webPassword`. The Telegram sign-in session is stored in `stateDir`. Relative paths are resolved from `config/`. Keep the configuration file at mode 0600.

| Setting | Description |
|---|---|
| `listen` | Defaults to `0.0.0.0:10007`. You can change the address and port. Behind an HTTPS reverse proxy, you can use `127.0.0.1:10007`, set `secureCookies: true`, and forward the original Host header. |
| `telegram` | Use `"12345678"` or `12345678` for `apiID` and a string for `apiHash`. You can also enter both under **Settings → Telegram API**, then sign in under **Telegram account**. |
| `destinations` | Set initial destinations here or manage them under **Settings → Download destinations**. Keep destination IDs and paths stable after adding tasks to the queue. |
| `downloadThreads` | Max download connections per file. Supports 1, 2, 4, or 8 and defaults to 8 when unset. Also available under **Settings → Download**. |
| `concurrentDownloads` | Max files downloaded simultaneously, from 1 to 5. Defaults to 5. Also available under **Settings → Download**. |
| `localRoots` | Local roots available in the web folder picker. When empty, the picker uses the configured local download directories. |
| `allowedClients` | Optional list of CIDR ranges allowed to access the dashboard. |
| `updates` | Modes are `manual`, `check`, and `install`. The two automatic modes check every 24 hours. |

Example destination list

```json
[
  { "id": "local", "name": "Local", "type": "local", "path": "../data/downloads" },
  { "id": "nas", "name": "NAS", "type": "smb", "path": "//nas/media/telegram", "username": "your-user", "password": "your-password" },
  { "id": "dav", "name": "WebDAV", "type": "webdav", "path": "https://dav.example.net/files/telegram/", "username": "your-user", "password": "your-password" }
]
```

For SMB, create the share and target folder first. For WebDAV, create the target directory and grant `PROPFIND`, `PUT`, and `MOVE` permissions. WebDAV uses HTTPS by default and rejects redirects. Enable `allowPlainHTTP: true` for a specific destination when it requires HTTP. WebDAV uploads begin after the download finishes.

Telegram API credentials, destinations, and update policy saved in the dashboard are written to `stateDir/web-settings.json` with mode 0600. Saving settings reloads the service and resumes pending tasks. Manage the admin password, bind address, allowed network ranges, and update signing public key in the main configuration file. To switch languages, open **Settings → Language**.

To change the listen address, port, or password, edit `/opt/telegram-download-manager/config/config.json` and run `sudo systemctl restart tdm`.

| Path | Purpose |
|---|---|
| `src/` | Application source and web assets in the GitHub repository |
| `config/` | Configuration template and instance configuration |
| `data/state/` | Database, Telegram session, and application updates |
| `tmp/` | Local staging files for pending transfers |
| `data/downloads/` | Default local download destination |
| `/etc/systemd/system/tdm.service` | System service and boot entry |

Under **Settings → Download destinations → Edit**, enable **Stage locally before saving** for individual local or SMB destinations. Mount the NFS share before adding it as a local destination in the dashboard. For file-based configuration, set `requireNetworkMount: true` to fail downloads when the network mount is unavailable. WebDAV always stages locally. In the config file, use `stageBeforeSaving: true` on a destination. Staging files go in `tmp/` beside `data/` and `config/`. The service removes them after all destinations are saved and numbers duplicate file names. If a destination write fails, retrying can reuse the complete staged file.

For existing installations, rerun the install command to create `tmp/` and grant the service write access. The web updater updates the executable.

When you add a local destination or change its path, the dashboard tests write access as the service account. If the test fails, it shows the reason and relevant permission commands or systemd settings.

The service uses a dedicated system account. To write to another local destination, grant that account access and add the path to `ReadWritePaths` with `systemctl edit tdm`.

### Preview

Run `tdm serve --config preview.json --demo` with a separate configuration file to preview the dashboard on loopback. The demo provides local sample files, chats, and tasks. Set `telegram.apiID` to `0` and leave `updates.repository` empty in the demo configuration.

## Updates

Open **Settings → Software updates** for manual checks, daily checks, or daily checks with automatic installation. Public GitHub releases and assets are readable anonymously, so leave `updates.githubToken` blank. For a private repository, set a token with read-only Contents permission on that repository.

Signed builds are available for Linux x86-64 and ARM64. The installer and web updater select the build for the current machine. The installer and the configuration template set the repository and signing public key. See the `updates` block in the main configuration file.

```json
"updates": {
  "mode": "manual",
  "repository": "josemims31/telegram-download-manager",
  "publicKey": "dqBBeCTFk4hiH8kUYc/Bgfm609x0JGJmiils4NvmTpA="
}
```

After adding the signing public key, run `sudo systemctl restart tdm` to load it. Then select and save **Check and install daily** in the dashboard. You can also select **Check now** and install the version it finds. Installation verifies the signature, version, architecture, size, and hash before restarting the service. If the new version fails its startup checks, the service rolls back.

If you originally installed v0.1.15 or earlier with the installer, run the [installation command](#one-command-installation) once to refresh the launcher. You can then continue updating from the dashboard. Rerunning the installer preserves your configuration, sign-in sessions, and downloads.

## Uninstall

```sh
sudo bash /opt/telegram-download-manager/install.sh uninstall
```

Uninstalling stops the service, disables it at boot, and removes the unit and installation directory. This deletes configuration, sessions, the database, and downloads stored in the directory. External destinations remain available separately.
