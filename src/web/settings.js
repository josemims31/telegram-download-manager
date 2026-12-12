(() => {
    'use strict';
    const form = $('settings-form');
    const cancel = $('cancel-settings');
    let settings;
    let baseline;
    let resumeAfterLogin = false;

    function createField(labelText, name, value, type = 'text') {
        const label = element('label', t(labelText));
        const input = element('input');
        input.name = name;
        input.type = type;
        input.value = value || '';
        if (type === 'password') input.autocomplete = 'new-password';
        label.append(input);
        return label;
    }

    function addRow(item, expanded = !item.ID) {
        const box = element('div', undefined, 'destination-row');
        box.dataset.id = item.ID || 'dir-' + crypto.getRandomValues(new Uint32Array(2)).join('-');
        const editor = element('fieldset', undefined, 'destination-editor');
        editor.id = 'destination-editor-' + box.dataset.id;
        editor.hidden = !expanded;
        const name = createField('名称', 'name', item.Name);
        const nameInput = name.querySelector('input');
        const type = element('label', t('类型'));
        const list = element('select');
        list.name = 'kind';
        list.replaceChildren(...Object.entries(typeLabel).filter(([value]) => !settings.demo || value === 'local')
            .map(([value, label]) => new Option(t(label), value)));
        list.value = item.Type || 'local';
        type.append(list);
        const path = createField('保存路径', 'path', item.Path);
        const pathInput = path.querySelector('input');
        const username = createField('账号', 'username', item.Username);
        const password = createField('密码', 'password', item.Password, 'password');
        if (item.HasPassword) password.querySelector('input').placeholder = t('已设置，留空则保留');
        const plain = element('label', undefined, 'allow-http');
        const checkbox = element('input');
        checkbox.type = 'checkbox';
        checkbox.name = 'plain';
        checkbox.checked = !!item.AllowPlainHTTP;
        plain.append(checkbox, document.createTextNode(t('允许 HTTP')));
        const staging = element('label', undefined, 'allow-http');
        const stage = element('input');
        stage.type = 'checkbox';
        stage.name = 'stage';
        stage.checked = !!item.StageBeforeSaving;
        staging.append(stage, document.createTextNode(t('使用本地硬盘缓存')));
        const stageNote = element('small', t('WebDAV 下载始终使用安装目录下的 tmp/ 缓存。'));
        const remote = element('div', undefined, 'fields');
        remote.append(username, password);
        function syncType() {
            remote.hidden = list.value === 'local';
            plain.hidden = list.value !== 'webdav';
            staging.hidden = list.value === 'webdav';
            stageNote.hidden = list.value !== 'webdav';
            pathInput.placeholder = list.value === 'smb' ? '//nas/share/folder'
                : list.value === 'webdav' ? 'https://dav.example.net/folder/' : '';
        }
        list.addEventListener('change', syncType);
        const fields = element('div', undefined, 'fields');
        fields.append(name, type);
        editor.append(fields, path, remote, plain, staging, stageNote);

        const summary = element('div', undefined, 'destination-summary');
        const details = element('div', undefined, 'destination-details');
        const title = element('strong');
        const location = element('span', undefined, 'muted');
        details.append(title, location);
        const saved = settings.destinations.find(row => row.ID === box.dataset.id);
        const check = button(t('重新检测'), async () => {
            check.disabled = true;
            settingsNotice(t('正在检测目录…'));
            try {
                const result = await request('/manage/settings/check-directory', { ID: saved.ID });
                if (box.isConnected && !check.hidden) settingsNotice(t('目录检测通过'), false, result);
            } catch (err) {
                if (box.isConnected && !check.hidden) settingsNotice(err.message, true, err.problem, check);
            } finally {
                check.disabled = false;
            }
        });
        function updateSummary() {
            check.hidden = saved?.Type !== 'local' || list.value !== 'local' || pathInput.value.trim() !== saved.Path;
            title.textContent = nameInput.value.trim() || t('新目录');
            location.textContent = [t(typeLabel[list.value]), pathInput.value.trim()].filter(Boolean).join(' · ');
        }
        const actions = element('div', undefined, 'destination-actions');
        const edit = button('', () => {
            editor.hidden = !editor.hidden;
            updateEditButton();
            if (!editor.hidden) nameInput.focus();
        });
        edit.setAttribute('aria-controls', editor.id);
        function updateEditButton() {
            edit.textContent = t(editor.hidden ? '编辑' : '收起');
            edit.setAttribute('aria-expanded', String(!editor.hidden));
        }
        const remove = button(t('移除此目录'), () => box.remove(), 'danger');
        remove.disabled = !!item.Protected;
        if (remove.disabled) remove.title = t('默认下载目录不可移除');
        actions.append(check, edit, remove);
        summary.append(details, actions);
        box.append(summary, editor);
        $('destination-settings-list').append(box);
        editor.addEventListener('input', updateSummary);
        updateSummary();
        updateEditButton();
        syncType();
        if (!item.ID) nameInput.focus();
    }

    function destinationRows() {
        return Array.from($('destination-settings-list').querySelectorAll('.destination-row'));
    }

    function readDestination(row) {
        const field = name => row.querySelector('[name="' + name + '"]');
        return { ID: row.dataset.id, Name: field('name').value.trim(), Type: field('kind').value, Path: field('path').value.trim(),
            Username: field('username').value.trim(), Password: field('password').value,
            AllowPlainHTTP: field('plain').checked,
            StageBeforeSaving: field('kind').value !== 'webdav' && field('stage').checked };
    }

    function readSettings(data = new FormData(form)) {
        return {
            Telegram: { APIID: Number(data.get('api-id')), APIHash: data.get('api-hash') || '' },
            Destinations: destinationRows().map(readDestination),
            ConcurrentDownloads: Number(data.get('files')),
        };
    }

    function renderSettings(saved) {
        const first = !settings;
        settings = saved;
        $('language').value = activeLanguage;
        form.elements['api-id'].value = saved.apiID || '';
        form.elements['api-hash'].value = '';
        form.elements['api-hash'].placeholder = saved.hasAPIHash ? t('已设置，留空则保留') : '';
        for (const field of $('settings-telegram').querySelectorAll('input')) field.disabled = saved.demo;
        $('destination-settings-list').replaceChildren();
        for (const item of saved.destinations) addRow(item);
        $('concurrent-downloads').value = saved.concurrentDownloads || 5;
        baseline = readSettings();
        if (first) {
            $('save-settings').disabled = false;
            cancel.disabled = false;
        }
    }

    function settingsNotice(message, error = false, problem, retry) {
        const node = $('settings-notice');
        renderNotice(node, message, error, problem);
        if (problem?.commands?.length) {
            const command = node.querySelector('pre');
            const copy = button(t('复制命令'), async () => {
                try {
                    await navigator.clipboard.writeText(command.textContent);
                    copy.textContent = t('已复制');
                } catch {
                    const selection = window.getSelection();
                    selection.selectAllChildren(command);
                    copy.textContent = t(document.execCommand('copy') ? '已复制' : '请手动复制选中的命令');
                }
            });
            const actions = element('div', undefined, 'settings-buttons');
            actions.append(copy, retry ? button(t('重新检测'), () => retry.click())
                : button(t('重新检测并保存'), () => form.requestSubmit()));
            node.append(actions);
        }
        if (!node.closest('[hidden]')) node.scrollIntoView({ block: 'nearest' });
    }

    async function loadSettings() {
        try {
            const saved = await request('/manage/settings');
            if (resumeAfterLogin) {
                resumeAfterLogin = false;
                if (JSON.stringify(saved) === JSON.stringify(settings)) {
                    settingsNotice(t('已恢复未保存的设置，请重新检测并保存。'));
                    return true;
                }
            }
            renderSettings(saved);
            return true;
        } catch (err) {
            settingsNotice(err.message, true, err.problem);
            return false;
        }
    }

    async function save(params) {
        let result;
        try {
            result = await request('/manage/settings', params, 'PUT');
        } catch (err) {
            resumeAfterLogin = !session && !!params.Destinations;
            throw err;
        }
        if (!result.reloading) {
            if (await loadSettings()) settingsNotice(t('设置已保存'));
            return;
        }
        settingsNotice(t('已保存，正在重新加载设置…'));
        for (let i = 0; i < 50; i++) {
            await new Promise(resolve => setTimeout(resolve, 300));
            try {
                const current = await request('/manage/settings');
                if (current.applying) continue;
                if (params.Telegram && current.apiID !== params.Telegram.APIID) continue;
                if (params.Destinations && current.destinations.length !== params.Destinations.length) continue;
                if (params.Destinations && params.Destinations.some((row, i) => {
                    const saved = current.destinations[i];
                    return saved.ID !== row.ID || !!saved.StageBeforeSaving !== row.StageBeforeSaving;
                })) continue;
                if (params.ConcurrentDownloads && current.concurrentDownloads !== params.ConcurrentDownloads) continue;
                if (!await start()) continue;
                renderSettings(current);
                settingsNotice(t('设置已保存'));
                return;
            } catch {
                // The loopback listener is briefly recycled when applying settings.
            }
        }
        settingsNotice(t('暂时无法重新连接，请稍后刷新。'), true);
    }

    $('language').addEventListener('change', () => {
        const drafts = destinationRows().map(row => {
            const existing = settings.destinations.find(item => item.ID === row.dataset.id);
            return { item: { ...existing, ...readDestination(row) }, expanded: !row.querySelector('fieldset').hidden };
        });
        applyLanguage($('language').value);
        queueFingerprint = '';
        fillAccountButtons();
        syncAccount(session.account);
        $('title').textContent = t(labels.settings);
        form.elements['api-hash'].placeholder = settings?.hasAPIHash ? t('已设置，留空则保留') : '';
        $('destination-settings-list').replaceChildren();
        for (const { item, expanded } of drafts) addRow(item, expanded);
        settingsNotice('');
    });
    $('add-destination').addEventListener('click', () => { if (settings) addRow({}); });
    cancel.addEventListener('click', () => {
        renderSettings(settings);
        settingsNotice(t('已取消未保存的更改'));
    });
    submit(form, async data => {
        if (!form.checkValidity()) {
            settingsNotice(t('请检查设置中的输入格式'), true);
            return;
        }
        const edited = readSettings(data);
        const params = Object.fromEntries(Object.entries(edited).filter(([key, value]) => JSON.stringify(baseline[key]) !== JSON.stringify(value)));
        if (!Object.keys(params).length) {
            settingsNotice(t('没有未保存的更改'));
            return;
        }
        settingsNotice(t('正在保存设置…'));
        cancel.disabled = true;
        try {
            await save(params);
        } finally {
            cancel.disabled = false;
        }
    }, settingsNotice);
    document.addEventListener('settings-open', loadSettings);
})();
