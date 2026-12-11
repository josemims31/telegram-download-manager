'use strict';

const $ = id => document.getElementById(id);
const labels = {
    queue: '下载队列', link: '从 Telegram 链接下载', history: '下载历史消息',
    files: '文件管理', account: 'Telegram 账号', settings: '设置',
};
const typeLabel = { local: '本地', smb: 'SMB', webdav: 'WebDAV' };
const statusLabels = { waiting: '等待中', running: '进行中', done: '已完成', failed: '失败', paused: '已暂停', canceled: '已取消' };
let session;
let accountKey = 'primary';
let linkSelections;
let linkPreferenceWrites = Promise.resolve();
let activePage = '';
let filter = 'all';
let queueBusy = false;
let queueFingerprint = '';
let queueTransfers = new Map();
let fileDirectory = '';
let fileEntries = [];
let fileSelection = new Set();
let fileRows = new Map();
let fileAnchor = '';
let fileVisit = 0;
let selectMode = false;
let menuFiles;
let deleteFiles;

function element(tag, text, className) {
    const node = document.createElement(tag);
    if (text !== undefined) node.textContent = text;
    if (className) node.className = className;
    return node;
}

function button(label, action, className) {
    const node = element('button', label, className);
    node.type = 'button';
    node.addEventListener('click', action);
    return node;
}

function formatBytes(value) {
    if (!Number.isFinite(value) || value < 0) return '—';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    let index = 0;
    while (value >= 1024 && index < units.length - 1) { value /= 1024; index++; }
    return value.toLocaleString(activeLanguage, { maximumFractionDigits: index ? 1 : 0 }) + ' ' + units[index];
}

async function request(route, body, method = 'POST') {
    const headers = {};
    if (body !== undefined) {
        headers['Content-Type'] = 'application/json';
        if (session?.csrf) headers['X-CSRF-Token'] = session.csrf;
    }
    const response = await fetch(route, { method: body === undefined ? 'GET' : method, headers,
        body: body === undefined ? undefined : JSON.stringify(body), cache: 'no-store' });
    const result = await response.json();
    if (!response.ok) {
        if (response.status === 401 && route !== '/login') showLogin();
        throw Object.assign(new Error(t(result.error || '操作未完成')), {problem: result});
    }
    return result;
}

function notice(message = '', error = false, problem) {
    renderNotice($('notice'), message, error, problem);
}

function renderNotice(node, message, error, problem) {
    node.hidden = !message;
    node.textContent = message;
    node.classList.toggle('error', error);
    if (!problem) return;
    if (problem.path) node.append(element('div', problem.path, 'notice-path'));
    if (problem.hint) node.append(element('div', t(problem.hint), 'notice-hint'));
    if (problem.detail) node.append(element('div', problem.detail));
    for (const command of problem.commands || []) node.append(element('pre', command));
}

function showLogin() {
    session = null;
    $('auth').hidden = false;
    $('dashboard').hidden = true;
    $('web-password').focus();
}

function fillDestinations() {
    for (const container of document.querySelectorAll('[data-destinations]')) {
        const remembered = container.closest('#new-link') ? linkSelections.targets : null;
        container.replaceChildren();
        for (const [index, item] of session.destinations.entries()) {
            const label = element('label');
            const input = element('input');
            input.type = 'checkbox';
            input.name = 'target';
            input.value = item.ID;
            input.checked = remembered ? remembered.includes(item.ID) : index === 0;
            label.append(input, document.createTextNode(item.Name), element('span', t(typeLabel[item.Type])));
            container.append(label);
        }
    }
    $('file-target').replaceChildren(...session.destinations.map(d => new Option(d.Name, d.ID)));
}

function accountURL(path, key = accountKey) {
    return path + (path.includes('?') ? '&' : '?') + new URLSearchParams({ account: key });
}

function accountName(account, index) {
    const label = account.Key === 'primary' ? t('主账号') : t('账号 {number}', { number: index + 1 });
    return account.Label ? [account.Label, label].join(' · ') : label;
}

function accountDisplayName(account) {
    return account?.DisplayName || account?.Label || t('未命名账号');
}

