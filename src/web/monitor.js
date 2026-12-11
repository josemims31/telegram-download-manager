(() => {
    'use strict';

    const panel = $('channel-monitors');
    const list = $('monitor-list');
    const add = $('add-monitor');
    const mediaTypes = { image: '图片', video: '视频', audio: '音频', file: '其他文件' };
    let loading = 0;

    function available() {
        return activePage === 'account' && session && !session.demo;
    }

    function updateAddButton() {
        add.disabled = session?.account?.Step !== 'ready' || !!list.querySelector('.monitor-draft');
    }

    function peerLabel(kind, broadcast) {
        return t({ channel: broadcast ? '频道' : '超级群组', chat: '普通群组', user: '私聊', self: '收藏夹' }[kind]);
    }

    async function load() {
        const id = ++loading;
        panel.hidden = !available();
        if (panel.hidden) {
            list.replaceChildren();
            return;
        }
        updateAddButton();
        try {
            const rules = await request('/manage/monitors?all=1');
            if (id !== loading || !available()) return;
            list.replaceChildren(...rules.map(rule => row(rule)));
            updateAddButton();
            if (!rules.length) list.append(element('p', t('暂无自动下载会话'), 'muted'));
        } catch (err) {
            if (id === loading && available()) notice(err.message, true);
        }
    }

    function row(rule, draft = false) {
        const owner = rule.Account;
        const account = session.accounts.find(item => item.Key === owner);
        const editable = account?.Step === 'ready';
        const box = element('div', undefined, 'destination-row monitor-row');
        box.classList.toggle('monitor-draft', draft);
        box.dataset.account = owner;
        box.dataset.key = rule.Key;
        const summary = element('div', undefined, 'destination-summary');
        const details = element('div', undefined, 'destination-details');
        const targetIDs = rule.Targets || [];
        const selected = targetIDs.map(id => session.destinations.find(d => d.ID === id)?.Name || id);
        const selectedTypes = rule.MediaTypes ?? Object.keys(mediaTypes);
        const helpers = rule.Helpers || [];
        const enabled = selected.length > 0 && selectedTypes.length > 0;
        const description = [rule.AccountName || accountDisplayName(account), rule.Title,
            peerLabel(rule.Kind, rule.Broadcast), selected.join('、')];
        if (rule.MediaTypes?.length) {
            description.push(rule.MediaTypes.map(kind => t(mediaTypes[kind])).join('、'));
        }
        if (!enabled) description.push(t('不自动下载'));
        if (enabled && rule.DeleteAfter) description.push(t('下载后删除原消息'));
        if (helpers.length) {
            description.push(t('协作账号：{names}', {
                names: helpers.map(item => item.Name || t('Telegram 账号 {id}', { id: item.ID })).join('、'),
            }));
        }
        details.append(element('span', description.filter(Boolean).join(' · ')));
        const actions = element('div', undefined, 'destination-actions');
        const editor = element('form', undefined, 'destination-editor');
        editor.id = 'monitor-editor-' + encodeURIComponent(owner) + '-' + encodeURIComponent(rule.Key);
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
                updateAddButton();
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
        edit.disabled = !editable;
        remove.disabled = !editable;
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

        const collaborators = element('fieldset', undefined, 'monitor-types');
        collaborators.append(element('legend', t('协作账号')));
        if (rule.Kind === 'channel' || !rule.Kind) {
            const accounts = new Map(session.accounts.filter(item =>
                item.Key !== owner && item.Step === 'ready' && item.UserID
            ).map(item => [item.UserID, accountDisplayName(item)]));
            const chosen = new Set(helpers.map(item => item.ID));
            for (const item of helpers) {
                if (!accounts.has(item.ID)) {
                    const name = item.Name || t('Telegram 账号 {id}', { id: item.ID });
                    accounts.set(item.ID, t('{name}（不在线）', { name }));
                }
            }
            const options = element('div', undefined, 'monitor-targets');
            for (const [id, name] of accounts) {
                const label = element('label');
                const input = element('input');
                input.type = 'checkbox';
                input.name = 'helper';
                input.value = String(id);
                input.checked = chosen.has(id);
                label.append(input, document.createTextNode(name));
                options.append(label);
            }
            collaborators.append(accounts.size ? options :
                element('small', t('登录其他 Telegram 账号后即可选择。'), 'muted'));
        } else {
            collaborators.append(element('small', t('只有频道和超级群组支持协同下载'), 'muted'));
        }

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
            collaborators, cleanup, saveActions);
        box.append(editor);
        submit(editor, async data => {
            const selected = data.getAll('target');
            const media = data.getAll('media-type');
            await request(accountURL('/manage/monitors', owner), {
                Key: rule.Key, Targets: selected, DeleteAfter: data.has('delete-after'), MediaTypes: media,
                Helpers: data.getAll('helper').map(Number),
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
            const picked = new Set(Array.from(list.querySelectorAll('.monitor-row'))
                .filter(el => el.dataset.account === owner).map(el => el.dataset.key));
            const search = $('monitor-search');
            const options = $('monitor-options');
            const dialog = $('monitor-picker');
            const useLink = $('monitor-use-link');
            search.value = '';
            const choose = (key, title, kind, broadcast) => {
                const targets = session.destinations.slice(0, 1).map(dest => dest.ID);
                if (!list.querySelector('.monitor-row')) list.replaceChildren();
                list.append(row({ Account: owner, Key: key, Title: title, Kind: kind, Broadcast: broadcast,
                    Targets: targets, DeleteAfter: false }, true));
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
            updateAddButton();
        }
    });

    document.addEventListener('account-monitors', load);
    document.addEventListener('monitor-account-selected', updateAddButton);
    if (available()) void load();
})();
