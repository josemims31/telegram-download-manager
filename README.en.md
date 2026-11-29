# Telegram Download Manager

[简体中文](README.md) · **English**

Sign in to Telegram from the web dashboard and download message attachments your account can access. The service listens on `127.0.0.1:10007` by default. The dashboard supports Simplified Chinese and English.

## Features

| Feature | Description |
|---|---|
| Download from links | Paste one Telegram message link per line and choose one or more destinations. Supports public messages, private messages your account can access, and messages in forum topics. |
| Download message history | Pick a chat and filter by message count, date, or starting message ID. History progress is saved so you can resume after restarting. |
| Download queue | Pause, retry, and remove tasks stored in SQLite. Retries skip destinations that already succeeded. Failed and canceled downloads clean up incomplete temporary files. |
| Download destinations | Save to multiple local, SMB, or WebDAV folders. Local and SMB writes go directly to the destination. WebDAV uploads start once the complete file has been staged locally. |
| File manager | Browse the actual folders at each destination, including files you placed there yourself. View image thumbnails, select multiple files, download them in batches, and delete originals after confirmation. |

Completed downloads are kept indefinitely. Deleting a source message in Telegram or removing a queue entry leaves the saved file in place. Use the file manager to delete files when needed.

### Telegram access

Sign in with your own API ID and hash. The service uses Telegram's documented MTProto user API to read history and download attachments. It uses one worker and one media connection, waits when Telegram returns `FLOOD_WAIT`, and skips content that Telegram marks as protected, view-once, or self-destructing. Telegram's terms apply to account activity.

- [Get a Telegram API ID](https://core.telegram.org/api/obtaining_api_id)
- [Telegram API terms](https://core.telegram.org/api/terms)
- [Message history API](https://core.telegram.org/method/messages.getHistory)
- [Telegram file downloads and errors](https://core.telegram.org/api/files)

## Configuration

Copy [config.example.json](config.example.json) to `config.json` and replace the admin password. On Linux, use `chmod 600 config.json` and make the service user its owner. The admin password comes from `webPassword`. The Telegram sign-in session is stored in `stateDir`. Relative paths are resolved from the configuration file's directory.

| Setting | Description |
|---|---|
| `listen` | Defaults to `127.0.0.1:10007`. When running behind an HTTPS reverse proxy, keep the loopback listener, set `secureCookies: true`, and forward the original Host header. |
| `telegram` | Set `apiID` and `apiHash` here or under **Settings → Telegram API**, then sign in under **Telegram account**. |
| `destinations` | Set initial destinations here or manage them under **Settings → Download destinations**. Keep destination IDs and paths stable after adding tasks to the queue. |
| `localRoots` | Local roots available in the web folder picker. When empty, the picker uses the configured local download directories. |
| `allowedClients` | Optional list of CIDR ranges allowed to access the dashboard. |
| `updates` | Modes are `manual`, `check`, and `install`. The two automatic modes check every 24 hours. |

Example destination list

```json
[
  { "id": "local", "name": "Local", "type": "local", "path": "/srv/telegram-downloads" },
  { "id": "nas", "name": "NAS", "type": "smb", "path": "//nas/media/telegram", "username": "your-user", "password": "your-password" },
  { "id": "dav", "name": "WebDAV", "type": "webdav", "path": "https://dav.example.net/files/telegram/", "username": "your-user", "password": "your-password" }
]
```

For SMB, create the share and target folder first. For WebDAV, create the target directory and grant `PROPFIND`, `PUT`, and `MOVE` permissions. WebDAV uses HTTPS by default and rejects redirects. Enable `allowPlainHTTP: true` for a specific destination when it requires HTTP. Local WebDAV staging files are stored under `stateDir/staging`.

Telegram API credentials, destinations, and update policy saved in the dashboard are written to `stateDir/web-settings.json` with mode 0600. Saving settings reloads the service and resumes pending tasks. Manage the admin password, bind address, allowed network ranges, and update signing public key in the main configuration file. To switch languages, open **Settings → Language**.

## Run the service

### Command line

Build from the repository directory with Go 1.27 or a newer patch release.

```sh
go build -trimpath -o tdm .
chmod 600 config.json
./tdm serve --config config.json
```

### systemctl

This example uses a dedicated `tdm` system user. Set `stateDir` to `/var/lib/tdm` and use `/srv/telegram-downloads` as the local download destination in `config.json`.

```sh
sudo useradd --system --home-dir /var/lib/tdm --shell /usr/sbin/nologin tdm
sudo install -m 0755 tdm /usr/local/bin/tdm
sudo install -d -o root -g tdm -m 0750 /etc/tdm
sudo install -o tdm -g tdm -m 0600 config.json /etc/tdm/config.json
sudo install -d -o tdm -g tdm -m 0750 /srv/telegram-downloads
sudo install -m 0644 deploy/telegram-download-manager.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now telegram-download-manager
sudo systemctl status telegram-download-manager
```

For other local destinations, grant the service user access and add the directories to `ReadWritePaths` in the service unit. View logs with `journalctl -u telegram-download-manager`. Restart with `sudo systemctl restart telegram-download-manager` after editing the main configuration.

## GitHub updates

Open **Settings → Software updates** for manual checks, daily checks, or daily checks with automatic installation. Public GitHub releases and assets are readable anonymously, so leave `updates.githubToken` blank. For a private repository, set a token with read-only Contents permission on that repository.

Signed builds are available for Linux x86-64. For an existing installation, check the `updates` block in the main configuration file, normally `/etc/tdm/config.json`. The example configuration includes this repository and its signing public key.

```json
"updates": {
  "mode": "manual",
  "repository": "josemims31/telegram-download-manager",
  "publicKey": "dqBBeCTFk4hiH8kUYc/Bgfm609x0JGJmiils4NvmTpA="
}
```

After adding the signing public key, run `sudo systemctl restart telegram-download-manager` to load it. Then select and save **Check and install daily** in the dashboard. Starting with v0.1.2, you can also select **Check now** and install the version it finds. Installation verifies the signature, version, architecture, size, and hash before restarting the service. If the new version fails its startup checks, the service rolls back.

To publish your own release, tag it `vMAJOR.MINOR.PATCH` and attach a binary, JSON manifest, and Ed25519 signature for each platform. For Linux x86-64, use `tdm-linux-amd64`, `tdm-linux-amd64.json`, and `tdm-linux-amd64.sig`. The manifest contains `Version`, `OS`, `Arch`, `SHA256`, and `Size`. The signature is the Base64-encoded Ed25519 signature of the raw manifest bytes. Set the build version to match the tag with `go build -ldflags="-X main.version=v0.1.2" -o tdm-linux-amd64 .`.

## Preview

Run `tdm serve --config preview.json --demo` with a separate configuration file to preview the dashboard on loopback. The demo provides local sample files, chats, and tasks. Set `telegram.apiID` to `0` and leave `updates.repository` empty in the demo configuration.
