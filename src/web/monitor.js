(() => {
    'use strict';

    const panel = $('channel-monitors');
    const list = $('monitor-list');
    const add = $('add-monitor');
    let loading = 0;

    function available() {
        return activePage === 'account' && session?.account?.Step === 'ready' && !session.demo;
    }

    async function load() {
        const id = ++loading;
        panel.hidden = !available();
        if (panel.hidden) {
            list.replaceChildren();
            return;
        }
        try {
            const rules = await request('/manage/monitors');
            if (id !== loading || !available()) return;
            list.replaceChildren(...rules.map(rule => row(rule)));
            add.disabled = false;
            if (!rules.length) list.append(element('p', t('暂无自动下载频道'), 'muted'));
        } catch (err) {
            if (id === loading && available()) notice(err.message, true);
        }
    }

    function row(rule, draft = false) {
        const box = element('div', undefined, 'destination-row monitor-row');
        box.classList.toggle('monitor-draft', draft);
        box.dataset.key = rule.Key;
        const summary = element('div', undefined, 'destination-summary');
        const details = element('div', undefined, 'destination-details');
        const selected = rule.Targets.map(id => session.destinations.find(d => d.ID === id)?.Name || id);
        details.append(element('strong', rule.Title), element('span', selected.join('、'), 'muted'));
        if (rule.DeleteAfter) details.append(element('span', t('下载后删除原消息'), 'muted'));
        const actions = element('div', undefined, 'destination-actions');
        const editor = element('form', undefined, 'destination-editor');
        editor.id = 'monitor-editor-' + rule.Key.replace(':', '-');
        editor.hidden = !draft;
        const edit = button(t(draft ? '收起' : '编辑'), () => {
            editor.hidden = !editor.hidden;
            edit.textContent = t(editor.hidden ? '编辑' : '收起');
            edit.setAttribute('aria-expanded', String(!editor.hidden));
        });
        edit.setAttribute('aria-controls', editor.id);
        edit.setAttribute('aria-expanded', String(!editor.hidden));
        const remove = button(t('移除频道'), async () => {
            if (draft) {
                box.remove();
                add.disabled = false;
                if (!list.querySelector('.monitor-row')) list.append(element('p', t('暂无自动下载频道'), 'muted'));
                return;
            }
            remove.disabled = true;
            try {
                await request('/manage/monitors', { Key: rule.Key }, 'DELETE');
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

        editor.append(element('strong', t('保存目录')));
        const targets = element('div', undefined, 'monitor-targets');
        for (const dest of session.destinations) {
            const label = element('label');
            const input = element('input');
            input.type = 'checkbox';
            input.name = 'target';
            input.value = dest.ID;
            input.checked = rule.Targets.includes(dest.ID);
            label.append(input, document.createTextNode(dest.Name));
            targets.append(label);
        }
        const cleanup = element('label', undefined, 'monitor-delete-option');
        const checkbox = element('input');
        checkbox.type = 'checkbox';
        checkbox.name = 'delete-after';
        checkbox.checked = rule.DeleteAfter;
        cleanup.append(checkbox, document.createTextNode(t('全部目录保存成功后删除该条原消息')));
        const saveActions = element('div', undefined, 'settings-buttons');
        const save = element('button', t('保存'), 'primary');
        save.type = 'submit';
        saveActions.append(save);
        editor.append(targets, cleanup, saveActions);
        box.append(editor);
        submit(editor, async data => {
            const selected = data.getAll('target');
            if (!selected.length) throw new Error(t('请选择频道和至少一个保存目录'));
            await request('/manage/monitors', {
                Key: rule.Key, Targets: selected, DeleteAfter: data.has('delete-after'),
            }, 'PUT');
            await load();
            notice(t('设置已保存'));
        });
        return box;
    }

    add.addEventListener('click', async () => {
        add.disabled = true;
        try {
            const items = await request('/manage/dialogs?channels=1');
            if (!available()) return;
            const picked = new Set(Array.from(list.querySelectorAll('.monitor-row'), el => el.dataset.key));
            const search = $('monitor-search');
            const options = $('monitor-options');
            const dialog = $('monitor-picker');
            search.value = '';
            const paint = () => {
                const query = search.value.trim().toLocaleLowerCase();
                const entries = items.filter(item => !picked.has(item.key) &&
                    (item.title + ' ' + item.key).toLocaleLowerCase().includes(query));
                options.replaceChildren(...entries.map(item => button(item.title, () => {
                    const targets = session.destinations.slice(0, 1).map(dest => dest.ID);
                    if (!list.querySelector('.monitor-row')) list.replaceChildren();
                    list.append(row({ Key: item.key, Title: item.title, Targets: targets, DeleteAfter: false }, true));
                    add.disabled = true;
                    dialog.close();
                })));
                if (!entries.length) options.append(element('p', t('没有可添加的频道')));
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
