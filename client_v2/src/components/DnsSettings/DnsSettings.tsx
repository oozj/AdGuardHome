import { Show, onMount } from 'solid-js';

import { dnsConfigState, getDnsConfig } from 'panel/stores/dnsConfig';
import { accessState, getAccessList } from 'panel/stores/access';
import intl from 'panel/common/intl';
import cn from 'clsx';

import { PageLoader } from 'panel/common/ui/Loader';
import { UpstreamRules } from 'panel/components/UpstreamRules';
import theme from 'panel/lib/theme';
import { Upstream } from './Upstream';
import { Access } from './Access';
import { ServerConfig } from './ServerConfig';
import { Cache } from './Cache';

export const DnsSettings = () => {
    onMount(() => {
        getAccessList();
        getDnsConfig();
    });

    return (
        <div class={theme.layout.container}>
            <div class={theme.layout.containerIn}>
                <h1 class={cn(theme.layout.title, theme.title.h4, theme.title.h3_tablet)}>
                    {intl.getMessage('dns_settings')}
                </h1>

                <Show
                    when={dnsConfigState.initialized && accessState.initialized}
                    fallback={<PageLoader />}
                >
                    <UpstreamRules />
                    <Upstream />
                    <ServerConfig />
                    <Cache />
                    <Access />
                </Show>
            </div>
        </div>
    );
};