function fillAccountButtons() {
    const group = $('telegram-account-buttons');
    const focused = group.contains(document.activeElement) ? document.activeElement.dataset.account : null;
    const buttons = session.accounts.map(account => {
        const pick = button('', () => applyAccounts(session.accounts, account.Key));
        pick.dataset.account = account.Key;
        pick.setAttribute('aria-pressed', String(account.Key === accountKey));
        const signedIn = ['ready', 'offline'].includes(account.Step);
        pick.append(element('span', accountDisplayName(account)),
            element('span', t(signedIn ? '已登录' : '已注销'), 'account-button-status'));
        return pick;
    });
    group.replaceChildren(...buttons);
    if (focused) buttons.find(pick => pick.dataset.account === focused)?.focus();
}

function fillLinkAccounts() {
    const rows = session.accounts.map((account, index) => {
        const label = element('label');
        const input = element('input');
        input.type = 'checkbox';
        input.name = 'account';
        input.value = account.Key;
        input.checked = linkSelections.accounts.includes(account.Key);
        label.append(input, document.createTextNode(accountName(account, index)));
        if (account.Step !== 'ready') label.append(element('span', t(account.Step === 'offline' ? '重新连接中' : '未登录')));
        return label;
    });
    $('link-accounts').replaceChildren(...rows);
}

function applyAccounts(accounts, key = accountKey, force = false) {
    const next = accounts.find(a => a.Key === key) || accounts[0];
    if (!next) return;
    const previous = session.account;
    const changed = next.Key !== accountKey || next.Step !== previous?.Step ||
        next.Label !== previous?.Label || next.PasswordHint !== previous?.PasswordHint;
    const listChanged = force || JSON.stringify(accounts) !== JSON.stringify(session.accounts);
    if (next.Key !== accountKey) {
        $('chat').value = '';
        $('dialogs').replaceChildren();
    }
    accountKey = next.Key;
    session.accounts = accounts;
    if (listChanged) {
        fillAccountButtons();
        fillLinkAccounts();
    }
    for (const pick of $('telegram-account-buttons').children) {
        pick.setAttribute('aria-pressed', String(pick.dataset.account === accountKey));
    }
    $('telegram-add-account').hidden = session.demo;
    $('telegram-add-account').disabled = next.Step === 'config';
    if (changed || force) syncAccount(next);
    if (activePage === 'account' && (changed || listChanged)) {
        document.dispatchEvent(new Event(listChanged ? 'account-monitors' : 'monitor-account-selected'));
    }
}

function selectedLinkPreferences() {
    const form = new FormData($('new-link'));
    return { accounts: form.getAll('account'), targets: form.getAll('target') };
}

function writeLinkPreferences(action) {
    const pending = linkPreferenceWrites.then(action);
    linkPreferenceWrites = pending.catch(() => {});
    return pending;
}

function initializeLinkPreferences() {
    if (session.linkPreferences) return session.linkPreferences;
    let targets = session.destinations.slice(0, 1).map(dest => dest.ID);
    try {
        const saved = JSON.parse(localStorage.getItem('tdm-link-targets'));
        const valid = Array.isArray(saved) && saved.filter(id => session.destinations.some(d => d.ID === id));
        if (valid?.length) targets = valid;
    } catch {}
    return { accounts: [(session.accounts.find(a => a.Step === 'ready') || session.accounts[0]).Key], targets };
}

