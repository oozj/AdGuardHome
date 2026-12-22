import { createStore } from 'solid-js/store';
import { untrack } from 'solid-js';
import {
    stats,
    getClusterNodes,
    getClusterStats,
    getStatsConfig as fetchStatsConfig,
    putStatsConfig,
    statsReset,
    clientsSearch,
} from 'panel/api/generated';
import { addErrorToast, addSuccessToast } from './toasts';
import intl from 'panel/common/intl';
import { DAY, HOUR, STATS_INTERVALS_DAYS, TIME_UNITS } from 'panel/helpers/constants';
import { clampStatsPeriod } from 'panel/helpers/statistics';
import {
    normalizeTopStats,
    normalizeTopClients,
    addClientInfo,
    getParamsForClientsSearch,
    secondsToMilliseconds,
} from 'panel/helpers/helpers';
import type { GetStatsConfigResponse } from 'panel/api/model/getStatsConfigResponse';
import type { ClientFindSubEntry } from 'panel/api/model/clientFindSubEntry';

type StatsState = {
    nodes: string[];
    node: string;
    missing: string[];
    unavailable: boolean;
    processingGetConfig: boolean;
    processingSetConfig: boolean;
    processingStats: boolean;
    processingReset: boolean;
    /** Whether the stats config (interval etc.) has been fetched from the server. */
    configLoaded: boolean;
    configInitialized: boolean;
    statsInitialized: boolean;
    interval: number;
    customInterval: number | null;
    dnsQueries: number[];
    blockedFiltering: number[];
    replacedParental: number[];
    replacedSafebrowsing: number[];
    topBlockedDomains: { name: string; count: number }[];
    topClients: { name: string; count: number; info: ClientFindSubEntry }[];
    normalizedTopClients: {
        auto: Record<string, number>;
        configured: Record<string, number>;
    };
    topQueriedDomains: { name: string; count: number }[];
    numBlockedFiltering: number;
    numDnsQueries: number;
    numReplacedParental: number;
    numReplacedSafebrowsing: number;
    numReplacedSafesearch: number;
    avgProcessingTime: number;
    timeUnits: string;
    enabled: boolean;
    topUpstreamsAvgTime: { name: string; count: number }[];
    topUpstreamsResponses: { name: string; count: number }[];
    ignored: string[];
    ignored_enabled: boolean;
};

const initialState: StatsState = {
    nodes: [],
    node: '',
    missing: [],
    unavailable: false,
    processingGetConfig: false,
    processingSetConfig: false,
    processingStats: true,
    processingReset: false,
    configLoaded: false,
    configInitialized: false,
    statsInitialized: false,
    interval: DAY,
    customInterval: null,
    dnsQueries: [],
    blockedFiltering: [],
    replacedParental: [],
    replacedSafebrowsing: [],
    topBlockedDomains: [],
    topClients: [],
    normalizedTopClients: { auto: {}, configured: {} },
    topQueriedDomains: [],
    numBlockedFiltering: 0,
    numDnsQueries: 0,
    numReplacedParental: 0,
    numReplacedSafebrowsing: 0,
    numReplacedSafesearch: 0,
    avgProcessingTime: 0,
    timeUnits: TIME_UNITS?.HOURS || 'hours',
    enabled: true,
    topUpstreamsAvgTime: [],
    topUpstreamsResponses: [],
    ignored: [],
    ignored_enabled: false,
};

const [state, setState] = createStore<StatsState>(initialState);

let latestStatsRequest = 0;

