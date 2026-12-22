import { render, screen, cleanup, fireEvent, waitFor } from '@solidjs/testing-library';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { copy } from 'panel/__tests__/helpers/copy';
import { ConfigSync } from 'panel/components/ConfigSync/ConfigSync';
import { OnlineUpdates } from 'panel/components/OnlineUpdates/OnlineUpdates';

const api = vi.hoisted(() => ({
    configSyncStatus: vi.fn(),
    getClusterNodes: vi.fn(),
    getClusterRelease: vi.fn(),
    getRollout: vi.fn(),
    startRollout: vi.fn(),
}));
vi.mock('panel/api/generated', () => api);
vi.mock('panel/common/intl', async () =>
    (await import('panel/__tests__/helpers/copy')).createIntlMock(),
);

afterEach(() => {
    cleanup();
    vi.resetAllMocks();
});

describe('Online updates navigation', () => {
    it('opens sync settings without requesting node versions or release metadata', async () => {
        api.configSyncStatus.mockResolvedValue({ role: 'primary', peers: [] });
        render(() => <ConfigSync />);
        await screen.findByText(copy('cluster_push'));
        expect(screen.queryByText(copy('cluster_updates'))).toBeNull();
        expect(api.getClusterNodes).not.toHaveBeenCalled();
        expect(api.getClusterRelease).not.toHaveBeenCalled();
    });

    it('shows updates without fetching pairing links and cancels without starting a rollout', async () => {
        api.getClusterNodes.mockResolvedValue({
            role: 'primary',
            nodes: [{ id: 'local', version: 'v1.0.2-custom.1' }],
        });
        api.getClusterRelease.mockResolvedValue({ version: 'v1.0.2-custom.2' });
        api.getRollout.mockResolvedValue({});
        render(() => <OnlineUpdates />);
        const update = await screen.findByRole('button', { name: copy('cluster_update') });
        await waitFor(() => expect(update).toBeEnabled());
        expect(api.configSyncStatus).not.toHaveBeenCalled();
        fireEvent.click(update);
        fireEvent.click(await screen.findByRole('button', { name: copy('cancel') }));
        expect(api.startRollout).not.toHaveBeenCalled();
    });

    it('marks a node that already runs the verified release', async () => {
        const version = 'v1.0.2-custom.4';
        api.getClusterNodes.mockResolvedValue({
            role: 'primary',
            nodes: [{ id: 'local', version }],
        });
        api.getClusterRelease.mockResolvedValue({ version });
        api.getRollout.mockResolvedValue({});
        render(() => <OnlineUpdates />);
        expect(await screen.findByRole('button', { name: copy('cluster_current') })).toBeDisabled();
        expect(screen.getByRole('button', { name: copy('cluster_update_all') })).toBeDisabled();
        expect(api.startRollout).not.toHaveBeenCalled();
    });

    it('explains the primary role on a secondary without calling update endpoints', async () => {
        api.getClusterNodes.mockResolvedValue({ role: 'secondary', nodes: [{ id: 'local' }] });
        render(() => <OnlineUpdates />);
        await screen.findByText(copy('cluster_primary_required'));
        expect(api.getClusterRelease).not.toHaveBeenCalled();
        expect(api.getRollout).not.toHaveBeenCalled();
        expect(screen.queryByText(copy('cluster_update_all'))).toBeNull();
    });
});