function syncAccount(account) {
    session.account = account;
    $('account-status').textContent = account.Label || t('Telegram 未登录');
    const descriptions = {
        offline: t('正在重新连接 Telegram。'),
        config: t('请先填写 Telegram API ID 和 API Hash，然后登录 Telegram。'),
        code: '输入 Telegram 发送的验证码。',
        password: '此账号已启用两步验证，请输入 Telegram 密码。',
    };
    $('telegram-account').hidden = account.Step === 'ready';
    $('telegram-account').textContent = t(descriptions[account.Step] || '用你的 Telegram 账号登录。');
    const hint = $('telegram-password-hint');
    hint.hidden = account.Step !== 'password' || !account.PasswordHint;
    hint.textContent = hint.hidden ? '' : t('密码提示：{hint}', { hint: account.PasswordHint });
    $('telegram-setup').hidden = account.Step !== 'config' && !session.demo;
    $('telegram-login').hidden = session.demo || ['ready', 'config', 'offline'].includes(account.Step);
    $('telegram-reset').hidden = session.demo || !['code', 'password'].includes(account.Step);
    $('telegram-logout').hidden = session.demo;
    $('telegram-logout').disabled = account.Step !== 'ready';
    const form = $('telegram-login');
    const field = $('telegram-value');
    form.dataset.step = ['code', 'password'].includes(account.Step) ? account.Step : 'phone';
    $('telegram-label').textContent = t({ phone: '带国家码的手机号', code: '验证码', password: 'Telegram 两步验证密码' }[form.dataset.step]);
    field.value = '';
    field.type = { phone: 'tel', code: 'text', password: 'password' }[form.dataset.step];
    field.inputMode = form.dataset.step === 'code' ? 'numeric' : 'text';
    field.placeholder = form.dataset.step === 'phone' ? '+8613800000000' : '';
    $('telegram-submit').textContent = t(form.dataset.step === 'phone' ? '发送验证码' : '继续');
}

async function start() {
    try {
        session = await request('/manage/state');
    } catch {
        showLogin();
        return false;
    }
    $('auth').hidden = true;
    $('dashboard').hidden = false;
    $('demo').hidden = !session.demo;
    $('version').textContent = session.version;
    linkSelections = initializeLinkPreferences();
    applyAccounts(session.accounts, accountKey, true);
    fillDestinations();
    renderPage();
    return true;
}

function renderPage() {
    if (!session) return;
    const hash = location.hash.slice(1);
    const page = Object.hasOwn(labels, hash) ? hash : 'queue';
    if (page !== 'files') { fileVisit++; hideMenu(); }
    if (page !== 'queue') queueTransfers.clear();
    notice();
    activePage = page;
    $('title').textContent = t(labels[page]);
    for (const panel of document.querySelectorAll('[data-page]')) panel.hidden = panel.dataset.page !== page;
    for (const link of document.querySelectorAll('.navigation a')) {
        if (link.hash === '#' + page) link.setAttribute('aria-current', 'page');
        else link.removeAttribute('aria-current');
    }
    if (page === 'queue') {
        paintQueueTransfers();
        void refreshQueue();
    }
    if (page === 'files') void loadFiles(fileDirectory);
    if (page === 'account') {
        void refreshAccount();
        document.dispatchEvent(new Event('account-monitors'));
    }
    if (page === 'link' || page === 'history') void refreshAccount();
    if (page === 'settings') document.dispatchEvent(new Event('settings-open'));
}

function submit(form, action, report = notice) {
    form.addEventListener('submit', async event => {
        event.preventDefault();
        const send = form.querySelector('button[type=submit]');
        if (send?.disabled) return;
        if (send) send.disabled = true;
        try { await action(new FormData(form)); }
        catch (e) { report(e.message, true, e.problem); }
        finally { if (send) send.disabled = false; }
    });
}

submit($('login'), async data => {
    const status = $('login-error');
    status.textContent = '';
    try {
        await request('/login', { password: data.get('password') });
        $('web-password').value = '';
        await start();
    } catch (e) { status.textContent = e.message; }
});
$('logout').addEventListener('click', async () => {
    try { await request('/manage/logout', {}); showLogin(); }
    catch (e) { notice(e.message, true); }
});
window.addEventListener('hashchange', renderPage);

submit($('new-link'), async fields => {
    const options = selectedLinkPreferences();
    linkSelections = options;
    await writeLinkPreferences(() => request('/manage/link', {
        links: fields.get('links').split(/\r?\n/).map(s => s.trim()).filter(Boolean), ...options,
    }));
    $('links').value = '';
    location.hash = 'queue';
});
$('new-link').addEventListener('change', event => {
    if (event.target.type !== 'checkbox') return;
    const current = session;
    const options = selectedLinkPreferences();
    linkSelections = options;
    void writeLinkPreferences(async () => {
        if (session !== current) return;
        await request('/manage/link/preferences', options, 'PUT');
    }).catch(err => { if (session === current) notice(err.message, true); });
});

