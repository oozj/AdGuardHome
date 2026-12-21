import { createSignal, For, onMount, onCleanup, Show } from 'solid-js';
import cn from 'clsx';
import copy from 'copy-to-clipboard';

import {
    configSyncNow,
    configSyncRegenerate,
    configSyncSave,
    configSyncStatus,
    getClusterNodes,
    getClusterRelease,
    getRollout,
    startRollout,
} from 'panel/api/generated';
import type { ConfigSyncStatus, ClusterNode, Rollout } from 'panel/api/model';
import intl from 'panel/common/intl';
import { Input } from 'panel/common/controls/Input';
import { Radio } from 'panel/common/controls/Radio';
import { Button } from 'panel/common/ui/Button';
import { ConfirmDialog } from 'panel/common/ui/ConfirmDialog';
import { PageLoader } from 'panel/common/ui/Loader';
import { nodeLabel } from 'panel/helpers/nodeLabel';
import theme from 'panel/lib/theme';
import { addErrorToast, addSuccessToast } from 'panel/stores/toasts';

import s from './ConfigSync.module.pcss';

type Role = ConfigSyncStatus['role'];

export const ConfigSync = () => {
    const [current, setCurrent] = createSignal<ConfigSyncStatus>();
    const [role, setRole] = createSignal<Role>('');
    const [links, setLinks] = createSignal<string[]>([]);
    const [draft, setDraft] = createSignal('');
    const [nodes, setNodes] = createSignal<ClusterNode[]>([]);
    const [busy, setBusy] = createSignal(false);
    const [rotate, setRotate] = createSignal(false);
    const [checking, setChecking] = createSignal(false);

    const [latest, setLatest] = createSignal('');
    const [selected, setSelected] = createSignal('');
    const [progress, setProgress] = createSignal<Rollout>({});
    const [reconnecting, setReconnecting] = createSignal(false);
    const running = () => progress().state === 'running';
    const disabled = () => busy() || checking() || running() || !latest() || dirty();
    let timer: number;
    let disposed = false;
    let failures = 0;
    onCleanup(() => {
        disposed = true;
        window.clearTimeout(timer);
    });

    const refreshNodes = async () => {
        const data = await getClusterNodes({ versions: true });
        const items = data.nodes || [];
        setNodes([...items.slice(1), ...items.slice(0, 1)]);
    };

    const poll = async () => {
        window.clearTimeout(timer);
        try {
            const wasRunning = running();
            const result = await getRollout();
            setProgress(result);
            failures = 0;
            setReconnecting(false);
            if (wasRunning) await refreshNodes();
        } catch (error) {
            failures += 1;
            if (!running() || failures >= 60) {
                setProgress({});
                setReconnecting(false);
                addErrorToast({ error });
                return;
            }
            setReconnecting(true);
        }
        if (!disposed && running()) timer = window.setTimeout(poll, 2000);
    };

    const install = async () => {
        const node = selected();
        const target = latest();
        if (!node || disabled()) return;
        setSelected('');
        setProgress({ state: 'running', node, target });
        try {
            await startRollout({ node, target });
            await poll();
        } catch (error) {
            setProgress({ state: 'failed', node, target });
            addErrorToast({ error });
        }
    };

    const progressMessage = () => {
        if (reconnecting()) return intl.getMessage('cluster_reconnecting');
        const node = nodeLabel(progress().node || 'local');
        const version = progress().target;
        switch (progress().state) {
            case 'running':
                return intl.getMessage('cluster_running', { node, version });
            case 'failed':
                return intl.getMessage('cluster_failed', { node });
            case 'done':
                return intl.getMessage('cluster_done', { version });
            default:
                return '';
        }
    };

    const refresh = async () => {
        if (current()?.role !== 'primary') return;
        setChecking(true);
        setLatest('');
        try {
            await Promise.all([
                refreshNodes(),
                poll(),
                getClusterRelease()
                    .then((release) => setLatest(release.version || ''))
                    .catch(() => setLatest('')),
            ]);
        } catch (error) {
            addErrorToast({ error });
        } finally {
            setChecking(false);
        }
    };

    const load = async (action = configSyncStatus, notify = false) => {
        if (busy()) return;
        setBusy(true);
        try {
            const result = await action();
            setCurrent(result);
            setRole(result.role);
            setLinks((result.peers || []).map((p) => p.link));
            setDraft('');
            if (notify) addSuccessToast(intl.getMessage('notify_updated'));
            void refresh();
        } catch (error) {
            addErrorToast({ error });
        } finally {
            setBusy(false);
        }
    };

    onMount(() => void load());

    const save = () => {
        const settings = {
            role: role(),
            links: role() === 'primary' ? [...links(), draft().trim()].filter(Boolean) : [],
        };
        return load(() => configSyncSave(settings), true);
    };

    const dirty = () =>
        role() !== current()?.role ||
        !!draft().trim() ||
        links().length !== (current()?.peers || []).length;

    return (
        <div class={theme.layout.container}>
            <div class={cn(theme.layout.containerIn, theme.layout.containerIn_one_col)}>
                <h1 class={cn(theme.layout.title, theme.title.h4, theme.title.h3_tablet)}>
                    {intl.getMessage('cluster_title')}
                </h1>
                <Show
                    when={current()}
                    fallback={
                        <Show
                            when={busy()}
                            fallback={
                                <Button compact onClick={() => void load()}>
                                    {intl.getMessage('refresh_btn')}
                                </Button>
                            }
                        >
                            <PageLoader />
                        </Show>
                    }
                >
                    <section class={s.section}>
                        <Radio<Role>
                            name="sync-role"
                            value={role()}
                            disabled={busy()}
                            handleChange={setRole}
                            options={[
                                { value: '', text: intl.getMessage('cluster_disabled') },
                                { value: 'primary', text: intl.getMessage('cluster_primary') },
                                { value: 'secondary', text: intl.getMessage('cluster_secondary') },
                            ]}
                        />
                        <Show when={role() === 'primary'}>
                            <p class={theme.text.t2}>{intl.getMessage('cluster_pair_hint')}</p>
                            <Input
                                type="password"
                                autocomplete="off"
                                disabled={busy()}
                                value={draft()}
                                label={intl.getMessage('cluster_link')}
                                onInput={(e) => setDraft(e.currentTarget.value)}
                            />
                            <For each={links()}>
                                {(link) => {
                                    const peer = () =>
                                        current()?.peers?.find((p) => p.link === link);
                                    return (
                                        <div class={s.row}>
                                            <div class={s.name}>
                                                {link.split('/control/')[0]}
                                                <Show when={peer()?.last_sync}>
                                                    <div class={theme.text.t3}>
                                                        {new Date(
                                                            peer().last_sync,
                                                        ).toLocaleString()}
                                                    </div>
                                                </Show>
                                                <Show when={peer()?.error}>
                                                    <div role="status">{peer().error}</div>
                                                </Show>
                                            </div>
                                            <Button
                                                compact
                                                variant="ghost"
                                                size="small"
                                                disabled={busy()}
                                                onClick={() =>
                                                    setLinks(links().filter((l) => l !== link))
                                                }
                                            >
                                                {intl.getMessage('remove')}
                                            </Button>
                                        </div>
                                    );
                                }}
                            </For>
                        </Show>
                        <Show when={role() === 'secondary'}>
                            <Show
                                when={current()?.link}
                                fallback={<p>{intl.getMessage('cluster_secondary_hint')}</p>}
                            >
                                <Input
                                    type="password"
                                    readonly
                                    label={intl.getMessage('cluster_link')}
                                    value={current().link}
                                />
                                <div class={s.actions}>
                                    <Button
                                        compact
                                        variant="secondary"
                                        onClick={() => {
                                            if (copy(current().link))
                                                addSuccessToast(intl.getMessage('cluster_copy_ok'));
                                        }}
                                    >
                                        {intl.getMessage('copy')}
                                    </Button>
                                    <Button
                                        compact
                                        disabled={busy()}
                                        variant="ghost"
                                        onClick={() => setRotate(true)}
                                    >
                                        {intl.getMessage('cluster_rotate')}
                                    </Button>
                                </div>
                            </Show>
                        </Show>
                        <div class={s.actions}>
                            <Button
                                compact
                                disabled={busy() || !dirty()}
                                onClick={() => void save()}
                            >
                                {intl.getMessage('save')}
                            </Button>
                            <Show when={current()?.role === 'primary' && role() === 'primary'}>
                                <Button
                                    compact
                                    variant="secondary"
                                    disabled={busy() || dirty() || !links().length}
                                    onClick={() =>
                                        void load(async () => {
                                            await configSyncNow();
                                            return configSyncStatus();
                                        }, true)
                                    }
                                >
                                    {intl.getMessage('cluster_push')}
                                </Button>
                            </Show>
                        </div>
                    </section>
                    <Show when={current()?.role === 'primary'}>
                        <section class={s.section}>
                            <div class={s.row}>
                                <h2 class={cn(theme.title.h5, theme.title.h4_tablet)}>
                                    {intl.getMessage('cluster_updates')}
                                </h2>
                                <Button
                                    compact
                                    variant="ghost"
                                    size="small"
                                    disabled={checking() || running()}
                                    onClick={() => void refresh()}
                                >
                                    {intl.getMessage('refresh_btn')}
                                </Button>
                            </div>
                            <p class={theme.text.t2}>{intl.getMessage('cluster_order')}</p>
                            <span class={theme.text.t3}>
                                {latest()
                                    ? intl.getMessage('cluster_latest', { version: latest() })
                                    : checking()
                                      ? '…'
                                      : intl.getMessage('cluster_no_release')}
                            </span>
                            <For each={nodes()}>
                                {(node) => (
                                    <div class={s.row}>
                                        <div class={s.name}>
                                            {nodeLabel(node.id)}
                                            <div class={theme.text.t3}>
                                                {node.version || intl.getMessage('cluster_offline')}
                                            </div>
                                        </div>
                                        <Button
                                            compact
                                            size="small"
                                            variant="secondary"
                                            disabled={
                                                disabled() ||
                                                !node.version ||
                                                node.version === latest()
                                            }
                                            onClick={() => setSelected(node.id)}
                                        >
                                            {intl.getMessage('cluster_update')}
                                        </Button>
                                    </div>
                                )}
                            </For>
                            <div class={s.actions}>
                                <Button
                                    compact
                                    disabled={
                                        disabled() ||
                                        !nodes().some((node) => node.version !== latest())
                                    }
                                    onClick={() => setSelected('all')}
                                >
                                    {intl.getMessage('cluster_update_all')}
                                </Button>
                                <span class={theme.text.t3} role="status">
                                    {progressMessage()}
                                </span>
                            </div>
                        </section>
                    </Show>
                </Show>
                <Show when={selected()}>
                    <ConfirmDialog
                        title={intl.getMessage('cluster_updates')}
                        text={intl.getMessage('cluster_confirm', {
                            node: nodeLabel(selected()),
                            version: latest(),
                        })}
                        buttonText={
                            selected() === 'all'
                                ? intl.getMessage('cluster_update_all')
                                : intl.getMessage('cluster_update')
                        }
                        cancelText={intl.getMessage('cancel')}
                        buttonVariant="primary"
                        submitDisabled={disabled()}
                        onClose={() => setSelected('')}
                        onConfirm={() => void install()}
                    />
                </Show>
                <Show when={rotate()}>
                    <ConfirmDialog
                        title={intl.getMessage('cluster_rotate')}
                        text={intl.getMessage('cluster_rotate_note')}
                        buttonText={intl.getMessage('cluster_rotate')}
                        cancelText={intl.getMessage('cancel')}
                        buttonVariant="danger"
                        onClose={() => setRotate(false)}
                        onConfirm={() => {
                            setRotate(false);
                            void load(configSyncRegenerate, true);
                        }}
                    />
                </Show>
            </div>
        </div>
    );
};
