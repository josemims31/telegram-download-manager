'use strict';

const english = {
    'Telegram 下载管理器': 'Telegram Download Manager', '管理密码': 'Admin password', '登录': 'Sign in',
    '主导航': 'Main navigation', '下载队列': 'Download queue', '链接下载': 'Link downloads',
    '从 Telegram 链接下载': 'Download from Telegram links', '历史消息': 'Message history',
    '文件管理': 'File manager', 'Telegram 账号': 'Telegram account', '设置': 'Settings',
    '退出后台': 'Sign out', '演示环境': 'Demo', '任务状态': 'Task status', '全部': 'All',
    '活动': 'Active', '已完成': 'Completed', '失败': 'Failed', '添加链接': 'Add links',
    'Telegram 消息链接': 'Telegram message links', '保存目录': 'Download destinations',
    'https://t.me/channel/123\n每行一条，支持已加入的私有频道': 'https://t.me/channel/123\nOne link per line. Private channels require access.',
    '加入下载队列': 'Add to queue', '聊天或频道': 'Chat or channel',
    '@公开用户名，或从会话列表选择': '@public_username or select a chat', '读取会话': 'Choose chat',
    '下载方式': 'History mode', '继续向更早查找': 'Continue with older messages', '下载新增消息': 'Download newer messages',
    '指定范围或重新查看': 'Specific range or rescan', '最多读取消息数': 'Maximum messages to read',
    '0 为全部': '0 means all messages', '起始日期': 'Start date', '结束日期（不含）': 'End date (exclusive)',
    '从这条消息之前开始': 'Start before this message ID', '可留空': 'Optional', '下载历史消息': 'Download message history',
    '选择聊天': 'Choose a chat', '查找聊天': 'Find a chat', '按名称或 ID 搜索': 'Search by name or ID',
    '{name}（迁移前）': '{name} (before migration)',
    '没有匹配的聊天': 'No matching chats', '关闭': 'Close', '上一级目录': 'Parent folder',
    '多选': 'Select multiple', '刷新': 'Refresh', '名称': 'Name', '修改时间': 'Modified',
    '大小': 'Size', '操作': 'Actions', '下载': 'Download', '删除': 'Delete', '删除文件': 'Delete files',
    '取消': 'Cancel', '设置 Telegram API': 'Set up Telegram API', '继续': 'Continue',
    '重新开始': 'Start again', '退出 Telegram 账号': 'Sign out of Telegram', '语言': 'Language',
    '界面语言': 'Interface language', '获取自己的 Telegram API ID 和 Hash': 'Get your own Telegram API ID and hash',
    '保存 API 设置': 'Save API settings', '添加本地、SMB 或 WebDAV 目录。创建任务时可勾选多个。': 'Add local, SMB or WebDAV destinations. Each task can use several.',
    '添加目录': 'Add destination', '保存目录设置': 'Save destinations',
    '先暂存到本地': 'Stage locally before saving', 'WebDAV 下载会先暂存到本地。': 'WebDAV downloads are staged locally before uploading.', '选择本地目录': 'Choose a local folder',
    '使用此目录': 'Use this folder', '软件更新': 'Software updates', '当前版本': 'Current version', '更新方式': 'Update mode',
    '检查策略': 'Update policy', '手动检查': 'Manual checks', '每日自动检查': 'Check daily',
    '每日自动检查并安装': 'Check and install daily', '立即检查': 'Check now', '保存更新设置': 'Save update settings',
    '本地': 'Local', 'Telegram 未登录': 'Telegram signed out', '{name} 已登录': '{name} is signed in',
    '正在重新连接 Telegram。': 'Reconnecting to Telegram.', '请先填写 Telegram API ID 和 API Hash，然后登录 Telegram。': 'Enter your Telegram API ID and hash, then sign in to Telegram.',
    '输入 Telegram 发送的验证码。': 'Enter the code sent by Telegram.',
    '此账号已启用两步验证，请输入 Telegram 密码。': 'Two-step verification is on. Enter your Telegram password.',
    '用你的 Telegram 账号登录。': 'Sign in with your Telegram account.', '带国家码的手机号': 'Phone number with country code',
    '验证码': 'Verification code', 'Telegram 两步验证密码': 'Telegram two-step password', '发送验证码': 'Send code',
    '密码提示：{hint}': 'Password hint: {hint}',
    '这里还没有任务': 'No tasks yet', 'Telegram 文件': 'Telegram file', '等待中': 'Waiting', '进行中': 'In progress',
    '已暂停': 'Paused', '已取消': 'Canceled', '正在下载': 'Downloading', '正在保存': 'Saving', '暂停': 'Pause',
    '总下载速度': 'Total download speed', '速度 {speed} · 剩余 {time}': 'Speed {speed} · Remaining {time}',
    '单文件下载线程上限': 'Max download connections per file', '保存下载设置': 'Save download settings',
    '同时下载文件数': 'Concurrent file downloads',
    '单文件下载线程上限须为 1、2、4 或 8': 'Choose a maximum of 1, 2, 4, or 8 connections per file.',
    '同时下载文件数须为 1 至 5': 'Choose 1 to 5 concurrent file downloads.',
    '重试': 'Retry', '删除任务': 'Remove task', '已读取 {count} 条消息，找到 {found} 个附件': 'Read {count} messages and found {found} attachments',
    '正在读取目录…': 'Reading folder…', '此目录为空': 'This folder is empty', '共 {count} 项': '{count} items',
    '已选中 {count} 项': '{count} selected', '{name} 的操作': 'Actions for {name}',
    '批量下载（{count}）': 'Download {count}', '批量删除（{count}）': 'Delete {count}',
    '删除「{name}」的原文件？': 'Delete the original file “{name}”?', '删除选中的 {count} 个原文件？': 'Delete the {count} selected original files?',
    '已删除 {count} 项': 'Deleted {count} items', '尚未检查。': 'No checks yet.',
    '在配置文件中填写 GitHub 仓库后即可检查更新。': 'Set the GitHub repository in the configuration file to check for updates.',
    '上次检查 {time}': 'Last checked {time}', '管理密码不正确': 'Incorrect admin password',
    '操作未完成': 'The action could not be completed', '保存目录不可用，请检查连接和权限': 'Destination unavailable. Check connectivity and permissions.',
    '已保存，正在重新加载设置…': 'Saved. Applying settings…', '设置已保存': 'Settings saved',
    '暂时无法重新连接，请稍后刷新。': 'Unable to reconnect. Refresh in a moment.',
    '演示环境不会连接 Telegram': 'The demo does not connect to Telegram',
    '已设置，留空则保留': 'Set. Leave blank to keep it.', '路径': 'Path', '类型': 'Type', '账号': 'Username',
    '密码': 'Password', '允许 HTTP': 'Allow HTTP', '移除此目录': 'Remove destination', '目录 {count}': 'Destination {count}',
    '编辑': 'Edit', '收起': 'Collapse', '新目录': 'New destination',
    '默认保存目录不可移除': 'The default download destination cannot be removed.',
    '自动下载会话': 'Automatic download chats', '添加会话': 'Add chat',
    '选择会话': 'Choose a chat', '查找会话': 'Find a chat',
    '暂无自动下载会话': 'No chats configured for automatic downloads.',
    '没有可添加的会话': 'No available chats to add.',
    '移除会话': 'Remove chat', '保存': 'Save',
    '频道': 'Channel', '超级群组': 'Supergroup', '普通群组': 'Basic group', '私聊': 'Direct message', '收藏夹': 'Saved Messages',
    '搜索名称，或输入 @用户名或公开链接': 'Search by name, or enter a @username or public link',
    '添加这个用户名或链接': 'Add this username or link',
    '全部目录保存成功后删除该条原消息': 'Delete this original message after saving to every destination',
    '全部目录保存成功后从我的会话删除该条消息': 'Remove this message from my chat after saving to every destination',
    '下载后删除原消息': 'Delete original message after download',
    '请选择会话和至少一个保存目录': 'Choose a chat and at least one destination.',
    '请选择会话或输入公开用户名或链接': 'Choose a chat or enter a public username or link.',
    '请选择可访问的会话': 'Choose a chat your account can access.',
    '会话设置已变化，请重新打开账号页': 'The chat settings changed. Open the account page again.',
    '受保护的附件会被跳过': 'Protected attachments are skipped.',
    '下载类型': 'Download types', '图片': 'Images', '视频': 'Videos', '音频': 'Audio', '其他文件': 'Other files',
    '请选择至少一种下载类型': 'Choose at least one download type.',
    '附件类型已变化，不符合自动下载规则': 'The attachment type changed and no longer matches the download rule.',
    '读取自动下载设置失败': 'Could not load automatic download settings.',
    '无法保存自动下载设置': 'Could not save automatic download settings.',
    '自动删除已取消': 'Automatic source deletion was canceled.',
    '已删除 Telegram 原消息': 'Deleted the original Telegram message.',
    '文件已保存，Telegram 原消息删除失败': 'The file was saved. The original Telegram message could not be deleted.',
    '演示使用当前电脑上的隔离目录。': 'The demo uses isolated folders on this computer.',
    '请先退出 Telegram 账号，再更换 API 配置': 'Sign out of Telegram before changing the API credentials.',
    '本地目录必须存在且位于允许的路径内': 'The local folder must exist within an allowed root.',
    '目录为空或没有可进入的子文件夹。': 'There are no subfolders to open.',
    '请在配置文件中填写 Telegram API ID 和 API Hash': 'Enter Telegram API ID and hash in Settings.',
    '请先登录 Telegram 账号': 'Sign in to Telegram first.',
    '尚未配置签名公钥，暂不能自动安装。': 'A signing public key is required for automatic installation.',
    '安装更新': 'Install update',
    '安装 {version}': 'Install {version}',
    '安装 {version} 并重启服务？': 'Install {version} and restart the service?',
    '安装更新仅支持 Linux。': 'Installing updates requires Linux.',
    '请配置 GitHub 更新仓库。': 'Set the GitHub update repository in the configuration file.',
    '请配置更新签名公钥 updates.publicKey。': 'Set the signing public key in updates.publicKey.',
    '仓库尚无稳定发布，或私有仓库需要只读令牌。': 'No stable release is available, or this private repository requires a read-only token.',
    '找不到稳定发布，请检查仓库和令牌权限。': 'No stable release was found. Check the repository and token permissions.',
    '可用版本已变化，请重新检查并确认。': 'The available version has changed. Check for updates and confirm again.',
    '请选择检查到的较新版本。': 'Select a newer version from the update check.',
    '找到新版本 {version}': 'Version {version} is available.',
    '签名验证通过，正在安全重启': 'Signature verified. The service is restarting.',
    '更新签名校验失败': 'Update signature verification failed.',
    '更新清单与当前系统不匹配': 'The update manifest does not match this system.',
    '请先在配置文件中填写 GitHub 仓库': 'Set the GitHub repository in the configuration file.',
    '无法连接 GitHub': 'Could not connect to GitHub.',
    'GitHub 更新响应不完整或过大': 'The GitHub response is incomplete or too large.',
    '没有可用的稳定版本': 'No stable release is available.',
    'GitHub 返回 HTTP {code}': 'GitHub returned HTTP {code}.',
    '更新签名格式有误': 'Invalid update signature format.',
    '更新清单的版本与发布标签不符': 'The update manifest version does not match the release tag.',
    '该更新启动失败，已回退到可用版本': 'This update failed to start and was rolled back.',
    '更新文件大小或 SHA-256 不符': 'The update file size or SHA-256 hash did not match.',
    'GitHub 发布缺少更新附件': 'The GitHub release is missing update files.',
    '当前已是最新版本': 'You are running the latest version.',
    '{name} 下载进度': 'Download progress for {name}',
    '操作来源校验失败': 'Could not verify the request origin.',
    '登录输入过长': 'The sign-in input is too long.',
    '读取队列失败': 'Could not read the download queue.',
    '读取目录失败，请检查连接和权限': 'Could not read the folder. Check connectivity and permissions.',
    '仅接受 JSON 操作': 'This action accepts JSON only.',
    '拒绝跨站操作': 'Cross-site requests are blocked.',
    '请登录管理后台': 'Sign in to the dashboard first.',
    '请检查聊天、范围、条数和保存目录': 'Check the chat, range, message count, and destinations.',
    '请求格式无效': 'Invalid request format.',
    '请选择保存目录，每次可添加 1 至 100 条链接': 'Choose a destination and enter between 1 and 100 links.',
    '文件已移走或不可访问': 'This file was moved or is inaccessible.',
    '找不到保存目录': 'Download destination not found.',
    '没有读取本地目录的权限': 'Permission to read the local folder was denied.',
    '请输入本地目录的绝对路径': 'Enter an absolute path for the local folder.',
    '无法保存后台设置': 'Could not save dashboard settings.',
    '演示只使用隔离的本地目录': 'The demo uses isolated local folders only.',
    '正在应用其他设置，请刷新后再试': 'Other settings are being applied. Refresh and try again.',
    '下载目录须有不同的 id 和名称': 'Each destination needs a unique ID and name.',
    '至少需要配置一个下载目录': 'Configure at least one download destination.',
    'Telegram API ID 与 API Hash 必须同时填写': 'Enter both the Telegram API ID and hash.',
    '自动安装仅支持 Linux': 'Automatic installation requires Linux.',
    '自动安装需要配置 GitHub 仓库和 Ed25519 公钥': 'Set the GitHub repository and Ed25519 public key to enable automatic installation.',
    '不支持这个 Telegram 会话': 'This Telegram chat is unsupported.',
    '当前账号无法访问该聊天，请确认已加入并复制消息链接': 'This account cannot access the chat. Make sure you have joined it and copied the message link.',
    '登录流程已过期': 'The sign-in request has expired.',
    '历史消息游标没有向前推进': 'Could not advance the message history position.',
    '请使用消息本身的链接，讨论区评论链接不能直接下载': 'Use the message link. Discussion comment links are unsupported.',
    '请输入 Telegram 消息链接，如 https://t.me/channel/123': 'Enter a Telegram message link such as https://t.me/channel/123.',
    '请输入 Telegram 验证码': 'Enter the Telegram verification code.',
    '请输入带国家码的手机号': 'Enter your phone number with its country code.',
    '请先退出当前 Telegram 账号': 'Sign out of the current Telegram account first.',
    '请在配置中填写 Telegram API ID 和 API Hash': 'Set the Telegram API ID and hash.',
    '验证码已过期，请重新发送': 'The verification code has expired. Request a new code.',
    '这条消息没有可下载的附件，或受到 Telegram 内容保护': 'This message has no downloadable attachments or is protected by Telegram.',
    'Telegram 返回了当前版本不支持的登录方式': 'Telegram returned a sign-in method this version does not support.',
    'Telegram 返回了无效的历史消息响应': 'Telegram returned an invalid message history response.',
    'Telegram 会话密钥无效': 'The Telegram session key is invalid.',
    'Telegram 暂未连接': 'Telegram is disconnected.',
    '此任务不能重试或继续': 'This task cannot be retried or resumed.',
    '当前任务状态无法执行此操作': 'This action is unavailable in the current task state.',
    '目录配置已改变，请重新添加任务': 'The destination settings changed. Add the task again.',
    '所选下载目录不存在': 'The selected destination does not exist.',
    '无法在本地保存目录写入': 'Cannot write to the local download directory.',
    '下载服务看到的目录是只读的': 'The directory is read-only for the download service.',
    '请确认磁盘或网络挂载可写。如果是 systemd 限制，请运行编辑命令，添加以下配置，再重启服务。': 'Check that the disk or network mount is writable. If systemd restricts access, run the edit command, add the following configuration, and restart the service.',
    '下载服务没有该目录的写入或访问权限': 'The download service cannot access or write to this directory.',
    '请给下载服务账号授予该目录的读写和进入权限，父目录也需要允许该账号进入。': 'Grant the download service account read, write, and traversal access to this directory and traversal access to its parent directories.',
    '请在共享服务器上给下载服务的数字 UID 或映射账号授予读写权限。': 'On the file server, grant read and write permissions to the numeric UID or mapped account used by the download service.',
    '网络保存目录未挂载': 'The network download directory is not mounted.',
    '暂存文件记录无效': 'The staged file record is invalid.',
    '所有下载目标都停止写入': 'All destinations stopped accepting writes.',
    '同名文件过多，无法分配文件名': 'There are too many files with this name.',
    'Telegram 返回的文件长度与附件信息不匹配': 'The downloaded file size does not match the Telegram attachment.',
    'WebDAV 连接失败': 'Could not connect to WebDAV.',
    'WebDAV 目录信息无法解析': 'Could not read WebDAV folder information.',
    'WebDAV {method} 返回 HTTP {code}': 'WebDAV {method} returned HTTP {code}.',
    'Telegram 要求等待，{duration} 后可重试': 'Telegram requires a wait. Retry in {duration}.',
    '目录 {id} 的 SMB 地址无效': 'Destination {id} has an invalid SMB address.',
    '目录 {id} 缺少 SMB 账号密码': 'Destination {id} needs an SMB username and password.',
    '目录 {id} 需要有效的 WebDAV 地址，默认要求 HTTPS': 'Destination {id} needs a valid WebDAV URL. HTTPS is required by default.',
    '目录 {id} 与项目数据目录不能互相包含': 'Destination {id} and the application data directory cannot contain each other.',
    '目录 {id} 缺少 path': 'Destination {id} needs a path.',
    '目录 {id} 的类型必须为 local、smb 或 webdav': 'Destination {id} must use the local, smb, or webdav type.',
    '下载目录 {id} 的位置重复': 'Destination {id} uses a location that is already configured.',
};