function day(value) { return value ? Math.floor(new Date(value + 'T00:00:00').getTime() / 1000) : 0; }
submit($('new-history'), async fields => {
    const input = fields.get('chat').trim();
    const match = [...$('dialogs').options].find(option => option.value === input);
    await request('/manage/history', { chat: match?.dataset.key || input, mode: fields.get('mode'), account: accountKey,
        limit: Number(fields.get('limit')), offset: Number(fields.get('offset')), from: day(fields.get('from')), before: day(fields.get('before')),
        targets: fields.getAll('target') });
    location.hash = 'queue';
});
$('get-dialogs').addEventListener('click', async event => {
    event.currentTarget.disabled = true;
    try {
        const items = await request(accountURL('/manage/dialogs'));
        const name = item => item.migrated ? t('{name}（迁移前）', { name: item.title }) : item.title;
        $('dialogs').replaceChildren(...items.map(item => {
            const option = new Option('', name(item) + ' (' + item.key + ')');
            option.dataset.key = item.key;
            return option;
        }));
        $('chat-search').value = '';
        const paint = () => {
            const query = $('chat-search').value.trim().toLocaleLowerCase();
            const list = items.filter(item => (item.title + ' ' + item.key).toLocaleLowerCase().includes(query));
            $('chat-options').replaceChildren(...list.map(item => button(name(item) + ' · ' + item.key, () => {
                $('chat').value = name(item) + ' (' + item.key + ')';
                $('chat-picker').close();
            })));
            if (!list.length) $('chat-options').append(element('p', t('没有匹配的聊天')));
        };
        $('chat-search').oninput = paint;
        paint();
        $('chat-picker').showModal();
        $('chat-search').focus();
    } catch (e) { notice(e.message, true); }
    finally { $('get-dialogs').disabled = false; }
});

async function refreshQueue() {
    if (!session || activePage !== 'queue' || queueBusy) return;
    queueBusy = true;
    try {
        const rows = await request('/manage/queue');
        if (activePage !== 'queue') return;
        const visible = rows.filter(row => filter === 'all' || row.State === filter);
        const shell = visible.map(({ Received, ...row }) => row);
        const fingerprint = JSON.stringify(shell);
        if (fingerprint !== queueFingerprint) {
            queueFingerprint = fingerprint;
            const list = $('queue-list');
            const focused = document.activeElement?.dataset.queueControl;
            list.replaceChildren(...visible.map(queueRow));
            if (!visible.length) list.append(element('p', t('这里还没有任务'), 'empty'));
            if (focused) [...list.querySelectorAll('button')].find(node => node.dataset.queueControl === focused)?.focus();
        }
        for (const row of visible) {
            const bar = $('progress-' + row.ID);
            if (bar) bar.value = row.Received;
        }
        sampleQueueTransfers(rows, performance.now());
        paintQueueTransfers();
    } catch (e) {
        if (activePage === 'queue') notice(e.message, true);
    } finally { queueBusy = false; }
}

function sampleQueueTransfers(rows, now) {
    const current = new Map();
    for (const row of rows) {
        if (row.State !== 'running' || row.Phase !== '下载') continue;
        const last = queueTransfers.get(row.ID);
        if (last && row.Received === last.received) {
            current.set(row.ID, last);
            continue;
        }
        let speed = 0;
        if (last && row.Received > last.received && now > last.at) {
            const observed = 1000 * (row.Received - last.received) / (now - last.at);
            speed = last.speed > 0 && now - last.at < 4500 ? last.speed * 0.55 + observed * 0.45 : observed;
        }
        const remaining = row.Size > row.Received && speed > 0 ? (row.Size - row.Received) / speed : 0;
        current.set(row.ID, { received: row.Received, at: now, speed, ends: remaining ? now + remaining * 1000 : 0 });
    }
    queueTransfers = current;
}

