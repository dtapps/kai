<script lang="ts">
  import { onMount } from 'svelte';
  import { t } from '../../i18n';
  import { GetBuildInfo } from '@bindings/cnb.cool/dtapp/kai/internal/service/appservice.ts';
  import type { BuildInfo } from '@bindings/cnb.cool/dtapp/kai/internal/service/models.ts';

  const EMPTY = '—';
  let info = $state<BuildInfo | null>(null);

  onMount(() => {
    void (async () => {
      try {
        info = await GetBuildInfo();
      } catch (e) {
        console.error(t('log.aboutLoadFailed'), e);
      }
    })();
  });

  const osNames: Record<string, string> = {
    darwin: 'macOS',
    windows: 'Windows',
    linux: 'Linux',
  };

  const version = $derived.by(() => {
    const v = info?.version ?? '';
    if (!v) return EMPTY;
    return /^[0-9]/.test(v) ? `v${v}` : v;
  });
  const osLabel = $derived.by(() => {
    const os = info?.os ?? '';
    if (!os) return EMPTY;
    const name = osNames[os];
    return name ? `${name} (${os})` : os;
  });
  const arch = $derived(info?.arch || EMPTY);
  const gitCommitFull = $derived(info?.git_commit ?? '');
  const gitCommit = $derived.by(() => {
    return gitCommitFull ? gitCommitFull.slice(0, 7) : EMPTY;
  });
  const buildTime = $derived(info?.build_time || EMPTY);
  const goVersion = $derived(info?.go_version || EMPTY);
  const wailsVersion = $derived(info?.wails_version || EMPTY);
</script>

<header class="mb-8">
  <h1 class="text-2xl font-semibold">{t('settings.aboutTitle')}</h1>
  <p class="u-muted mt-1 text-sm">{t('settings.aboutHint')}</p>
</header>

<div class="u-card u-card--panel mb-5 p-5">
  <div class="mb-3 text-sm font-medium">{t('settings.aboutVersion')}</div>
  <div class="flex items-center justify-between gap-6">
    <span class="u-muted text-sm">{t('settings.aboutVersionLabel')}</span>
    <span class="font-mono text-sm">{version}</span>
  </div>
</div>

<div class="u-card u-card--panel mb-5 p-5">
  <div class="mb-3 text-sm font-medium">{t('settings.aboutPlatform')}</div>
  <div class="flex items-center justify-between gap-6">
    <span class="u-muted text-sm">{t('settings.aboutOS')}</span>
    <span class="font-mono text-sm">{osLabel}</span>
  </div>
  <div class="u-border-t mt-3 flex items-center justify-between gap-6 pt-3">
    <span class="u-muted text-sm">{t('settings.aboutArch')}</span>
    <span class="font-mono text-sm">{arch}</span>
  </div>
</div>

<div class="u-card u-card--panel mb-5 p-5">
  <div class="mb-3 text-sm font-medium">{t('settings.aboutBuild')}</div>
  <div class="flex items-center justify-between gap-6">
    <span class="u-muted text-sm">{t('settings.aboutGitCommit')}</span>
    <span class="font-mono text-sm" title={gitCommitFull}>{gitCommit}</span>
  </div>
  <div class="u-border-t mt-3 flex items-center justify-between gap-6 pt-3">
    <span class="u-muted text-sm">{t('settings.aboutBuildTime')}</span>
    <span class="font-mono text-sm">{buildTime}</span>
  </div>
</div>

<div class="u-card u-card--panel mb-5 p-5">
  <div class="mb-3 text-sm font-medium">{t('settings.aboutRuntime')}</div>
  <div class="flex items-center justify-between gap-6">
    <span class="u-muted text-sm">{t('settings.aboutGoVersion')}</span>
    <span class="font-mono text-sm">{goVersion}</span>
  </div>
  <div class="u-border-t mt-3 flex items-center justify-between gap-6 pt-3">
    <span class="u-muted text-sm">{t('settings.aboutWailsVersion')}</span>
    <span class="break-all text-right font-mono text-sm">{wailsVersion}</span>
  </div>
</div>