const translatedMessages = [
    [/^GitHub 返回 HTTP (?<code>\d{3})$/, 'GitHub 返回 HTTP {code}'],
    [/^WebDAV (?<method>\S+) 返回 HTTP (?<code>\d{3})$/, 'WebDAV {method} 返回 HTTP {code}'],
    [/^Telegram 要求等待，(?<duration>.+) 后可重试$/, 'Telegram 要求等待，{duration} 后可重试'],
    ...Object.keys(english).filter(message => message.includes('{id}'))
        .map(message => [new RegExp('^' + message.replace('{id}', '(?<id>\\S+)') + '$'), message]),
];

let activeLanguage = 'zh-CN';
try { activeLanguage = localStorage.getItem('tdm-language') === 'en' ? 'en' : 'zh-CN'; } catch {}
const staticTexts = [];
const staticAttrs = [];
const walker = document.createTreeWalker(document.documentElement, NodeFilter.SHOW_TEXT);
for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    const original = node.nodeValue.trim();
    if (original && Object.hasOwn(english, original)) staticTexts.push([node, original]);
}
for (const element of document.querySelectorAll('[placeholder], [aria-label], [title]')) {
    for (const name of ['placeholder', 'aria-label', 'title']) {
        const value = element.getAttribute(name);
        if (value && Object.hasOwn(english, value)) staticAttrs.push([element, name, value]);
    }
}

function t(value, vars = {}) {
    let text = value;
    if (activeLanguage === 'en') {
        if (Object.hasOwn(english, value)) text = english[value];
        else if (/[\u4e00-\u9fff]/.test(value)) {
            for (const [pattern, message] of translatedMessages) {
                const match = pattern.exec(value);
                if (match) return t(message, match.groups);
            }
        }
    }
    return (text || '').replace(/\{(\w+)\}/g, (match, key) => vars[key] ?? match);
}

function applyLanguage(next) {
    activeLanguage = next === 'en' ? 'en' : 'zh-CN';
    document.documentElement.lang = activeLanguage;
    for (const [node, original] of staticTexts) node.nodeValue = t(original);
    for (const [element, name, value] of staticAttrs) element.setAttribute(name, t(value));
    try { localStorage.setItem('tdm-language', activeLanguage); } catch {}
}

applyLanguage(activeLanguage);