function formatCountdown(seconds) {
    const minutes = Math.floor(seconds / 60);
    const parts = [minutes % 60, seconds % 60].map(value => String(value).padStart(2, '0'));
    if (minutes >= 60) parts.unshift(String(Math.floor(minutes / 60)).padStart(2, '0'));
    return parts.join(':');
}

function paintQueueTransfers() {
    if (!session || activePage !== 'queue') return;
    const now = performance.now();
    let total = 0;
    for (const [id, sample] of queueTransfers) {
        const speed = now - sample.at < 4500 ? sample.speed : 0;
        total += speed;
        const detail = $('transfer-' + id);
        if (detail) {
            detail.textContent = t('速度 {speed} · 剩余 {time}', {
                speed: formatBytes(speed) + '/s',
                time: speed && sample.ends ? formatCountdown(Math.max(1, Math.ceil((sample.ends - now) / 1000))) : '—',
            });
        }
    }
    $('queue-total-speed').textContent = formatBytes(total) + '/s';
}

function queueRow(row) {
    const task = element('article', undefined, 'queue-row');
    const detail = element('div');
    detail.append(element('strong', row.Name || t('Telegram 文件')));
    if (row.Kind === 'history') detail.append(element('p', t('已读取 {count} 条消息，找到 {found} 个附件', {count: row.Scanned, found: row.Found})));
    else detail.append(element('p', (row.Source || 'Telegram') + ' · ' + formatBytes(row.Size)));
    const names = row.Targets.map(id => session.destinations.find(d => d.ID === id)?.Name || id);
    detail.append(element('p', names.join('、')));
    if (row.Error) detail.append(element('p', t(row.Error), 'error'));
    if (row.Cleanup) detail.append(element('p', t(row.Cleanup), 'muted'));
    if (row.State === 'running' && row.Phase === '下载') {
        const transfer = element('p', undefined, 'queue-transfer');
        transfer.id = 'transfer-' + row.ID;
        detail.append(transfer);
    }
    if (row.State === 'running' && row.Size > 0) {
        const bar = element('progress');
        bar.id = 'progress-' + row.ID;
        bar.max = row.Size;
        bar.value = row.Received;
        bar.setAttribute('aria-label', t('{name} 下载进度', { name: row.Name }));
        detail.append(bar);
    }
    const state = element('div');
    state.append(element('span', t(row.Phase ? '正在' + row.Phase : statusLabels[row.State]), 'state-label ' + row.State));
    const controls = element('div', undefined, 'queue-actions');
    const actions = { running: ['pause', 'cancel'], waiting: ['pause', 'cancel'], paused: ['resume'],
        failed: ['retry'], canceled: ['retry'], done: [] }[row.State] || [];
    const titles = { pause: '暂停', cancel: '取消', retry: '重试', resume: '继续', delete: '删除任务' };
    for (const action of [...actions, 'delete']) {
        const control = button(t(titles[action]), async () => {
            control.disabled = true;
            try { await request('/manage/queue', { id: row.ID, action }); await refreshQueue(); }
            catch (e) { notice(e.message, true); }
            finally { control.disabled = false; }
        }, action === 'delete' ? 'danger' : '');
        control.dataset.queueControl = row.ID + ':' + action;
        controls.append(control);
    }
    task.append(detail, state, controls);
    return task;
}

for (const control of document.querySelectorAll('[data-filter]')) {
    control.addEventListener('click', () => {
        filter = control.dataset.filter;
        for (const item of document.querySelectorAll('[data-filter]')) item.setAttribute('aria-pressed', String(item === control));
        void refreshQueue();
    });
}
setInterval(refreshQueue, 1300);
setInterval(paintQueueTransfers, 1000);

async function refreshAccount() {
    if (!session || !['account', 'link', 'history'].includes(activePage)) return;
    const previous = session.accounts;
    const current = session;
    try {
        const accounts = await request('/manage/accounts');
        if (session === current && session.accounts === previous) applyAccounts(accounts);
    } catch (e) { if (session === current) notice(e.message, true); }
}
setInterval(refreshAccount, 5000);

