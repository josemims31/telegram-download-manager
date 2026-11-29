# Telegram 下载管理器

**简体中文** · [English](README.en.md)

通过 Web 后台登录 Telegram 并下载当前账号有权访问的消息附件。默认监听 `127.0.0.1:10007`，后台支持简体中文和 English。

## 功能

| 功能 | 说明 |
|---|---|
| 从链接下载 | 支持公开消息、当前账号可访问的私有消息及论坛主题中的消息。每行一个链接，可勾选多个保存目录。 |
| 下载历史消息 | 从会话列表选择聊天，按消息条数、日期或起始消息 ID 下载附件。保存历史读取进度，重启后可继续。 |
| 下载队列 | 使用 SQLite 保存任务。可暂停、重试和删除任务。同一任务写入多个目录时，重试会跳过已完成的目标。失败或取消时清理未完成的临时文件。 |
| 保存目录 | 支持本地、SMB 和 WebDAV。文件直接写入本地或 SMB 目标。WebDAV 在本机暂存完整文件，再上传到目标目录。 |
| 文件管理 | 浏览各目标的实际目录，包括手动放入的文件。支持图片缩略图、多选、批量下载和确认后删除原文件。 |

下载完成的文件永久保留。Telegram 原消息被删除或队列记录被清除时，已保存的文件仍可使用。需要删除文件时，可以在文件管理中操作。

### Telegram 接口

使用自己的 API ID 和 API Hash，通过 Telegram 公开的 MTProto 用户接口登录、读历史和下载。使用一个工作线程和单路媒体连接，收到 `FLOOD_WAIT` 会记录等待时间，过期后再继续。跳过 Telegram 标记为禁止转发、阅后即焚或自毁的内容。不加入频道、不标记已读、不下载外部链接，也不绕过访问限制。Telegram 仍会根据其规则判断账号使用行为。

- [获取 Telegram API ID](https://core.telegram.org/api/obtaining_api_id)
- [Telegram API 使用条款](https://core.telegram.org/api/terms)
- [历史消息接口](https://core.telegram.org/method/messages.getHistory)
- [Telegram 文件与错误处理](https://core.telegram.org/api/files)

## 配置

将 [config.example.json](config.example.json) 保存为 `config.json`，替换管理密码。Linux 权限用 `chmod 600 config.json`，只给服务运行用户读。后台管理密码从 `webPassword` 读取，Telegram 登录会话保存在 `stateDir`。相对目录以配置文件所在目录为基准。

| 设置 | 含义 |
|---|---|
| `listen` | 默认 `127.0.0.1:10007`。在 HTTPS 反代后运行时建议仍监听回环，设 `secureCookies: true` 并保留原始 Host。 |
| `telegram` | 可预填 `apiID` 和 `apiHash`，也可启动后进入「设置 → Telegram API」填写，然后在「Telegram 账号」登录。 |
| `destinations` | 在配置文件初始化，也可在「设置 → 保存目录」添加、编辑或选择本机已有目录。添加任务时可勾选多个。已入队后请保持目标 ID 和路径一致。 |
| `localRoots` | 网页允许选择的本地根目录。留空时使用配置文件中的本地下载目录。 |
| `allowedClients` | 可选的客户端 CIDR 网段。配置后只允许这些网段访问后台。 |
| `updates` | `mode` 支持 `manual`、`check`、`install`。后两种每 24 小时检查一次。 |

保存目录示例

```json
[
  { "id": "local", "name": "本地", "type": "local", "path": "/srv/telegram-downloads" },
  { "id": "nas", "name": "NAS", "type": "smb", "path": "//nas/media/telegram", "username": "your-user", "password": "your-password" },
  { "id": "dav", "name": "WebDAV", "type": "webdav", "path": "https://dav.example.net/files/telegram/", "username": "your-user", "password": "your-password" }
]
```

SMB 使用原生签名连接，目标共享及子目录应已存在。WebDAV 需要目标已有目录和 `PROPFIND`、`PUT`、`MOVE` 权限，默认要求 HTTPS，不跟随重定向。只有明确配置该目标的 `allowPlainHTTP: true` 才使用 HTTP。WebDAV 上传从 `stateDir/staging` 读取临时文件，源文件下载成功后才开始上传。

网页保存的 API、目录和更新策略存放在权限为 0600 的 `stateDir/web-settings.json`。保存后会重新加载服务并恢复待处理任务。管理密码、监听地址、客户端网段和更新信任公钥由主配置文件维护。界面语言支持简体中文和 English，可在设置中切换。

## 启动

### 命令行

在项目目录使用 Go 1.27 或更新的补丁版本构建。

```sh
go build -trimpath -o tdm .
chmod 600 config.json
./tdm serve --config config.json
```

### systemctl

以下以专用系统用户 `tdm` 为例。使用单独的配置文件，将 `stateDir` 设为 `/var/lib/tdm`，本地目标用 `/srv/telegram-downloads`。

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

如需其他本地目标，给服务用户该目录权限，并在服务配置的 `ReadWritePaths` 中加入目标目录。查看日志用 `journalctl -u telegram-download-manager`。配置改动后用 `sudo systemctl restart telegram-download-manager` 重新加载。

## GitHub 更新

在「设置 → 软件更新」可以选择手动检查、每日自动检查或每日自动检查并安装。公开仓库的 Release 和附件可匿名读取，`updates.githubToken` 留空即可。使用私有仓库时，请在主配置文件中填写该仓库的只读 Contents 令牌。

本项目提供 Linux x86-64 签名安装包。已有安装可检查主配置文件的 `updates`，通常位于 `/etc/tdm/config.json`。示例配置已填写本项目的仓库和签名公钥。

```json
"updates": {
  "mode": "manual",
  "repository": "josemims31/telegram-download-manager",
  "publicKey": "dqBBeCTFk4hiH8kUYc/Bgfm609x0JGJmiils4NvmTpA="
}
```

首次配置公钥后，执行 `sudo systemctl restart telegram-download-manager` 加载配置。然后在网页中选择并保存「每日自动检查并安装」。从 v0.1.2 起，也可以点「立即检查」，再点「安装」更新到检测到的版本。安装时会校验签名、版本、架构、大小和哈希，然后重启服务。新版本未通过启动检查时会回退。

自行发布时使用 `vMAJOR.MINOR.PATCH` 标签，每个平台附上二进制、JSON 清单和 Ed25519 签名。例如 `tdm-linux-amd64`、`tdm-linux-amd64.json` 和 `tdm-linux-amd64.sig`。清单字段为 `Version`、`OS`、`Arch`、`SHA256`、`Size`，签名为清单原始字节的 Base64 编码 Ed25519 签名。可通过 `go build -ldflags="-X main.version=v0.1.2" -o tdm-linux-amd64 .` 设置与标签一致的版本。

## 预览

预览可用独立配置运行 `tdm serve --config preview.json --demo`。演示仅允许回环监听，使用本地生成的示例文件、聊天和队列。请在演示配置中将 `telegram.apiID` 设为 `0`，并将 `updates.repository` 留空。
