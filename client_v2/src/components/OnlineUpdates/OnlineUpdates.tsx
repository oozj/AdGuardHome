import { createSignal, For, onMount, onCleanup, Show } from 'solid-js';
import cn from 'clsx';

import { getClusterNodes, getClusterRelease, getRollout, startRollout } from 'panel/api/generated';
import type { ClusterNode, Rollout } from 'panel/api/model';
import intl from 'panel/common/intl';
import { Button } from 'panel/common/ui/Button';
import { ConfirmDialog } from 'panel/common/ui/ConfirmDialog';
import { nodeLabel } from 'panel/helpers/nodeLabel';
import theme from 'panel/lib/theme';
import { addErrorToast } from 'panel/stores/toasts';

import s from '../ConfigSync/ConfigSync.module.pcss';

export const OnlineUpdates = () => {
    const [nodes, setNodes] = createSignal<ClusterNode[]>([]);
    const [primary, setPrimary] = createSignal<boolean>();
    const [checking, setChecking] = createSignal(false);

    const [latest, setLatest] = createSignal('');
    const [selected, setSelected] = createSignal('');
    const [progress, setProgress] = createSignal<Rollout>({});
    const [reconnecting, setReconnecting] = createSignal(false);
    const running = () => progress().state === 'running';
    const disabled = () => checking() || running() || !latest() || !primary();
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
        setPrimary(data.role === 'primary');
        return data.role === 'primary';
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
        if (checking() || running()) return;
        setChecking(true);
        setLatest('');
        try {
            if (!(await refreshNodes())) return;
            await Promise.all([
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

    onMount(() => void refresh());

    return (
        <div class={theme.layout.container}>
            <div class={cn(theme.layout.containerIn, theme.layout.containerIn_one_col)}>
                <div class={s.row}>
                    <h1 class={cn(theme.layout.title, theme.title.h4, theme.title.h3_tablet)}>
                        {intl.getMessage('cluster_updates')}
                    </h1>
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
                <section class={s.section}>
                    <Show when={primary() === false}>
                        <p class={theme.text.t2}>{intl.getMessage('cluster_primary_required')}</p>
                    </Show>
                    <Show when={primary()}>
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
                                            disabled() || !node.version || node.version === latest()
                                        }
                                        onClick={() => setSelected(node.id)}
                                    >
                                        {latest() && node.version === latest()
                                            ? intl.getMessage('cluster_current')
                                            : intl.getMessage('cluster_update')}
                                    </Button>
                                </div>
                            )}
                        </For>
                        <div class={s.actions}>
                            <Button
                                compact
                                disabled={
                                    disabled() || !nodes().some((node) => node.version !== latest())
                                }
                                onClick={() => setSelected('all')}
                            >
                                {intl.getMessage('cluster_update_all')}
                            </Button>
                            <span class={theme.text.t3} role="status">
                                {progressMessage()}
                            </span>
                        </div>
                    </Show>
                </section>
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
            </div>
        </div>
    );
};
