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
    '没有匹配的聊天': 'No matching chats', '关闭': 'Close', '上一级目录': 'Parent folder',
    '多选': 'Select multiple', '刷新': 'Refresh', '名称': 'Name', '修改时间': 'Modified',
    '大小': 'Size', '操作': 'Actions', '下载': 'Download', '删除': 'Delete', '删除文件': 'Delete files',
    '取消': 'Cancel', '设置 Telegram API': 'Set up Telegram API', '继续': 'Continue',
    '重新开始': 'Start again', '退出 Telegram 账号': 'Sign out of Telegram', '语言': 'Language',
    '界面语言': 'Interface language', '获取自己的 Telegram API ID 和 Hash': 'Get your own Telegram API ID and hash',
    '保存 API 设置': 'Save API settings', '添加本地、SMB 或 WebDAV 目录。创建任务时可勾选多个。': 'Add local, SMB or WebDAV destinations. Each task can use several.',
    '添加目录': 'Add destination', '保存目录设置': 'Save destinations', '选择本地目录': 'Choose a local folder',
    '使用此目录': 'Use this folder', '软件更新': 'Software updates', '当前版本': 'Current version', '更新方式': 'Update mode',
    '检查策略': 'Update policy', '手动检查': 'Manual checks', '每日自动检查': 'Check daily',
    '每日自动检查并安装': 'Check and install daily', '立即检查': 'Check now', '保存更新设置': 'Save update settings',
    '本地': 'Local', 'Telegram 未登录': 'Telegram signed out', '{name} 已登录': '{name} is signed in',
    '正在重新连接 Telegram。': 'Reconnecting to Telegram.', '请先填写 Telegram API ID 和 API Hash，然后登录 Telegram。': 'Enter your Telegram API ID and hash, then sign in to Telegram.',
    '输入 Telegram 发送的验证码。': 'Enter the code sent by Telegram.',
    '此账号已启用两步验证，请输入 Telegram 密码。': 'Two-step verification is on. Enter your Telegram password.',
    '用你的 Telegram 账号登录。': 'Sign in with your Telegram account.', '带国家码的手机号': 'Phone number with country code',
    '验证码': 'Verification code', 'Telegram 两步验证密码': 'Telegram two-step password', '发送验证码': 'Send code',
    '这里还没有任务': 'No tasks yet', 'Telegram 文件': 'Telegram file', '等待中': 'Waiting', '进行中': 'In progress',
    '已暂停': 'Paused', '已取消': 'Canceled', '正在下载': 'Downloading', '正在保存': 'Saving', '暂停': 'Pause',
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
    '演示使用当前电脑上的隔离目录。': 'The demo uses isolated folders on this computer.',
    '请先退出 Telegram 账号，再更换 API 配置': 'Sign out of Telegram before changing the API credentials.',
    '本地目录必须存在且位于允许的路径内': 'The local folder must exist within an allowed root.',
    '目录为空或没有可进入的子文件夹。': 'There are no subfolders to open.',
    '请在配置文件中填写 Telegram API ID 和 API Hash': 'Enter Telegram API ID and hash in Settings.',
    '请先登录 Telegram 账号': 'Sign in to Telegram first.',
    '尚未配置签名公钥，暂不能自动安装。': 'A signing public key is required for automatic installation.',
    '当前已是最新版本': 'You are running the latest version.',
};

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
    const text = activeLanguage === 'en' ? (english[value] || value) : value;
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
