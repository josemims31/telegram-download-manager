(() => {
    'use strict';
    let settings;
    let pickerField;
    let pickerPath = '';
    let pickerStack = [];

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

    function addRow(item) {
        const box = element('div', undefined, 'destination-row');
        box.dataset.id = item.ID || 'dir-' + crypto.getRandomValues(new Uint32Array(2)).join('-');
        const editor = element('fieldset', undefined, 'destination-editor');
        editor.id = 'destination-editor-' + box.dataset.id;
        editor.hidden = !!item.ID;
        const name = createField('名称', 'name', item.Name);
        const nameInput = name.querySelector('input');
        const type = element('label', t('类型'));
        const list = element('select');
        list.name = 'kind';
        list.replaceChildren(...Object.entries(typeLabel).filter(([value]) => !settings.demo || value === 'local')
            .map(([value, label]) => new Option(t(label), value)));
        list.value = item.Type || 'local';
        type.append(list);
        const path = createField('路径', 'path', item.Path);
        const pathInput = path.querySelector('input');
        const pick = button(t('选择本地目录'), () => {
            pickerField = pathInput;
            pickerStack = [];
            $('local-path-picker').showModal();
            void paintFolders('');
        });
        const username = createField('账号', 'username', item.Username);
        const password = createField('密码', 'password', '', 'password');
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
        staging.append(stage, document.createTextNode(t('先暂存到本地')));
        const stageNote = element('p', t('WebDAV 下载会先暂存到本地。'), 'muted');
        const remote = element('div', undefined, 'fields');
        remote.append(username, password);
        function syncType() {
            remote.hidden = list.value === 'local';
            plain.hidden = list.value !== 'webdav';
            staging.hidden = list.value === 'webdav';
            stageNote.hidden = list.value !== 'webdav';
            pick.hidden = list.value !== 'local';
            pathInput.placeholder = list.value === 'smb' ? '//nas/share/folder'
                : list.value === 'webdav' ? 'https://dav.example.net/folder/' : '';
        }
        list.addEventListener('change', syncType);
        const fields = element('div', undefined, 'fields');
        fields.append(name, type);
        const editorActions = element('div', undefined, 'settings-buttons');
        editorActions.append(pick);
        editor.append(fields, path, remote, plain, staging, stageNote, editorActions);

        const summary = element('div', undefined, 'destination-summary');
        const details = element('div', undefined, 'destination-details');
        const title = element('strong');
        const location = element('span', undefined, 'muted');
        details.append(title, location);
        function updateSummary() {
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
        if (remove.disabled) remove.title = t('默认保存目录不可移除');
        actions.append(edit, remove);
        summary.append(details, actions);
        box.append(summary, editor);
        $('destination-settings-list').append(box);
        editor.addEventListener('input', updateSummary);
        updateSummary();
        updateEditButton();
        syncType();
        if (!item.ID) nameInput.focus();
    }

    async function paintFolders(path) {
        pickerPath = path;
        $('local-picker-path').textContent = path || t('选择本地目录');
        $('local-picker-up').disabled = !path;
        $('local-picker-select').disabled = !path;
        const box = $('local-picker-options');
        box.replaceChildren();
        try {
            const list = await request('/manage/local-folders?' + new URLSearchParams({ path }));
            if (pickerPath !== path || !$('local-path-picker').open) return;
            for (const folder of list || []) {
                box.append(button(folder, () => {
                    pickerStack.push(path);
                    void paintFolders(folder);
                }));
            }
            if (!list?.length) box.append(element('p', t('目录为空或没有可进入的子文件夹。')));
        } catch (err) {
            box.append(element('p', err.message, 'error'));
        }
    }

    $('local-picker-up').onclick = () => paintFolders(pickerStack.pop() || '');
    $('local-picker-close').onclick = () => $('local-path-picker').close();
    $('local-picker-select').onclick = () => {
        if (pickerField && pickerPath) {
            pickerField.value = pickerPath;
            pickerField.dispatchEvent(new Event('input', { bubbles: true }));
        }
        $('local-path-picker').close();
    };

    async function loadSettings() {
        try {
            settings = await request('/manage/settings');
            $('language').value = activeLanguage;
            const form = $('settings-telegram');
            form.elements['api-id'].value = settings.apiID || '';
            form.elements['api-hash'].value = '';
            form.elements['api-hash'].placeholder = settings.hasAPIHash ? t('已设置，留空则保留') : '';
            for (const field of form.querySelectorAll('input, button')) field.disabled = settings.demo;
            $('destination-settings-list').replaceChildren();
            settings.destinations.forEach(addRow);
            $('download-threads').value = settings.downloadThreads || 8;
            $('concurrent-downloads').value = settings.concurrentDownloads || 5;
            const mode = $('settings-update-mode');
            mode.value = settings.updateMode;
            mode.querySelector('option[value="install"]').disabled = !settings.canInstall;
            const hint = $('update-install-prerequisites');
            hint.textContent = (settings.installPrerequisites || []).map(message => t(message)).join(' ');
            hint.hidden = !hint.textContent;
            session.canInstall = settings.canInstall;
            $('update-mode').textContent = t(mode.selectedOptions[0]?.textContent);
            await readUpdate();
        } catch (err) {
            notice(err.message, true);
        }
    }

    async function save(params) {
        const result = await request('/manage/settings', params, 'PUT');
        if (!result.reloading) { notice(t('设置已保存')); return; }
        notice(t('已保存，正在重新加载设置…'));
        for (let i = 0; i < 50; i++) {
            await new Promise(resolve => setTimeout(resolve, 300));
            try {
                const current = await request('/manage/settings');
                if (params.Telegram && current.apiID !== params.Telegram.APIID) continue;
                if (params.Destinations && current.destinations.length !== params.Destinations.length) continue;
                if (params.Destinations && params.Destinations.some((row, i) => {
                    const saved = current.destinations[i];
                    return saved.ID !== row.ID || !!saved.StageBeforeSaving !== row.StageBeforeSaving;
                })) continue;
                if (params.UpdateMode && current.updateMode !== params.UpdateMode) continue;
                if (params.DownloadThreads && current.downloadThreads !== params.DownloadThreads) continue;
                if (params.ConcurrentDownloads && current.concurrentDownloads !== params.ConcurrentDownloads) continue;
                if (i < 3) continue;
                await start();
                notice(t('设置已保存'));
                return;
            } catch {
                // The loopback listener is briefly recycled when applying settings.
            }
        }
        notice(t('暂时无法重新连接，请稍后刷新。'), true);
    }

    $('language').addEventListener('change', () => {
        applyLanguage($('language').value);
        queueFingerprint = '';
        syncAccount(session.account);
        renderPage();
    });
    $('add-destination').addEventListener('click', () => { if (settings) addRow({}); });
    submit($('settings-telegram'), async form => save({
        Telegram: { APIID: Number(form.get('api-id')), APIHash: form.get('api-hash') },
    }));
    submit($('settings-destinations'), async () => {
        const destinations = [...$('destination-settings-list').querySelectorAll('.destination-row')].map(row => {
            const field = name => row.querySelector('[name="' + name + '"]').value.trim();
            return { ID: row.dataset.id, Name: field('name'), Type: field('kind'), Path: field('path'),
                Username: field('username'), Password: row.querySelector('[name="password"]').value,
                AllowPlainHTTP: row.querySelector('[name="plain"]').checked,
                StageBeforeSaving: field('kind') !== 'webdav' && row.querySelector('[name="stage"]').checked };
        });
        await save({ Destinations: destinations });
    });
    submit($('settings-updates'), async () => save({ UpdateMode: $('settings-update-mode').value }));
    submit($('settings-download'), async form => save({
        DownloadThreads: Number(form.get('threads')), ConcurrentDownloads: Number(form.get('files')),
    }));
    document.addEventListener('settings-open', loadSettings);
})();