export const getStats = async (period?: number) => {
    const request = ++latestStatsRequest;
    const node = period == null ? '' : untrack(() => state.node);
    setState('processingStats', true);
    try {
        // Clamp by the real retention so callers don't have to know it.
        const recent = period != null ? clampStatsPeriod(period, state.interval) : undefined;
        const cluster = node ? await getClusterStats({ node, recent }) : undefined;
        const data = node
            ? (cluster?.data ?? {})
            : await stats(recent != null ? { recent } : undefined);
        if (request !== latestStatsRequest) return;

        const normalizedTopClientsList = normalizeTopStats(data.top_clients || []);
        const clientsParams = getParamsForClientsSearch(normalizedTopClientsList, 'name');
        const clients = normalizedTopClientsList.length ? await clientsSearch(clientsParams) : [];
        if (request !== latestStatsRequest) return;
        const topClientsWithInfo = addClientInfo(normalizedTopClientsList, clients, 'name');

        setState({
            missing: cluster?.missing ?? [],
            unavailable: Boolean(node && !cluster?.data),
            dnsQueries: data.dns_queries || [],
            blockedFiltering: data.blocked_filtering || [],
            replacedParental: data.replaced_parental || [],
            replacedSafebrowsing: data.replaced_safebrowsing || [],
            topBlockedDomains: normalizeTopStats(data.top_blocked_domains || []),
            topClients: topClientsWithInfo,
            normalizedTopClients: normalizeTopClients(topClientsWithInfo),
            topQueriedDomains: normalizeTopStats(data.top_queried_domains || []),
            numBlockedFiltering: data.num_blocked_filtering || 0,
            numDnsQueries: data.num_dns_queries || 0,
            numReplacedParental: data.num_replaced_parental || 0,
            numReplacedSafebrowsing: data.num_replaced_safebrowsing || 0,
            numReplacedSafesearch: data.num_replaced_safesearch || 0,
            avgProcessingTime: secondsToMilliseconds(data.avg_processing_time),
            timeUnits: data.time_units || initialState.timeUnits,
            topUpstreamsAvgTime: normalizeTopStats(data.top_upstreams_avg_time || []).map(
                (item: { name: string; count: number }) => ({
                    ...item,
                    count: secondsToMilliseconds(item.count),
                }),
            ),
            topUpstreamsResponses: normalizeTopStats(data.top_upstreams_responses || []),
            processingStats: false,
            statsInitialized: true,
        });
    } catch (error) {
        if (request !== latestStatsRequest) return;
        addErrorToast({ error });
        setState({
            processingStats: false,
            statsInitialized: true,
            unavailable: !!node,
            missing: [],
        });
    }
};

export const selectStatsNode = async (node: string, period: number) => {
    if (!state.nodes.includes(node) || state.node === node) return;
    setState({ node, statsInitialized: false, missing: [], unavailable: false });
    await getStats(period);
};

export const getStatsConfig = async () => {
    setState('processingGetConfig', true);
    try {
        const [data, scope] = await Promise.all([
            fetchStatsConfig(),
            Promise.resolve(getClusterNodes()).catch((): undefined => undefined),
        ]);
        const nodes =
            scope?.role === 'primary' ? ['all', ...(scope.nodes || []).map((n) => n.id)] : [];
        setState({
            nodes,
            node: nodes.includes(state.node) ? state.node : nodes[0] || '',
            interval: data.interval || DAY,
            enabled: data.enabled ?? true,
            customInterval: !STATS_INTERVALS_DAYS.includes(data.interval)
                ? data.interval / HOUR
                : null,
            ignored: data.ignored || [],
            ignored_enabled: data.ignored_enabled ?? false,
            processingGetConfig: false,
            configLoaded: true,
            configInitialized: true,
        });
    } catch (error) {
        addErrorToast({ error });
        setState({ processingGetConfig: false, configInitialized: true });
    }
};

export const setStatsConfig = async (values: GetStatsConfigResponse): Promise<boolean> => {
    setState('processingSetConfig', true);
    try {
        await putStatsConfig(values);
        setState({ ...values, processingSetConfig: false });
        return true;
    } catch (error) {
        addErrorToast({ error });
        setState('processingSetConfig', false);
        return false;
    }
};

export const enableStatistics = async (period?: number): Promise<boolean> => {
    const result = await setStatsConfig({
        enabled: true,
        interval: state.interval,
        ignored: state.ignored,
        ignored_enabled: state.ignored_enabled,
    });
    if (result) {
        await getStats(period);
    }
    return result;
};

export const resetStats = async () => {
    setState('processingReset', true);
    try {
        await statsReset();
        setState('processingReset', false);
        addSuccessToast(intl.getMessage('settings_notify_statistics_cleared'));
        await getStats();
    } catch (error) {
        addErrorToast({ error });
        setState('processingReset', false);
    }
};

export const statsState = untrack(() => state);
