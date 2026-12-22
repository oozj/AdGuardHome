import { describe, it, expect, vi, beforeEach } from 'vitest';

const mocks = vi.hoisted(() => ({
    stats: vi.fn(),
    getClusterStats: vi.fn(),
    getClusterNodes: vi.fn(),
    getStatsConfig: vi.fn(),
    putStatsConfig: vi.fn(),
    statsReset: vi.fn(),
    clientsSearch: vi.fn(),
    addErrorToast: vi.fn(),
    addSuccessToast: vi.fn(),
}));

vi.mock('panel/api/generated', () => ({
    stats: mocks.stats,
    getClusterStats: mocks.getClusterStats,
    getClusterNodes: mocks.getClusterNodes,
    getStatsConfig: mocks.getStatsConfig,
    putStatsConfig: mocks.putStatsConfig,
    statsReset: mocks.statsReset,
    clientsSearch: mocks.clientsSearch,
}));
vi.mock('panel/stores/toasts', () => ({
    addErrorToast: mocks.addErrorToast,
    addSuccessToast: mocks.addSuccessToast,
}));
vi.mock('panel/common/intl', () => ({
    default: { getMessage: vi.fn() },
}));

import { DAY } from 'panel/helpers/constants';

import { getStats, getStatsConfig, statsState, selectStatsNode } from 'panel/stores/stats';

describe('getStats', () => {
    beforeEach(() => {
        vi.clearAllMocks();
        mocks.clientsSearch.mockResolvedValue([]);
        mocks.stats.mockResolvedValue({});
    });

    it('clamps the requested period by the configured stats interval', async () => {
        await getStats(DAY * 30);
        expect(mocks.stats).toHaveBeenCalledWith({ recent: DAY });

        // A smaller period is passed through untouched.
        await getStats(6 * 60 * 60 * 1000);
        expect(mocks.stats).toHaveBeenCalledWith({ recent: 6 * 60 * 60 * 1000 });
    });

    it('calls the API without params when no period is given', async () => {
        await getStats();
        expect(mocks.stats).toHaveBeenCalledWith(undefined);
    });

    it('marks statsInitialized after a successful stats request', async () => {
        await getStats();
        expect(statsState.statsInitialized).toBe(true);
    });

    it('marks statsInitialized after a failed stats request', async () => {
        mocks.stats.mockRejectedValue(new Error('network'));
        await getStats();
        expect(statsState.statsInitialized).toBe(true);
        expect(mocks.addErrorToast).toHaveBeenCalled();
    });

    it('enriches top clients and stores normalizedTopClients', async () => {
        mocks.stats.mockResolvedValue({
            top_clients: [{ '1.2.3.4': 5 }],
            avg_processing_time: 0.012,
            top_blocked_domains: [],
            top_queried_domains: [],
            top_upstreams_avg_time: [],
            top_upstreams_responses: [],
        });

        await getStats();

        // searchClients was called with discovered client ids
        expect(mocks.clientsSearch).toHaveBeenCalledWith({
            clients: [{ id: '1.2.3.4' }],
        });
        // normalizedTopClients is populated (configured bucket carries info name)
        expect(Object.keys(statsState.normalizedTopClients.auto)).toContain('1.2.3.4');
    });

    it('converts avg_processing_time to milliseconds, falsy passthrough', async () => {
        mocks.stats.mockResolvedValue({ avg_processing_time: 0.012 });
        await getStats();
        expect(statsState.avgProcessingTime).toBe(12);

        mocks.stats.mockResolvedValue({ avg_processing_time: 0 });
        await getStats();
        expect(statsState.avgProcessingTime).toBe(0); // not NaN
    });

    it('converts top_upstreams_avg_time entries from seconds to milliseconds', async () => {
        mocks.stats.mockResolvedValue({
            top_upstreams_avg_time: [{ '1.1.1.1': 0.012 }, { '9.9.9.9': 0.3 }],
            top_clients: [],
            avg_processing_time: 0,
            top_blocked_domains: [],
            top_queried_domains: [],
            top_upstreams_responses: [],
        });

        await getStats();

        expect(statsState.topUpstreamsAvgTime).toEqual([
            { name: '1.1.1.1', count: 12 },
            { name: '9.9.9.9', count: 300 },
        ]);
    });
});

describe('getStatsConfig', () => {
    beforeEach(() => {
        vi.clearAllMocks();
    });

    it('marks configInitialized but not configLoaded on failure', async () => {
        mocks.getStatsConfig.mockRejectedValue(new Error('network'));

        await getStatsConfig();

        expect(statsState.configInitialized).toBe(true);
        expect(statsState.configLoaded).toBe(false);
        expect(mocks.addErrorToast).toHaveBeenCalled();
    });

    it('marks configLoaded and configInitialized on success', async () => {
        mocks.getStatsConfig.mockResolvedValue({ interval: DAY * 30, enabled: true });

        await getStatsConfig();

        expect(statsState.configLoaded).toBe(true);
        expect(statsState.configInitialized).toBe(true);
        expect(statsState.interval).toBe(DAY * 30);
    });
});

describe('cluster dashboard', () => {
    beforeEach(async () => {
        vi.clearAllMocks();
        mocks.getStatsConfig.mockResolvedValue({ interval: DAY, enabled: true });
        mocks.clientsSearch.mockResolvedValue([]);
        mocks.getClusterNodes.mockResolvedValue({
            role: 'primary',
            nodes: [{ id: 'local' }, { id: 'https://peer.test' }],
        });
        await getStatsConfig();
    });

    it('uses all nodes by default and reports missing results', async () => {
        mocks.getClusterStats.mockResolvedValue({
            data: { num_dns_queries: 120, num_blocked_filtering: 30 },
            included: ['local'],
            missing: ['https://peer.test'],
        });
        await getStats(DAY);
        expect(mocks.getClusterStats).toHaveBeenCalledWith({ node: 'all', recent: DAY });
        expect(statsState.numDnsQueries).toBe(120);
        expect(statsState.numBlockedFiltering).toBe(30);
        expect(statsState.missing).toEqual(['https://peer.test']);
    });

    it('discards stale results and never shows local counts for an unavailable node', async () => {
        let finish!: (value: unknown) => void;
        mocks.getClusterStats
            .mockReturnValueOnce(
                new Promise((resolve) => {
                    finish = resolve;
                }),
            )
            .mockResolvedValueOnce({ data: null, missing: ['https://peer.test'] });
        const first = getStats(DAY);
        await selectStatsNode('https://peer.test', DAY);
        finish({ data: { num_dns_queries: 200 } });
        await first;
        expect(statsState.node).toBe('https://peer.test');
        expect(statsState.unavailable).toBe(true);
        expect(statsState.numDnsQueries).toBe(0);
        expect(mocks.stats).not.toHaveBeenCalled();
    });

    it('hides the selector on secondary servers', async () => {
        mocks.getClusterNodes.mockResolvedValue({ role: 'secondary', nodes: [{ id: 'local' }] });
        await getStatsConfig();
        await getStats(DAY);
        expect(statsState.nodes).toEqual([]);
        expect(mocks.stats).toHaveBeenCalledWith({ recent: DAY });
    });
});
