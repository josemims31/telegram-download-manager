# Telegram 下载管理器

**简体中文** · [English](README.en.md)

通过 Web 后台登录 Telegram 并下载当前账号有权访问的消息附件。服务默认监听 `0.0.0.0:10007`，后台支持简体中文和 English。

## 功能介绍

| 功能 | 说明 |
|---|---|
| 从链接下载 | 支持公开消息、当前账号可访问的私有消息及论坛主题中的消息。每行一个链接，可勾选多个保存目录。 |
| 下载历史消息 | 从会话列表选择聊天，按消息条数、日期或起始消息 ID 下载附件。保存历史读取进度，重启后可继续。 |
| 自动下载会话 | 在「Telegram 账号」中选择会话，或用公开用户名或链接添加账号可访问的会话。可多选保存目录及图片、视频、音频、其他文件类型。可选在所有目标保存成功后删除该条 Telegram 原消息，默认关闭。 |
| 下载队列 | 显示单任务下载速度、总下载速度和预计剩余时间。可暂停、重试和删除任务。同一任务写入多个目录时，重试会跳过已完成的目标。失败或取消时清理未完成的临时文件。 |
| 保存目录 | 支持本地、SMB 和 WebDAV。本地和 SMB 可按目录选择先暂存。WebDAV 在本机暂存完整文件，再上传到目标目录。 |
| 文件管理 | 浏览各目标的实际目录，包括手动放入的文件。支持图片缩略图、多选、批量下载和确认后删除原文件。 |

下载完成的文件永久保留。Telegram 原消息被删除或队列记录被清除时，已保存的文件仍可使用。需要删除文件时，可以在文件管理中操作。

### Telegram 接口

使用自己的 API ID 和 API Hash，通过 Telegram 公开的 MTProto 用户接口登录、读历史和下载。默认最多同时下载 5 个文件。每个文件从 1 路开始，根据实际传输速度逐级增加到最多 8 路。可在「设置 → 下载」调整上限，同一 Telegram 数据中心的文件并发也受服务器配置限制。收到 `FLOOD_WAIT` 会记录等待时间，过期后再继续。跳过 Telegram 标记为禁止转发、阅后即焚或自毁的内容。不加入频道、不标记已读、不下载外部链接，也不绕过访问限制。Telegram 仍会根据其规则判断账号使用行为。