function fileURL(action, extra) {
    return '/manage/' + action + '?' + new URLSearchParams({ target: $('file-target').value, ...extra });
}
function fullName(name) { return fileDirectory ? fileDirectory + '/' + name : name; }
function statusFiles() {
    for (const [name, row] of fileRows) row.dataset.selected = String(fileSelection.has(name));
    $('file-count').textContent = fileSelection.size ? t('已选中 {count} 项', {count: fileSelection.size}) : t('共 {count} 项', {count: fileEntries.length});
}
function pickFile(name, event) {
    const add = selectMode || event.ctrlKey || event.metaKey;
    const next = add ? new Set(fileSelection) : new Set();
    if (event.shiftKey && fileRows.has(fileAnchor)) {
        const lo = fileEntries.findIndex(item => item.Name === fileAnchor);
        const hi = fileEntries.findIndex(item => item.Name === name);
        for (let i = Math.min(lo, hi); i <= Math.max(lo, hi); i++) if (!fileEntries[i].Directory) next.add(fileEntries[i].Name);
    } else {
        if (next.has(name)) next.delete(name);
        else next.add(name);
        fileAnchor = name;
    }
    fileSelection = next;
    statusFiles();
}

async function loadFiles(dir) {
    const generation = ++fileVisit;
    fileDirectory = dir;
    $('file-path').textContent = '/' + dir;
    $('file-up').disabled = dir === '';
    hideMenu();
    fileSelection.clear();
    fileAnchor = '';
    fileRows.clear();
    fileEntries = [];
    $('file-rows').replaceChildren();
    const empty = $('file-empty');
    empty.hidden = false;
    empty.textContent = t('正在读取目录…');
    try {
        const entries = await request(fileURL('files', { dir }));
        if (generation !== fileVisit) return;
        fileEntries = entries.sort((a, b) => Number(b.Directory) - Number(a.Directory) || a.Name.localeCompare(b.Name, 'zh-CN', { numeric: true }));
        $('file-rows').replaceChildren(...fileEntries.map(fileRow));
        empty.hidden = fileEntries.length > 0;
        empty.textContent = t('此目录为空');
        statusFiles();
    } catch (e) {
        if (generation === fileVisit) empty.textContent = e.message;
    }
}

function fileRow(entry) {
    const row = element('tr');
    fileRows.set(entry.Name, row);
    const name = button(undefined, event => {
        if (entry.Directory) { void loadFiles(fullName(entry.Name)); return; }
        pickFile(entry.Name, event);
    }, 'file-name');
    name.title = entry.Name;
    const symbol = element('span', entry.Directory ? '▰' : '▤', entry.Directory ? 'file-icon folder-icon' : 'file-icon');
    symbol.setAttribute('aria-hidden', 'true');
    if (!entry.Directory && /\.(png|jpe?g|gif|webp|bmp)$/i.test(entry.Name)) {
        const image = element('img');
        image.src = fileURL('thumbnail', { path: fullName(entry.Name) });
        image.alt = '';
        image.loading = 'lazy';
        image.addEventListener('error', () => image.remove(), { once: true });
        symbol.append(image);
    }
    name.append(symbol, element('span', entry.Name));
    const actions = element('td');
    if (!entry.Directory) {
        const more = button('⋯', event => {
            const rect = event.currentTarget.getBoundingClientRect();
            showMenu(entry.Name, rect.right - 169, rect.bottom);
        }, 'more');
        more.setAttribute('aria-label', t('{name} 的操作', {name: entry.Name}));
        actions.append(more);
        row.addEventListener('contextmenu', event => { event.preventDefault(); showMenu(entry.Name, event.clientX, event.clientY); });
        row.addEventListener('keydown', event => {
            if (event.key === 'ContextMenu' || event.shiftKey && event.key === 'F10') {
                event.preventDefault();
                const rect = name.getBoundingClientRect();
                showMenu(entry.Name, rect.left, rect.bottom);
            }
        });
    }
    const cell = element('td');
    cell.append(name);
    const date = Date.parse(entry.Modified);
    row.append(cell, element('td', date > 0 ? new Date(date).toLocaleString(activeLanguage, {dateStyle: 'short', timeStyle: 'short'}) : '—'), element('td', entry.Directory ? '—' : formatBytes(entry.Size)), actions);
    return row;
}

