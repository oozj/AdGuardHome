import { For, type JSX, createMemo, createSignal, onMount, Show } from 'solid-js';
import { useNavigate } from '@solidjs/router';
import cn from 'clsx';

import intl from 'panel/common/intl';
import { Switch } from 'panel/common/controls/Switch';
import { ConfirmDialog } from 'panel/common/ui/ConfirmDialog';
import { Icon } from 'panel/common/ui/Icon';
import { PageLoader } from 'panel/common/ui/Loader';
import { PlusButton } from 'panel/common/ui/PlusButton';
import { Table, type TableColumn } from 'panel/common/ui/Table';
import { Paths } from 'panel/components/Routes/Paths';
import { initSettings } from 'panel/stores/settings';
import { formatShortDateTime } from 'panel/helpers/helpers';
import {
    deleteUpstreamRuleGroup,
    getUpstreamRuleGroups,
    refreshAllUpstreamRuleGroups,
    refreshUpstreamRuleGroup,
    saveUpstreamRuleGroup,
    upstreamRulesState,
} from 'panel/stores/upstreamRules';
import theme from 'panel/lib/theme';

import type { UpstreamRuleGroup } from 'panel/api/model/upstreamRuleGroup';
import type { UpstreamRuleGroupKind } from 'panel/api/model/upstreamRuleGroupKind';
import { UpstreamRuleDialog } from './UpstreamRuleDialog';
import s from './UpstreamRules.module.pcss';

const countRules = (rules?: string) =>
    (rules || '').split('\n').filter((line) => line.trim() && !line.trim().startsWith('!')).length;

const Field = (props: { label: string; children: JSX.Element }) => (
    <div class={theme.table.cell}>
        <span class={theme.table.cellLabel}>{props.label}</span>
        <div class={theme.table.cellValue}>{props.children}</div>
    </div>
);

