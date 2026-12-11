(() => {
    'use strict';

    const panel = $('channel-monitors');
    const list = $('monitor-list');
    const add = $('add-monitor');
    const mediaTypes = { image: '图片', video: '视频', audio: '音频', file: '其他文件' };
    let loading = 0;

    function available() {
        return activePage === 'account' && session?.account?.Step === 'ready' && !session.demo;
    }

    function peerLabel(kind, broadcast) {
        return t({ channel: broadcast ? '频道' : '超级群组', chat: '普通群组', user: '私聊', self: '收藏夹' }[kind]);
    }

    async function load() {
        const id = ++loading;
        const owner = accountKey;
        panel.hidden = !available();
        if (panel.hidden) {
            list.replaceChildren();
            return;
        }
        try {
            const rules = await request(accountURL('/manage/monitors', owner));
            if (id !== loading || !available()) return;
            list.replaceChildren(...rules.map(rule => row(rule)));
            add.disabled = false;
            if (!rules.length) list.append(element('p', t('暂无自动下载会话'), 'muted'));
        } catch (err) {
            if (id === loading && available()) notice(err.message, true);
        }
    }

    function row(rule, draft = false) {
        const owner = accountKey;
        const box = element('div', undefined, 'destination-row monitor-row');
        box.classList.toggle('monitor-draft', draft);
        box.dataset.key = rule.Key;
        const summary = element('div', undefined, 'destination-summary');
        const details = element('div', undefined, 'destination-details');
        const targetIDs = rule.Targets || [];
        const selected = targetIDs.map(id => session.destinations.find(d => d.ID === id)?.Name || id);
        const selectedTypes = rule.MediaTypes ?? Object.keys(mediaTypes);
        const enabled = selected.length > 0 && selectedTypes.length > 0;
        const sourceType = peerLabel(rule.Kind, rule.Broadcast);
        details.append(element('strong', rule.Title), element('span', [sourceType, selected.join('、')].filter(Boolean).join(' · '), 'muted'));
        if (rule.MediaTypes?.length) {
            details.append(element('span', rule.MediaTypes.map(kind => t(mediaTypes[kind])).join('、'), 'muted'));
        }
        if (!enabled) details.append(element('span', t('不自动下载'), 'muted'));
        if (enabled && rule.DeleteAfter) details.append(element('span', t('下载后删除原消息'), 'muted'));
        const actions = element('div', undefined, 'destination-actions');
        const editor = element('form', undefined, 'destination-editor');
        editor.id = 'monitor-editor-' + encodeURIComponent(rule.Key);
        editor.hidden = !draft;
        const edit = button(t(draft ? '收起' : '编辑'), () => {
            editor.hidden = !editor.hidden;
            edit.textContent = t(editor.hidden ? '编辑' : '收起');
            edit.setAttribute('aria-expanded', String(!editor.hidden));
        });
        edit.setAttribute('aria-controls', editor.id);
        edit.setAttribute('aria-expanded', String(!editor.hidden));
        const remove = button(t('移除会话'), async () => {
            if (draft) {
                box.remove();
                add.disabled = false;
                if (!list.querySelector('.monitor-row')) list.append(element('p', t('暂无自动下载会话'), 'muted'));
                return;
            }
            remove.disabled = true;
            try {
                await request(accountURL('/manage/monitors', owner), { Key: rule.Key }, 'DELETE');
                await load();
            } catch (err) {
                notice(err.message, true);
                remove.disabled = false;
            }
        }, 'danger');
        actions.append(edit, remove);
        summary.append(details, actions);
        box.append(summary);
        if (rule.Error) box.append(element('p', t(rule.Error), 'error'));

        editor.append(element('strong', t('下载目录')));
        const targets = element('div', undefined, 'monitor-targets');
        for (const dest of session.destinations) {
            const label = element('label');
            const input = element('input');
            input.type = 'checkbox';
            input.name = 'target';
            input.value = dest.ID;
            input.checked = targetIDs.includes(dest.ID);
            label.append(input, document.createTextNode(dest.Name));
            targets.append(label);
        }
        const types = element('fieldset', undefined, 'monitor-types');
        types.append(element('legend', t('下载类型')));
        const typeOptions = element('div', undefined, 'monitor-targets');
        for (const [kind, text] of Object.entries(mediaTypes)) {
            const label = element('label');
            const input = element('input');
            input.type = 'checkbox';
            input.name = 'media-type';
            input.value = kind;
            input.checked = selectedTypes.includes(kind);
            label.append(input, document.createTextNode(t(text)));
            typeOptions.append(label);
        }
        types.append(typeOptions);
        const cleanup = element('label', undefined, 'monitor-delete-option');
        const checkbox = element('input');
        checkbox.type = 'checkbox';
        checkbox.name = 'delete-after';
        checkbox.checked = rule.DeleteAfter;
        const cleanupLabel = ['chat', 'user', 'self'].includes(rule.Kind)
            ? '全部目录保存成功后从我的会话删除该条消息'
            : '全部目录保存成功后删除该条原消息';
        cleanup.append(checkbox, document.createTextNode(t(cleanupLabel)));
        const saveActions = element('div', undefined, 'settings-buttons');
        const save = element('button', t('保存'), 'primary');
        save.type = 'submit';
        saveActions.append(save);
        editor.append(targets, types, element('small', t('下载目录或下载类型留空时，此会话不自动下载。'), 'muted'),
            cleanup, saveActions);
        box.append(editor);
        submit(editor, async data => {
            const selected = data.getAll('target');
            const media = data.getAll('media-type');
            await request(accountURL('/manage/monitors', owner), {
                Key: rule.Key, Targets: selected, DeleteAfter: data.has('delete-after'), MediaTypes: media,
            }, 'PUT');
            await load();
            notice(t('设置已保存'));
        });
        return box;
    }

    add.addEventListener('click', async () => {
        const owner = accountKey;
        add.disabled = true;
        try {
            const items = await request(accountURL('/manage/dialogs?picker=monitor', owner));
            if (!available() || owner !== accountKey) return;
            const picked = new Set(Array.from(list.querySelectorAll('.monitor-row'), el => el.dataset.key));
            const search = $('monitor-search');
            const options = $('monitor-options');
            const dialog = $('monitor-picker');
            const useLink = $('monitor-use-link');
            search.value = '';
            const choose = (key, title, kind, broadcast) => {
                const targets = session.destinations.slice(0, 1).map(dest => dest.ID);
                if (!list.querySelector('.monitor-row')) list.replaceChildren();
                list.append(row({ Key: key, Title: title, Kind: kind, Broadcast: broadcast, Targets: targets, DeleteAfter: false }, true));
                add.disabled = true;
                dialog.close();
            };
            useLink.onclick = () => {
                const ref = search.value.trim();
                choose(ref, ref);
            };
            const paint = () => {
                const ref = search.value.trim();
                const query = ref.toLocaleLowerCase();
                useLink.hidden = !/^(@[a-z]|(?:https?:\/\/)?t\.me\/)/i.test(ref);
                const entries = items.filter(item => !picked.has(item.key) &&
                    (item.title + ' ' + item.key).toLocaleLowerCase().includes(query));
                options.replaceChildren(...entries.map(item => button(
                    [item.title, peerLabel(item.kind, item.broadcast), item.key.split(':')[1]].filter(Boolean).join(' · '),
                    () => choose(item.key, item.title, item.kind, item.broadcast),
                )));
                if (!entries.length && useLink.hidden) options.append(element('p', t('没有可添加的会话')));
            };
            search.oninput = paint;
            paint();
            dialog.showModal();
            search.focus();
        } catch (err) {
            if (available()) notice(err.message, true);
        } finally {
            add.disabled = false;
        }
    });

    document.addEventListener('account-monitors', load);
    if (available()) void load();
})();