function hideMenu() { $('file-menu').hidden = true; menuFiles = null; }
function showMenu(name, x, y) {
    if (!fileSelection.has(name)) { fileSelection = new Set([name]); fileAnchor = name; statusFiles(); }
    menuFiles = [...fileSelection].map(fullName);
    $('file-download').textContent = menuFiles.length === 1 ? t('下载') : t('批量下载（{count}）', {count:menuFiles.length});
    $('file-delete').textContent = menuFiles.length === 1 ? t('删除') : t('批量删除（{count}）', {count:menuFiles.length});
    const menu = $('file-menu');
    menu.hidden = false;
    menu.style.left = Math.max(6, Math.min(x, innerWidth - menu.offsetWidth - 6)) + 'px';
    menu.style.top = Math.max(6, Math.min(y, innerHeight - menu.offsetHeight - 6)) + 'px';
    $('file-download').focus();
}
document.addEventListener('pointerdown', e => { if (menuFiles && !$('file-menu').contains(e.target)) hideMenu(); });
document.addEventListener('keydown', e => { if (e.key === 'Escape') hideMenu(); });
window.addEventListener('resize', hideMenu);
$('file-target').addEventListener('change', () => loadFiles(''));
$('file-up').addEventListener('click', () => loadFiles(fileDirectory.split('/').slice(0, -1).join('/')));
$('file-refresh').addEventListener('click', () => loadFiles(fileDirectory));
$('file-select').addEventListener('click', () => {
    selectMode = !selectMode;
    $('file-select').setAttribute('aria-pressed', String(selectMode));
    if (!selectMode) { fileSelection.clear(); statusFiles(); }
});
$('file-download').addEventListener('click', () => {
    const items = menuFiles || [];
    hideMenu();
    for (const file of items) {
        const link = element('a');
        link.href = fileURL('download', { path: file });
        link.download = file.split('/').at(-1);
        document.body.append(link);
        link.click();
        link.remove();
    }
});
$('file-delete').addEventListener('click', () => {
    if (!menuFiles?.length) return;
    deleteFiles = { target: $('file-target').value, paths: menuFiles };
    hideMenu();
    $('file-confirm-text').textContent = deleteFiles.paths.length === 1
        ? t('删除「{name}」的原文件？', {name:deleteFiles.paths[0].split('/').at(-1)})
        : t('删除选中的 {count} 个原文件？', {count:deleteFiles.paths.length});
    $('file-confirm').returnValue = '';
    $('file-confirm').showModal();
});
$('file-confirm').addEventListener('close', async () => {
    const items = deleteFiles;
    deleteFiles = null;
    if (!items || $('file-confirm').returnValue !== 'delete') return;
    try {
        const result = await request('/manage/files/delete', items);
        notice(t('已删除 {count} 项', {count: result.deleted}) + (result.failed?.length ? ' · ' + t('失败') + ' ' + result.failed.join('、') : ''), !!result.failed?.length);
        await loadFiles(fileDirectory);
    } catch (e) { notice(e.message, true); }
});

submit($('telegram-login'), async data => {
    const key = accountKey;
    const result = await request('/manage/account', { account: key, step: $('telegram-login').dataset.step, value: data.get('value') });
    applyAccounts(session.accounts.map(a => a.Key === key ? { Key: key, ...result } : a));
});
$('telegram-add-account').addEventListener('click', async () => {
    const add = $('telegram-add-account');
    add.disabled = true;
    try {
        const account = await request('/manage/accounts', {});
        applyAccounts([...session.accounts, account], account.Key);
    } catch (err) { notice(err.message, true); }
    finally { add.disabled = false; }
});
for (const [id, step] of [['telegram-logout', 'logout'], ['telegram-reset', 'reset']]) {
    $(id).addEventListener('click', async () => {
        const key = accountKey;
        try {
            const result = await request('/manage/account', { account: key, step, value: '' });
            applyAccounts(session.accounts.map(a => a.Key === key ? { Key: key, ...result } : a));
        }
        catch (e) { notice(e.message, true); }
    });
}

void start();
