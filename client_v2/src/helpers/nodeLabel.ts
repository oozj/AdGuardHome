import intl from 'panel/common/intl';

export const nodeLabel = (id: string) => {
    if (id === 'local') return intl.getMessage('cluster_local');
    if (id === 'all') return intl.getMessage('cluster_all');
    return id.replace(/^https?:\/\//, '');
};