export const UpstreamRules = () => {
    const navigate = useNavigate();
    const [dialogVisible, setDialogVisible] = createSignal(false);
    const [dialogKind, setDialogKind] = createSignal<UpstreamRuleGroupKind>('subscription');
    const [selectedGroup, setSelectedGroup] = createSignal<UpstreamRuleGroup>();
    const [deleteTarget, setDeleteTarget] = createSignal<UpstreamRuleGroup>();

    onMount(() => {
        void Promise.all([initSettings(), getUpstreamRuleGroups()]);
    });

    const openAdd = (kind: UpstreamRuleGroupKind) => {
        setSelectedGroup(undefined);
        setDialogKind(kind);
        setDialogVisible(true);
    };

    const openEdit = (group: UpstreamRuleGroup) => {
        setSelectedGroup(group);
        setDialogKind(group.kind);
        setDialogVisible(true);
    };

    const columns = createMemo<TableColumn<UpstreamRuleGroup>[]>(() => [
        {
            key: 'name',
            header: { text: intl.getMessage('upstream_rule_groups') },
            width: 'minmax(0, 1fr)',
            accessor: 'name',
            sortable: false,
            render: (value: string, group) => (
                <div class={s.nameCell}>
                    <div class={s.groupText}>
                        <label for={`upstream_group_${group.id}`} class={theme.text.semibold}>
                            {value}
                        </label>
                        <div class={cn(s.secondary, theme.text.t3)} title={group.url}>
                            {group.kind === 'subscription'
                                ? intl.getMessage('upstream_rule_subscription')
                                : intl.getMessage('upstream_rule_custom')}
                        </div>
                        <Show when={group.url}>
                            <div class={cn(theme.text.t3, s.secondary)} title={group.url}>
                                {group.url}
                            </div>
                        </Show>
                        <Show when={group.last_error}>
                            <div class={cn(theme.text.t3, s.errorText)}>{group.last_error}</div>
                        </Show>
                        <Show
                            when={
                                upstreamRulesState.issues.filter(
                                    (issue) => issue.group_id === group.id,
                                ).length
                            }
                        >
                            {(count) => (
                                <div class={cn(theme.text.t3, s.errorText)}>
                                    {intl.getMessage('upstream_rule_issue_count', {
                                        count: count(),
                                    })}
                                </div>
                            )}
                        </Show>
                    </div>
                    <Switch
                        id={`upstream_group_${group.id}`}
                        checked={group.enabled}
                        disabled={upstreamRulesState.processingAction}
                        onChange={() =>
                            void saveUpstreamRuleGroup({ ...group, enabled: !group.enabled })
                        }
                    />
                </div>
            ),
        },
        {
            key: 'upstreams',
            header: { text: intl.getMessage('dns_server_addresses') },
            width: 'minmax(0, 1.35fr)',
            sortable: false,
            render: (_, group) => (
                <Field label={intl.getMessage('dns_server_addresses')}>
                    <div class={s.servers}>
                        <For each={group.upstreams || []}>{(server) => <span>{server}</span>}</For>
                    </div>
                </Field>
            ),
        },
        {
            key: 'rules',
            header: { text: intl.getMessage('rules_label') },
            accessor: (group) => group.rules_count ?? countRules(group.rules),
            width: 76,
            sortable: false,
            render: (value: number) => (
                <Field label={intl.getMessage('rules_label')}>{value}</Field>
            ),
        },
        {
            key: 'last_updated',
            header: { text: intl.getMessage('last_updated_label') },
            accessor: 'last_updated',
            width: 142,
            sortable: false,
            render: (value: string) => (
                <Field label={intl.getMessage('last_updated_label')}>
                    {value ? formatShortDateTime(value) : '—'}
                </Field>
            ),
        },
        {
            key: 'priority',
            header: { text: intl.getMessage('upstream_rule_priority') },
            accessor: 'priority',
            sortable: false,
            width: 84,
            render: (value: number) => (
                <Field label={intl.getMessage('upstream_rule_priority')}>{value}</Field>
            ),
        },
        {
            key: 'actions',
            header: { text: '' },
            sortable: false,
            width: 116,
            render: (_value, group) => (
                <div class={cn(theme.table.cellActions, s.rowActions)}>
                    <Show when={group.kind === 'subscription'}>
                        <button
                            type="button"
                            class={theme.table.action}
                            title={intl.getMessage('check_updates_btn')}
                            onClick={() => group.id && void refreshUpstreamRuleGroup(group.id)}
                        >
                            <Icon icon="refresh" color="gray" />
                        </button>
                    </Show>
                    <Show when={group.kind === 'custom'}>
                        <button
                            type="button"
                            class={theme.table.action}
                            title={intl.getMessage('upstream_rule_edit_rules')}
                            onClick={() =>
                                group.id &&
                                navigate(
                                    Paths.UpstreamRulesEdit.replace(':groupId', String(group.id)),
                                )
                            }
                        >
                            <Icon icon="bullets" color="gray" />
                        </button>
                    </Show>
                    <button
                        type="button"
                        class={theme.table.action}
                        title={intl.getMessage('edit_table_action')}
                        onClick={() => openEdit(group)}
                    >
                        <Icon icon="edit" color="gray" />
                    </button>
                    <button
                        type="button"
                        class={cn(theme.table.action, theme.table.action_danger)}
                        title={intl.getMessage('delete_table_action')}
                        onClick={() => setDeleteTarget(group)}
                    >
                        <Icon icon="delete" color="red" />
                    </button>
                </div>
            ),
        },
    ]);

    return (
        <section class={s.section}>
            <div class={s.intro}>
                <div class={s.header}>
                    <h2 class={cn(theme.title.h5, theme.title.h4_tablet)}>
                        {intl.getMessage('upstream_rule_groups_title')}
                    </h2>
                    <button
                        type="button"
                        class={s.refreshButton}
                        disabled={upstreamRulesState.processingAction}
                        onClick={() => void refreshAllUpstreamRuleGroups()}
                    >
                        <Icon icon="refresh" color="green" />
                        <span>{intl.getMessage('check_updates_btn')}</span>
                    </button>
                </div>

                <p class={cn(theme.text.t2, s.description)}>
                    {intl.getMessage('upstream_rule_groups_desc')}
                </p>
                <div class={s.actions}>
                    <PlusButton onClick={() => openAdd('subscription')}>
                        {intl.getMessage('upstream_rule_add_subscription')}
                    </PlusButton>
                    <PlusButton onClick={() => openAdd('custom')}>
                        {intl.getMessage('upstream_rule_add_custom')}
                    </PlusButton>
                </div>
            </div>
            <Show when={!upstreamRulesState.processing} fallback={<PageLoader />}>
                <Table
                    data={[...upstreamRulesState.groups].sort((a, b) => a.priority - b.priority)}
                    columns={columns()}
                    getRowId={(group) => group.id ?? group.name}
                    emptyTable={<div class={s.empty}>{intl.getMessage('upstream_rule_empty')}</div>}
                />
            </Show>

            <Show when={dialogVisible()}>
                <UpstreamRuleDialog
                    visible
                    group={selectedGroup()}
                    initialKind={dialogKind()}
                    onClose={() => setDialogVisible(false)}
                />
            </Show>

            <Show when={deleteTarget()}>
                {(group) => (
                    <ConfirmDialog
                        title={intl.getMessage('upstream_rule_delete')}
                        text={group().name}
                        buttonText={intl.getMessage('delete_table_action')}
                        cancelText={intl.getMessage('cancel')}
                        buttonVariant="danger"
                        submitDisabled={upstreamRulesState.processingAction}
                        onClose={() => setDeleteTarget(undefined)}
                        onConfirm={() => {
                            const id = group().id;
                            if (!id) return;
                            void deleteUpstreamRuleGroup(id).then((deleted) => {
                                if (deleted) setDeleteTarget(undefined);
                            });
                        }}
                    />
                )}
            </Show>
        </section>
    );
};