- [获取 Telegram API ID](https://core.telegram.org/api/obtaining_api_id)
- [Telegram API 使用条款](https://core.telegram.org/api/terms)
- [历史消息接口](https://core.telegram.org/method/messages.getHistory)
- [Telegram 文件与错误处理](https://core.telegram.org/api/files)

## 安装

### 一键安装

```sh
installer=$(mktemp)
curl -fsSL https://raw.githubusercontent.com/josemims31/telegram-download-manager/refs/heads/main/install.sh -o "$installer" && sudo bash "$installer"
rm -f "$installer"
```

适用于 Linux x86-64 和 ARM64，需要 systemd、curl、OpenSSL 3 和 Python 3。脚本验证签名安装包，将项目安装到 `/opt/telegram-download-manager`，然后启动服务并设置开机自启。首次安装会显示自动生成的后台密码。已下载源码时，可在项目根目录直接执行 `sudo bash install.sh`。

安装后打开 `http://<服务器IP>:10007/`。

## 启动

### systemd 服务管理

服务名称为 `telegram-download-manager.service`。安装完成后，服务会自动启动并设为开机自启。

```sh
# 查看服务状态
sudo systemctl status telegram-download-manager

# 启动、停止、重启服务
sudo systemctl start telegram-download-manager
sudo systemctl stop telegram-download-manager
sudo systemctl restart telegram-download-manager

# 启用、取消开机自启
sudo systemctl enable telegram-download-manager
sudo systemctl disable telegram-download-manager

# 查看是否已启用开机自启
systemctl is-enabled telegram-download-manager

# 立即启动并设为开机自启
sudo systemctl enable --now telegram-download-manager

# 查看服务日志
sudo journalctl -u telegram-download-manager
```

### 前台运行

一键安装已提供可执行文件。如需在终端前台运行，先停止 systemd 服务，再用服务账号启动。

```sh
sudo systemctl stop telegram-download-manager
cd /opt/telegram-download-manager
sudo -u telegram-download-manager ./tdm serve
```

### 配置

一键安装会从 [配置模板](config/config.example.json) 创建 `config/config.json` 并生成后台密码。后台管理密码从 `webPassword` 读取，Telegram 登录会话保存在 `stateDir`。相对路径以 `config/` 为基准，配置文件权限为 0600。

| 设置 | 含义 |
|---|---|
| `listen` | 默认 `0.0.0.0:10007`，可修改监听地址和端口。在 HTTPS 反代后运行时，可设为 `127.0.0.1:10007`，并启用 `secureCookies: true`、保留原始 Host。 |
| `telegram` | 可预填 `apiID` 和 `apiHash`，也可启动后进入「设置 → Telegram API」填写，然后在「Telegram 账号」登录。 |
| `destinations` | 在配置文件初始化，也可在「设置 → 保存目录」添加、编辑或选择本机已有目录。添加任务时可勾选多个。已入队后请保持目标 ID 和路径一致。 |
| `downloadThreads` | 单文件下载线程上限，可设为 1、2、4 或 8。未配置时默认 8，可在「设置 → 下载」修改。 |
| `concurrentDownloads` | 同时下载文件数上限，支持 1 至 5，默认 5，可在「设置 → 下载」修改。 |
| `localRoots` | 网页允许选择的本地根目录。留空时使用配置文件中的本地下载目录。 |
| `allowedClients` | 可选的客户端 CIDR 网段。配置后只允许这些网段访问后台。 |
| `updates` | `mode` 支持 `manual`、`check`、`install`。后两种每 24 小时检查一次。 |

保存目录示例

```json
[
  { "id": "local", "name": "本地", "type": "local", "path": "../data/downloads" },
  { "id": "nas", "name": "NAS", "type": "smb", "path": "//nas/media/telegram", "username": "your-user", "password": "your-password" },
  { "id": "dav", "name": "WebDAV", "type": "webdav", "path": "https://dav.example.net/files/telegram/", "username": "your-user", "password": "your-password" }
]
```

SMB 使用原生签名连接，目标共享及子目录应已存在。WebDAV 需要目标已有目录和 `PROPFIND`、`PUT`、`MOVE` 权限，默认要求 HTTPS，不跟随重定向。只有明确配置该目标的 `allowPlainHTTP: true` 才使用 HTTP。WebDAV 会在下载完成后上传。

网页保存的 API、目录和更新策略存放在权限为 0600 的 `stateDir/web-settings.json`。保存后会重新加载服务并恢复待处理任务。管理密码、监听地址、客户端网段和更新信任公钥由主配置文件维护。界面语言支持简体中文和 English，可在设置中切换。

需要调整监听地址、端口或密码时，编辑 `/opt/telegram-download-manager/config/config.json` 后执行 `sudo systemctl restart telegram-download-manager`。

| 目录或文件 | 用途 |
|---|---|
| `src/` | GitHub 仓库中的应用源码及 Web 静态文件 |
| `config/` | 配置模板及本机配置 |
| `data/state/` | 数据库、Telegram 会话及软件更新 |
| `tmp/` | 等待写入目标的下载暂存文件 |
| `data/downloads/` | 默认的本地下载目录 |
| `/etc/systemd/system/telegram-download-manager.service` | 系统服务及开机启动入口 |

在「设置 → 保存目录 → 编辑」中，可以为本地目录和 SMB 单独开启「先暂存到本地」。系统已挂载的 NFS 可以作为本地目录使用。请先挂载再在后台添加。若直接编辑配置文件，可在该目录设 `requireNetworkMount: true`，挂载不可用时任务会报错。WebDAV 始终先暂存。配置文件可为目录设置 `stageBeforeSaving: true`。暂存文件放在安装目录的 `tmp/`，与 `data/`、`config/` 同级。文件写入所有目标后清理暂存。同名文件自动编号。目标写入失败时可以重试，程序会复用已完整下载的暂存文件。

已有安装可重跑安装命令，创建 `tmp/` 并授予服务写权限。网页更新只更新程序。

保存新增本地目录或修改本地路径时，后台会以服务身份测试写入。失败时会提示权限原因及相应的授权命令或 systemd 配置。

服务以专用系统用户运行。需要写入其他本地目录时，给服务用户相应权限，再通过 `systemctl edit telegram-download-manager` 为该目录添加 `ReadWritePaths`。

### 预览

预览可用独立配置运行 `tdm serve --config preview.json --demo`。演示仅允许回环监听，使用本地生成的示例文件、聊天和队列。请在演示配置中将 `telegram.apiID` 设为 `0`，并将 `updates.repository` 留空。

## 更新

在「设置 → 软件更新」可以选择手动检查、每日自动检查或每日自动检查并安装。公开仓库的 Release 和附件可匿名读取，`updates.githubToken` 留空即可。使用私有仓库时，请在主配置文件中填写该仓库的只读 Contents 令牌。

本项目提供 Linux x86-64 和 ARM64 签名安装包。安装脚本和网页更新会选择与当前机器匹配的架构。安装脚本和配置模板已经设置仓库与签名公钥，可在主配置文件的 `updates` 中查看。

```json
"updates": {
  "mode": "manual",
  "repository": "josemims31/telegram-download-manager",
  "publicKey": "dqBBeCTFk4hiH8kUYc/Bgfm609x0JGJmiils4NvmTpA="
}
```

首次配置公钥后，执行 `sudo systemctl restart telegram-download-manager` 加载配置。然后在网页中选择并保存「每日自动检查并安装」。也可以点「立即检查」，再点「安装」更新到检测到的版本。安装时会校验签名、版本、架构、大小和哈希，然后重启服务。新版本未通过启动检查时会回退。

## 卸载

```sh
sudo bash /opt/telegram-download-manager/install.sh uninstall
```

卸载会停止服务、取消开机自启，并删除服务文件和整个安装目录。目录内的配置、账号会话、数据库和本地下载文件都会删除。自行指定的外部保存目录独立保留。
