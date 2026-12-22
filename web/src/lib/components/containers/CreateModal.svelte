<script lang="ts">
  import { onMount } from 'svelte';
  import {
    X,
    Box,
    CheckCircle,
    Zap,
    Server,
    Cpu,
    Monitor,
    HardDrive,
    Power,
    Shield,
    Wifi,
    Sliders,
    RotateCcw,
    Plus,
    AlertTriangle,
  } from 'lucide-svelte';
  import { validateCpusetCpus, validatePortForwards } from '../../validation';

  export let show: boolean = false;
  export let templates: any[] = [];
  export let hostInterfaces: any[] = [];
  export let runningContainers: any[] = [];
  export let existingContainers: any[] = [];
  export let isSubmitting: boolean = false;
  export let submitLabel: string = 'Create Container';
  export let prefill: any = null;
  export let onRefreshTemplates: (() => Promise<void>) | (() => void) = () => {};
  export let onClose: () => void;
  export let onSubmit: (payload: any) => void;

  let kernelCapabilities: Record<string, any> = {};
  let isScanning: boolean = false;
  let showManualPaths: boolean = false;
  let selectedDistroId = '';
  let name = '';
  let isNameCustomizedByUser: boolean = false;
  let wasShown: boolean = false;
  let hostname = '';
  let rootfs = '';
  let rootfsImg = '';
  let net = 'nat';
  let gateway = '';
  let gatewaySelect = '';
  let gatewayNet = '';
  let gatewayIface = '';
  let gatewayBridge = '';
  let macvlanParent = '';
  let macvlanMode = 'bridge';
  let natIP = '';
  let upstream = '';
  let ports = '';
  let dns = '';
  let androidStorage = true;
  let hwAccess = false;
  let gpu = false;
  let termuxX11 = false;
  let anland = false;
  let pulseAudio = false;
  let volatileMode = false;
  let allowSandboxing = true;
  let allowSwap = false;
  let unprivileged = false;
  let cpusetCpus = '';
  let customBinds = '';
  let runAtBoot = false;
  let runAtBootPriority = 1;
  let customInit = '';
  let envVars = '';
  let showAdvanced = false;

  let storageProbe: any = null;
  let isProbingStorage = false;
  let showImageCreator = false;
  let newImgName = '';
  let newImgSizeGB = 8;
  let isCreatingImage = false;
  let imageCreateError = '';
  let probeDebounceTimer: any = null;

  function getAuthHeaders(): Record<string, string> {
    const token = typeof localStorage !== 'undefined' ? localStorage.getItem('ds_token') : null;
    const headers: Record<string, string> = { 'Content-Type': 'application/json' };
    if (token) headers['Authorization'] = `Bearer ${token}`;
    return headers;
  }

  async function probePath(path: string) {
    if (!path || !path.trim()) {
      storageProbe = null;
      return;
    }
    isProbingStorage = true;
    try {
      const res = await fetch('/api/host/storage/probe', {
        method: 'POST',
        headers: getAuthHeaders(),
        body: JSON.stringify({ path: path.trim() }),
      });
      if (res.ok) {
        const body = await res.json();
        if (body.success && body.data) {
          storageProbe = body.data;
        }
      }
    } catch (e) {
      console.warn('Storage probe failed:', e);
    } finally {
      isProbingStorage = false;
    }
  }

  function handlePathChange(p: string) {
    if (probeDebounceTimer) clearTimeout(probeDebounceTimer);
    probeDebounceTimer = setTimeout(() => {
      probePath(p);
    }, 350);
  }

  async function handleCreateSparseImage() {
    if (!newImgName.trim()) {
      imageCreateError = 'Image filename is required';
      return;
    }
    let filename = newImgName.trim();
    if (!filename.endsWith('.img')) filename += '.img';
    const targetPath = `/data/local/Droidspaces/rootfs/${filename}`;

    isCreatingImage = true;
    imageCreateError = '';
    try {
      const res = await fetch('/api/host/storage/create-image', {
        method: 'POST',
        headers: getAuthHeaders(),
        body: JSON.stringify({
          path: targetPath,
          size_gb: Number(newImgSizeGB) || 8,
        }),
      });
      const data = await res.json();
      if (!res.ok || !data.success) {
        imageCreateError = data.error || 'Failed to create sparse image';
        return;
      }
      rootfsImg = targetPath;
      rootfs = '';
      showImageCreator = false;
      handlePathChange(targetPath);
      if (onRefreshTemplates) {
        await onRefreshTemplates();
      }
    } catch (e: any) {
      imageCreateError = e.message || 'Network error creating image';
    } finally {
      isCreatingImage = false;
    }
  }

  const ramOptions = [
    { label: 'Unlimited (Host RAM)', value: '' },
    { label: '128 MB (Micro)', value: '128M' },
    { label: '256 MB (Minimal)', value: '256M' },
    { label: '512 MB (Server Recommended)', value: '512M' },
    { label: '1 GB (Standard)', value: '1G' },
    { label: '2 GB (Desktop Recommended)', value: '2G' },
    { label: '4 GB (High Performance)', value: '4G' },
  ];

  const cpuOptions = [
    { label: 'All Host Cores (100%)', value: '' },
    { label: '1 Core Limit (1000m)', value: '1' },
    { label: '2 Cores Limit (2000m)', value: '2' },
    { label: '4 Cores Limit (4000m)', value: '4' },
  ];

  let ramSliderIndex = 3;
  let cpuSliderIndex = 0;

  $: if (prefill) {
    name = prefill.name || '';
    rootfs = prefill.rootfs || prefill.local_path || '';
    rootfsImg = prefill.rootfs_img || '';
    selectedDistroId = prefill.id || '';
    if (prefill.memory) {
      const idx = ramOptions.findIndex((r) => r.value === prefill.memory);
      if (idx !== -1) ramSliderIndex = idx;
    }
    if (prefill.cpus) {
      const idx = cpuOptions.findIndex((c) => c.value === prefill.cpus);
      if (idx !== -1) cpuSliderIndex = idx;
    }
    if (prefill.ports) {
      ports = Array.isArray(prefill.ports) ? prefill.ports.join(', ') : prefill.ports;
    }
    if (prefill.hostname !== undefined) hostname = prefill.hostname || '';
    if (prefill.dns !== undefined) dns = prefill.dns || '';
    if (prefill.android_storage !== undefined) androidStorage = prefill.android_storage;
    if (prefill.hw_access !== undefined) hwAccess = prefill.hw_access;
    if (prefill.gpu !== undefined) gpu = prefill.gpu;
    if (prefill.termux_x11 !== undefined) termuxX11 = prefill.termux_x11;
    if (prefill.anland !== undefined) anland = prefill.anland;
    if (prefill.pulse_audio !== undefined) pulseAudio = prefill.pulse_audio;
    if (prefill.volatile !== undefined) volatileMode = prefill.volatile;
    if (prefill.run_at_boot !== undefined) runAtBoot = prefill.run_at_boot;
    if (prefill.run_at_boot_priority !== undefined) runAtBootPriority = prefill.run_at_boot_priority;
    if (prefill.custom_init !== undefined) customInit = prefill.custom_init || '';
    if (prefill.env_vars) envVars = Array.isArray(prefill.env_vars) ? prefill.env_vars.join('\\n') : prefill.env_vars;
    if (prefill.binds) customBinds = Array.isArray(prefill.binds) ? prefill.binds.join('\\n') : prefill.binds;
    if (prefill.unprivileged !== undefined) unprivileged = prefill.unprivileged;
    if (prefill.cpuset_cpus !== undefined) cpusetCpus = prefill.cpuset_cpus || '';
    if (prefill.allow_sandboxing !== undefined) {
      allowSandboxing = prefill.allow_sandboxing;
    }
    if (prefill.net) {
      net = prefill.net;
    }
    if (prefill.gateway) {
      gateway = prefill.gateway;
      gatewaySelect = prefill.gateway;
    }
  }

  // An unprivileged container cannot have these; coerce reactively so
  // prefill and later re-checking a toggle cannot resurrect them.
  $: if (unprivileged) {
    androidStorage = false;
    hwAccess = false;
    if (net === 'host') net = 'nat';
  }
  // No user namespace in the kernel: unprivileged cannot work at all.
  $: if (kernelCapabilities && kernelCapabilities.user_ns === 0 && unprivileged) {
    unprivileged = false;
  }

  $: isNameColliding = Boolean(
    name.trim() &&
    (existingContainers || []).some(
      (c: any) => (c.name || '').toLowerCase() === name.trim().toLowerCase()
    ) &&
    (!prefill || (prefill.name || '').toLowerCase() !== name.trim().toLowerCase())
  );

  function getNextAvailableName(baseName: string): string {
    const cleanBase = (baseName || 'container').toLowerCase().replace(/[^a-z0-9_-]/g, '');
    const pattern = new RegExp(`^${cleanBase}(?:-(\\d+))?$`, 'i');
    const existing = existingContainers || [];

    let maxNum = 0;
    let foundAny = false;

    for (const c of existing) {
      const cName = c.name || '';
      const match = cName.match(pattern);
      if (match) {
        foundAny = true;
        if (match[1]) {
          const num = parseInt(match[1], 10);
          if (!isNaN(num) && num > maxNum) {
            maxNum = num;
          }
        } else {
          if (maxNum < 1) maxNum = 1;
        }
      }
    }

    if (!foundAny && maxNum === 0) {
      return `${cleanBase}-01`;
    }
    const nextNum = maxNum + 1;
    return `${cleanBase}-${String(nextNum).padStart(2, '0')}`;
  }
  onMount(() => {
    loadCapabilities();
  });

  async function loadCapabilities() {
    try {
      const res = await fetch('/api/check');
      const json = await res.json();
      if (json.success && json.data?.capabilities) {
        kernelCapabilities = json.data.capabilities;
      }
    } catch (_) {}
  }


  function resetModalState() {
    isNameCustomizedByUser = false;
    showManualPaths = false;
    selectedDistroId = '';
    name = '';
    hostname = '';
    rootfs = '';
    rootfsImg = '';
    storageProbe = null;
    showImageCreator = false;
    newImgName = '';
    imageCreateError = '';
    net = 'nat';
    gateway = '';
    gatewaySelect = '';
    gatewayNet = '';
    gatewayIface = '';
    gatewayBridge = '';
    macvlanParent = '';
    macvlanMode = 'bridge';
    natIP = '';
    upstream = '';
    ports = '';
    dns = '';
    androidStorage = true;
    hwAccess = false;
    gpu = false;
    termuxX11 = false;
    anland = false;
    pulseAudio = false;
    volatileMode = false;
    allowSandboxing = true;
    unprivileged = false;
    cpusetCpus = '';
    customBinds = '';
    runAtBoot = false;
    runAtBootPriority = 1;
    customInit = '';
    envVars = '';
    showAdvanced = false;
    ramSliderIndex = 3;
    cpuSliderIndex = 0;

    const installed = templates.filter((t) => t.installed);
    if (installed.length > 0) {
      selectDistroCard(installed[0].id);
    }
  }

  $: if (show && !wasShown) {
    wasShown = true;
    if (!prefill) {
      resetModalState();
    }
  } else if (!show && wasShown) {
    wasShown = false;
  }

  $: if (net === 'gateway') {
    if (!gateway) {
      const router = (runningContainers || []).find((c: any) =>
        c.name.toLowerCase().includes('openwrt') ||
        c.name.toLowerCase().includes('router') ||
        c.name.toLowerCase().includes('gateway')
      );
      if (router) {
        gateway = router.name;
      } else if (runningContainers && runningContainers.length > 0) {
        gateway = runningContainers[0].name;
      } else {
        gateway = 'openwrt-01';
      }
      gatewaySelect = gateway;
    }
  }

  $: installedTemplates = templates.filter((t) => t.installed);

  async function handleScanRootfs() {
    isScanning = true;
    try {
      if (onRefreshTemplates) {
        await onRefreshTemplates();
      }
    } finally {
      isScanning = false;
    }
  }

  function selectDistroCard(distroId: string) {
    selectedDistroId = distroId;
    const tpl = templates.find((t) => t.id === distroId);
    if (tpl) {
      if (tpl.type === 'img') {
        rootfsImg = tpl.local_path;
        rootfs = '';
      } else {
        rootfs = tpl.local_path;
        rootfsImg = '';
      }
      handlePathChange(tpl.local_path);

      const base = (tpl.distro || distroId.replace(/^(local-|img-)/, '').split('-')[0]).toLowerCase();

      // Only update name if user has not manually edited it
      if (!isNameCustomizedByUser) {
        name = getNextAvailableName(base);
        hostname = base;
      }

      // Distro-specific presets
      if (base.includes('openwrt') || base.includes('immortalwrt')) {
        net = 'nat';
        if (!ports) ports = '8080:80';
        if (ramSliderIndex > 2) ramSliderIndex = 2;
        customInit = '';
      } else if (base.includes('arch') && tpl.type !== 'img') {
        customInit = '/bin/bash';
      } else {
        if (customInit === '/bin/bash') customInit = '';
      }

      if (base.includes('ubuntu') || base.includes('debian')) {
        allowSandboxing = true;
      }
    }
  }

  function handleResetNameToDistro() {
    isNameCustomizedByUser = false;
    if (selectedDistroId) {
      const tpl = templates.find((t) => t.id === selectedDistroId);
      const base = (tpl?.distro || selectedDistroId.replace(/^(local-|img-)/, '').split('-')[0]).toLowerCase();
      name = getNextAvailableName(base);
      hostname = base;
    }
  }

  function applyProfile(profile: 'server' | 'worker' | 'desktop') {
    if (profile === 'server') {
      ramSliderIndex = 3;
      cpuSliderIndex = 0;
      gpu = false;
      termuxX11 = false;
      pulseAudio = false;
    } else if (profile === 'worker') {
      ramSliderIndex = 1;
      cpuSliderIndex = 2;
      gpu = false;
      termuxX11 = false;
      pulseAudio = false;
    } else if (profile === 'desktop') {
      ramSliderIndex = 5;
      cpuSliderIndex = 0;
      gpu = true;
      termuxX11 = true;
      anland = false;
      pulseAudio = true;
    }
  }
  function handleSubmit() {
    if (!name.trim()) {
      alert('Container Name is required');
      return;
    }
    if (isNameColliding) {
      alert(`A container with the name "${name.trim()}" already exists. Please choose a different name.`);
      return;
    }
    if (!rootfs.trim() && !rootfsImg.trim()) {
      alert('RootFS path or RootFS Image path is required');
      return;
    }
    const cpusetError = validateCpusetCpus(cpusetCpus);
    if (cpusetError) {
      alert(cpusetError);
      return;
    }
    const portError = validatePortForwards(
      ports ? ports.split(',').map((p) => p.trim()).filter(Boolean) : []
    );
    if (portError) {
      alert(portError);
      return;
    }
    if (net === 'gateway' && (!gateway || !gateway.trim())) {
      const router = (runningContainers || []).find((c: any) =>
        c.name.toLowerCase().includes('openwrt') ||
        c.name.toLowerCase().includes('router') ||
        c.name.toLowerCase().includes('gateway')
      );
      gateway = router ? router.name : ((runningContainers && runningContainers.length > 0) ? runningContainers[0].name : 'openwrt-01');
    }
    const payload: any = {
      name: name.trim(),
      hostname: hostname.trim() || undefined,
      rootfs: rootfs.trim() || undefined,
      rootfs_img: rootfsImg.trim() || undefined,
      net,
      nat_ip: natIP.trim() || undefined,
      upstream: upstream.trim() || undefined,
      gateway: gateway.trim() || undefined,
      gateway_net: gatewayNet.trim() || undefined,
      gateway_iface: gatewayIface.trim() || undefined,
      gateway_bridge: gatewayBridge.trim() || undefined,
      macvlan_parent: macvlanParent.trim() || undefined,
      macvlan_mode: macvlanMode || undefined,
      port: ports ? ports.split(',').map((p) => p.trim()) : undefined,
      dns: dns.trim() || undefined,
      android_storage: androidStorage,
      hw_access: hwAccess,
      gpu,
      termux_x11: termuxX11,
      anland,
      pulse_audio: pulseAudio,
      volatile: volatileMode,
      allow_sandboxing: allowSandboxing,
      memory: ramOptions[ramSliderIndex].value || undefined,
      allow_swap: ramOptions[ramSliderIndex].value ? allowSwap : undefined,
      cpus: cpuOptions[cpuSliderIndex].value || undefined,
      unprivileged,
      cpuset_cpus: cpusetCpus.trim() || undefined,
      binds: customBinds ? customBinds.split('\n').map((b) => b.trim()).filter(Boolean) : undefined,
      run_at_boot: runAtBoot,
      run_at_boot_priority: runAtBoot ? runAtBootPriority : 0,
      custom_init: customInit.trim() || undefined,
      env_vars: envVars ? envVars.split('\n').map((e) => e.trim()).filter(Boolean) : undefined,
    };

    onSubmit(payload);
  }
</script>

{#if show}
  <div class="fixed inset-0 bg-black/70 backdrop-blur-xs z-50 flex items-center justify-center p-4">
    <div class="card-brutal bg-paper w-full max-w-2xl max-h-[90vh] flex flex-col shadow-brutal-lg">
      <div class="p-5 border-b-2 border-line flex items-center justify-between">
        <div class="flex items-center gap-2.5">
          <div class="w-7 h-7 rounded bg-primary border-2 border-line flex items-center justify-center font-black text-black">
            <Box size={16} />
          </div>
          <div>
            <h3 class="text-sm font-black uppercase text-ink">Create Linux Container</h3>
            <p class="text-[11px] text-muted">Configure hardware limits, networking, and autostart</p>
          </div>
        </div>
        <button on:click={onClose} class="btn-brutal !p-1 !rounded-md">
          <X size={16} />
        </button>
      </div>

      <form on:submit|preventDefault={handleSubmit} class="p-6 overflow-y-auto space-y-6 flex-1 text-xs">
        <!-- Step 1: RootFS Selection -->
        <div class="space-y-3">
          <div class="flex items-center justify-between">
            <span class="text-xs font-black uppercase tracking-wider text-ink flex items-center gap-1.5">
              <Box size={14} class="text-primary" /> 1. Select Base RootFS
            </span>
            <div class="flex items-center gap-2">
              {#if installedTemplates.length > 0}
                <span class="text-[10px] text-muted font-mono">{installedTemplates.length} Ready in Store</span>
              {/if}
              <button
                type="button"
                on:click={handleScanRootfs}
                disabled={isScanning}
                class="btn-brutal !py-1 !px-2 text-[10px] flex items-center gap-1 cursor-pointer"
                title="Scan RootFS Store (/data/local/Droidspaces/rootfs)"
              >
                <RotateCcw size={11} class={isScanning ? 'animate-spin text-primary' : ''} />
                <span>{isScanning ? 'Scanning...' : 'Scan Store'}</span>
              </button>
            </div>
          </div>

          {#if installedTemplates.length > 0}
            <div class="grid grid-cols-2 sm:grid-cols-3 gap-2">
              {#each installedTemplates as tpl}
                {@const selected = selectedDistroId === tpl.id || (rootfs && rootfs === tpl.local_path) || (rootfsImg && rootfsImg === tpl.local_path)}
                <button
                  type="button"
                  on:click={() => selectDistroCard(tpl.id)}
                  class="p-2.5 rounded-lg border-2 text-left transition flex flex-col justify-between {selected
                    ? 'border-primary bg-primary/10 shadow-brutal-sm ring-2 ring-primary'
                    : 'border-line bg-panel hover:bg-panel-alt'}"
                >
                  <div class="flex items-center justify-between w-full mb-1">
                    <span class="font-black text-ink text-xs truncate" title={tpl.name}>{tpl.name}</span>
                    {#if selected}
                      <CheckCircle size={14} class="text-primary shrink-0" />
                    {/if}
                  </div>
                  <div class="flex items-center gap-1.5 text-[10px] text-muted font-mono mb-1 flex-wrap">
                    {#if tpl.origin === 'official'}
                      <span class="px-1 py-0.2 rounded bg-amber-400 text-black text-[9px] font-black uppercase">
                        Official
                      </span>
                    {:else if tpl.origin === 'vanilla'}
                      <span class="px-1 py-0.2 rounded bg-surface border border-line text-[9px] font-bold text-muted uppercase">
                        Vanilla
                      </span>
                    {/if}
                    <span class="px-1 py-0.2 rounded bg-surface border border-line text-[9px] uppercase font-bold text-ink">
                      {tpl.type || 'dir'}
                    </span>
                    <span>{tpl.init_system || 'init'}</span>
                  </div>
                  <div class="text-[9px] text-muted font-mono truncate w-full" title={tpl.local_path}>
                    {tpl.local_path}
                  </div>
                </button>
              {/each}
            </div>
          {:else}
            <div class="p-3.5 rounded-lg border-2 border-dashed border-line bg-panel-alt text-center space-y-1.5">
              <p class="text-ink font-bold text-xs">No RootFS Detected in Store</p>
              <p class="text-muted text-[11px]">
                Put rootfs folders or .img files into <code class="font-mono text-ink bg-panel px-1 py-0.5 rounded border border-line">/data/local/Droidspaces/rootfs</code>, or download a template from RootFS Store.
              </p>
              <button
                type="button"
                on:click={handleScanRootfs}
                disabled={isScanning}
                class="btn-brutal !py-1 !px-3 text-xs inline-flex items-center gap-1.5 mt-1"
              >
                <RotateCcw size={12} class={isScanning ? 'animate-spin text-primary' : ''} />
                <span>{isScanning ? 'Scanning RootFS...' : 'Scan RootFS Store'}</span>
              </button>
            </div>
          {/if}

          <!-- Selected RootFS indicator and manual path toggle -->
          <div class="flex items-center justify-between pt-1">
            {#if rootfs || rootfsImg}
              <div class="text-[11px] font-mono text-ink flex items-center gap-1.5 truncate">
                <span class="text-muted">Selected:</span>
                <span class="font-bold text-primary truncate max-w-[200px] sm:max-w-xs">{rootfs || rootfsImg}</span>
                <span class="px-1 py-0.2 rounded bg-panel border border-line text-[9px] uppercase font-bold text-muted">
                  {rootfsImg ? 'IMG' : 'DIR'}
                </span>
              </div>
            {:else}
              <div class="text-[11px] text-muted italic">Pilih RootFS dari kartu di atas atau ketik manual</div>
            {/if}

            <button
              type="button"
              on:click={() => (showManualPaths = !showManualPaths)}
              class="text-[11px] text-muted hover:text-ink font-bold underline cursor-pointer shrink-0 ml-auto"
            >
              {showManualPaths ? 'Tutup Input Manual' : 'Input Path Manual'}
            </button>
          </div>

          {#if showManualPaths || installedTemplates.length === 0}
            <div class="grid grid-cols-1 sm:grid-cols-2 gap-3 mt-1 p-3 rounded-lg border border-line bg-panel/50">
              <div>
                <label for="create-rootfs-dir-input" class="label-brutal">RootFS Directory Path</label>
                <input
                  id="create-rootfs-dir-input"
                  type="text"
                  bind:value={rootfs}
                  on:input={() => {
                    if (rootfs) {
                      rootfsImg = '';
                      handlePathChange(rootfs);
                    }
                  }}
                  placeholder="/data/local/Droidspaces/rootfs/alpine"
                  class="input-brutal w-full font-mono text-[11px]"
                />
              </div>
              <div>
                <div class="flex items-center justify-between mb-1">
                  <label for="create-rootfs-img-input" class="label-brutal !mb-0">RootFS Image (.img) Path</label>
                  <button
                    type="button"
                    on:click={() => {
                      newImgName = (name || 'rootfs') + '.img';
                      showImageCreator = !showImageCreator;
                    }}
                    class="text-[10px] font-bold text-primary hover:underline flex items-center gap-1 cursor-pointer"
                  >
                    <Plus size={10} />
                    <span>{showImageCreator ? 'Cancel' : '+ New Blank Image'}</span>
                  </button>
                </div>
                <input
                  id="create-rootfs-img-input"
                  type="text"
                  bind:value={rootfsImg}
                  on:input={() => {
                    if (rootfsImg) {
                      rootfs = '';
                      handlePathChange(rootfsImg);
                    }
                  }}
                  placeholder="/data/local/Droidspaces/rootfs/ubuntu.img"
                  class="input-brutal w-full font-mono text-[11px]"
                />
              </div>
            </div>

            {#if showImageCreator}
              <div class="p-3 rounded-lg border-2 border-primary bg-panel-alt space-y-2.5 mt-2 shadow-brutal-sm">
                <div class="flex items-center justify-between">
                  <span class="font-bold text-xs text-ink flex items-center gap-1.5">
                    <HardDrive size={13} class="text-primary" />
                    Create Blank Sparse ext4 Image
                  </span>
                  <span class="text-[10px] text-muted font-mono truncate max-w-[200px]">/data/local/Droidspaces/rootfs/</span>
                </div>
                <div class="grid grid-cols-1 sm:grid-cols-3 gap-2">
                  <div class="sm:col-span-2">
                    <input
                      type="text"
                      bind:value={newImgName}
                      placeholder="e.g. debian.img"
                      class="input-brutal w-full font-mono text-[11px]"
                    />
                  </div>
                  <div>
                    <select bind:value={newImgSizeGB} class="input-brutal w-full font-mono text-[11px]">
                      <option value={4}>4 GB</option>
                      <option value={8}>8 GB (Standard)</option>
                      <option value={16}>16 GB</option>
                      <option value={32}>32 GB</option>
                      <option value={64}>64 GB</option>
                    </select>
                  </div>
                </div>
                {#if imageCreateError}
                  <p class="text-[10px] text-accent font-mono">{imageCreateError}</p>
                {/if}
                <div class="flex justify-end gap-2 pt-0.5">
                  <button
                    type="button"
                    on:click={() => (showImageCreator = false)}
                    class="btn-brutal !py-1 !px-2.5 text-[11px] bg-panel text-muted"
                  >
                    Cancel
                  </button>
                  <button
                    type="button"
                    on:click={handleCreateSparseImage}
                    disabled={isCreatingImage}
                    class="btn-brutal !py-1 !px-3 text-[11px] bg-primary text-bg font-bold flex items-center gap-1.5"
                  >
                    {#if isCreatingImage}
                      <RotateCcw size={11} class="animate-spin" />
                      <span>Creating...</span>
                    {:else}
                      <HardDrive size={11} />
                      <span>Create Sparse ext4 ({newImgSizeGB}GB)</span>
                    {/if}
                  </button>
                </div>
              </div>
            {/if}
          {/if}

          <!-- Storage Target Filesystem Diagnostic Badge -->
          {#if isProbingStorage}
            <div class="p-2 rounded-lg border border-line bg-panel/30 font-mono text-[10px] text-muted flex items-center gap-2">
              <RotateCcw size={11} class="animate-spin text-primary" />
              <span>Checking storage filesystem compatibility...</span>
            </div>
          {:else if storageProbe}
            <div class="p-2.5 rounded-lg border font-mono text-[11px] flex items-start gap-2.5 {
              storageProbe.support === 'FULL' ? 'border-lime/40 bg-lime/10 text-ink' :
              storageProbe.support === 'IMAGE_ONLY' ? 'border-amber-400/40 bg-amber-400/10 text-ink' :
              'border-accent/40 bg-accent/10 text-accent'
            }">
              {#if storageProbe.support === 'FULL'}
                <div class="w-2.5 h-2.5 rounded-full bg-lime shrink-0 mt-0.5"></div>
                <div class="space-y-0.5 flex-1 min-w-0">
                  <div class="font-bold flex items-center justify-between gap-2">
                    <span class="truncate">FS: {storageProbe.fs_type.toUpperCase()} ({storageProbe.mount_point})</span>
                    <span class="text-lime text-[10px] uppercase font-bold shrink-0">Full Support (DIR & IMG)</span>
                  </div>
                  <p class="text-[10px] text-muted">
                    {storageProbe.free_gb.toFixed(1)} GB free of {storageProbe.total_gb.toFixed(1)} GB. Full POSIX filesystem permissions enabled.
                  </p>
                </div>
              {:else if storageProbe.support === 'IMAGE_ONLY'}
                <div class="w-2.5 h-2.5 rounded-full bg-amber-400 shrink-0 mt-0.5"></div>
                <div class="space-y-0.5 flex-1 min-w-0">
                  <div class="font-bold flex items-center justify-between gap-2">
                    <span class="text-amber-400 truncate">FS: {storageProbe.fs_type.toUpperCase()} ({storageProbe.mount_point})</span>
                    <span class="text-amber-400 text-[10px] uppercase font-bold shrink-0">Sparse (.img) Required</span>
                  </div>
                  <p class="text-[10px] text-muted">
                    {storageProbe.free_gb.toFixed(1)} GB free. {storageProbe.reason || 'Volume requires a sparse disk image.'}
                  </p>
                  {#if rootfs && !rootfsImg}
                    <div class="pt-1.5 flex items-center gap-2">
                      <button
                        type="button"
                        on:click={() => {
                          newImgName = (name || 'container') + '.img';
                          showManualPaths = true;
                          showImageCreator = true;
                        }}
                        class="btn-brutal !py-0.5 !px-2 text-[10px] bg-amber-400 text-bg font-bold"
                      >
                        Create .img for this target
                      </button>
                    </div>
                  {/if}
                </div>
              {:else}
                <div class="w-2.5 h-2.5 rounded-full bg-accent shrink-0 mt-0.5"></div>
                <div class="space-y-0.5 flex-1 min-w-0">
                  <div class="font-bold text-accent flex items-center justify-between gap-2">
                    <span class="truncate">Storage Incompatible: {storageProbe.fs_type.toUpperCase()}</span>
                    <span class="text-[10px] uppercase font-bold shrink-0">Unusable</span>
                  </div>
                  <p class="text-[10px] text-accent/80">
                    {storageProbe.reason}
                  </p>
                </div>
              {/if}
            </div>
          {/if}
        </div>

        <!-- Step 2: Name & Hostname -->
        <div class="grid grid-cols-1 sm:grid-cols-2 gap-4">
          <div>
            <div class="flex items-center justify-between mb-1">
              <label for="create-container-name-input" class="label-brutal !mb-0">Container Name *</label>
              {#if isNameCustomizedByUser && selectedDistroId}
                <button
                  type="button"
                  on:click={handleResetNameToDistro}
                  class="text-[10px] text-muted hover:text-primary font-mono flex items-center gap-1 cursor-pointer"
                  title="Reset to recommended distro name"
                >
                  <RotateCcw size={10} />
                  <span>Reset name</span>
                </button>
              {/if}
            </div>
            <input
              id="create-container-name-input"
              type="text"
              bind:value={name}
              on:input={() => { isNameCustomizedByUser = true; }}
              placeholder="my-server"
              required
              class="input-brutal w-full font-mono text-sm {isNameColliding ? '!border-pink ring-2 ring-pink/50' : ''}"
            />
            <div class="mt-1 flex items-center justify-between text-[10px] font-mono">
              {#if isNameColliding}
                <span class="text-pink font-bold flex items-center gap-1">
                  ✕ Container "{name.trim()}" already exists
                </span>
              {:else if name.trim()}
                <span class="text-lime font-bold flex items-center gap-1">
                  ✓ Name available
                </span>
              {:else}
                <span class="text-muted">Alphanumeric, underscores, dashes</span>
              {/if}
            </div>
          </div>
          <div>
            <label for="create-hostname-input" class="label-brutal">Hostname</label>
            <input
              id="create-hostname-input"
              type="text"
              bind:value={hostname}
              placeholder="droidspaces"
              class="input-brutal w-full font-mono text-sm"
            />
            <p class="text-[10px] text-muted font-mono mt-1">Container internal network hostname</p>
          </div>
        </div>

        <!-- Step 3: Profile Presets -->
        <div class="space-y-2">
          <span class="text-xs font-black uppercase tracking-wider text-ink flex items-center gap-1.5">
            <Zap size={14} class="text-primary" /> Profile Presets
          </span>
          <div class="grid grid-cols-3 gap-2">
            <button
              type="button"
              on:click={() => applyProfile('server')}
              class="p-2.5 rounded-lg border-2 border-line bg-panel hover:bg-panel-alt text-left transition"
            >
              <Server size={14} class="text-blue-500 mb-1" />
              <div class="font-black text-ink text-xs">Server</div>
              <div class="text-[10px] text-muted">512 MB RAM • Headless</div>
            </button>
            <button
              type="button"
              on:click={() => applyProfile('worker')}
              class="p-2.5 rounded-lg border-2 border-line bg-panel hover:bg-panel-alt text-left transition"
            >
              <Cpu size={14} class="text-emerald-500 mb-1" />
              <div class="font-black text-ink text-xs">Micro Worker</div>
              <div class="text-[10px] text-muted">128 MB RAM • 2 Cores</div>
            </button>
            <button
              type="button"
              on:click={() => applyProfile('desktop')}
              class="p-2.5 rounded-lg border-2 border-line bg-panel hover:bg-panel-alt text-left transition"
            >
              <Monitor size={14} class="text-purple-500 mb-1" />
              <div class="font-black text-ink text-xs">Desktop GUI</div>
              <div class="text-[10px] text-muted">2 GB RAM • GPU + X11</div>
            </button>
          </div>
        </div>

        <!-- Step 4: Resource Sliders -->
        <div class="space-y-4 p-4 bg-panel rounded-xl border-2 border-line">
          <div class="space-y-2">
            <div class="flex items-center justify-between">
              <span class="font-black uppercase text-xs text-ink flex items-center gap-1.5">
                <HardDrive size={13} class="text-muted" /> Memory Limit:
                {#if kernelCapabilities && kernelCapabilities.memory_limit === 0}
                  <span class="text-[9px] text-amber-500 font-mono font-bold">(No memcg)</span>
                {/if}
              </span>
              <span class="badge-brutal bg-ink text-paper font-mono text-[11px]">
                {ramOptions[ramSliderIndex].label}
              </span>
            </div>
            <input
              type="range"
              min="0"
              max={ramOptions.length - 1}
              bind:value={ramSliderIndex}
              class="w-full accent-primary cursor-pointer"
            />
            {#if ramOptions[ramSliderIndex].value}
              <label class="flex items-center justify-between p-2.5 bg-paper rounded-lg border-2 border-line cursor-pointer text-xs mt-2">
                <span class="flex items-center gap-1.5 font-bold text-ink">
                  Allow Host Swap (--allow-swap)
                  {#if kernelCapabilities && kernelCapabilities.swap_limit === 0}
                    <span class="text-[9px] text-amber-500 font-mono font-bold">(No swap_limit)</span>
                  {/if}
                </span>
                <input type="checkbox" bind:checked={allowSwap} class="w-4 h-4 accent-primary cursor-pointer" />
              </label>
            {/if}
          </div>

          <div class="space-y-2">
            <div class="flex items-center justify-between">
              <span class="font-black uppercase text-xs text-ink flex items-center gap-1.5">
                <Cpu size={13} class="text-muted" /> CPU Allocation:
                {#if kernelCapabilities && kernelCapabilities.cpu_limit === 0}
                  <span class="text-[9px] text-amber-500 font-mono font-bold">(No cfs_bandwidth)</span>
                {/if}
              </span>
              <span class="badge-brutal bg-ink text-paper font-mono text-[11px]">
                {cpuOptions[cpuSliderIndex].label}
              </span>
            </div>
            <input
              type="range"
              min="0"
              max={cpuOptions.length - 1}
              bind:value={cpuSliderIndex}
              class="w-full accent-primary cursor-pointer"
            />
            <label for="create-cpuset" class="label-brutal">Pin to cores (--cpuset-cpus)</label>
            <input
              id="create-cpuset"
              type="text"
              bind:value={cpusetCpus}
              placeholder="e.g. 0-3,6"
              aria-label="Pin to cores (--cpuset-cpus)"
              class="input-brutal w-full font-mono text-xs"
            />
          </div>
        </div>

        <!-- Step 5: Autostart & Privileges -->
        <div class="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
          <label class="flex items-center gap-2.5 p-3 bg-panel rounded-lg border-2 border-line cursor-pointer col-span-1 sm:col-span-2">
            <input type="checkbox" bind:checked={runAtBoot} class="w-4 h-4 accent-primary cursor-pointer" />
            <div class="flex-1">
              <span class="text-xs font-black uppercase text-ink flex items-center gap-1.5">
                <Power size={13} class="text-amber-500" /> Auto-Boot with Android
              </span>
              <span class="text-[10px] text-muted block">Starts container automatically on phone boot</span>
            </div>
            {#if runAtBoot}
              <!-- svelte-ignore a11y_click_events_have_key_events a11y_no_static_element_interactions -->
              <div class="flex items-center gap-2" on:click|stopPropagation role="presentation">
                <span class="text-[10px] font-bold text-muted">Priority:</span>
                <input
                  type="number"
                  min="1"
                  max="99"
                  bind:value={runAtBootPriority}
                  class="w-16 input-brutal !py-1 !px-2 text-xs text-center font-mono"
                />
              </div>
            {/if}
          </label>

          <label class="flex items-center gap-2.5 p-3 bg-panel rounded-lg border-2 border-line col-span-1 sm:col-span-2 {kernelCapabilities && kernelCapabilities.user_ns === 0 ? 'opacity-50 cursor-not-allowed' : 'cursor-pointer'}">
            <input
              type="checkbox"
              bind:checked={unprivileged}
              disabled={kernelCapabilities && kernelCapabilities.user_ns === 0}
              class="w-4 h-4 accent-primary cursor-pointer"
            />
            <div>
              <span class="text-xs font-black uppercase text-ink flex items-center gap-1.5">
                <Shield size={13} class="text-lime" /> Unprivileged Container (--unprivileged)
                {#if kernelCapabilities && kernelCapabilities.user_ns === 0}
                  <span class="text-[9px] text-amber-500 font-mono font-bold">(No user_ns)</span>
                {/if}
              </span>
              <span class="text-[10px] text-muted block">Root inside is an ordinary user on the phone (user namespace). The rootfs owners are converted before first start; /sdcard, hardware access and host networking turn off.</span>
            </div>
          </label>

          <label class="flex items-center gap-2.5 p-3 bg-panel rounded-lg border-2 border-line cursor-pointer">
            <input type="checkbox" bind:checked={allowSandboxing} class="w-4 h-4 accent-primary cursor-pointer" />
            <div>
              <span class="text-xs font-black uppercase text-ink flex items-center gap-1.5">
                <Shield size={13} class="text-blue-500" /> Docker Sandboxing
                {#if kernelCapabilities && kernelCapabilities.user_ns === 0}
                  <span class="text-[9px] text-amber-500 font-mono font-bold">(No user_ns)</span>
                {/if}
              </span>
              <span class="text-[10px] text-muted block">Enable user namespaces for Docker/Podman</span>
            </div>
          </label>

          <label class="flex items-center gap-2.5 p-3 bg-panel rounded-lg border-2 border-line {unprivileged ? 'opacity-50 cursor-not-allowed' : 'cursor-pointer'}">
            <input type="checkbox" bind:checked={androidStorage} disabled={unprivileged} class="w-4 h-4 accent-primary cursor-pointer" />
            <div>
              <span class="text-xs font-black uppercase text-ink">Mount /sdcard</span>
              <span class="text-[10px] text-muted block">Share phone storage inside container{unprivileged ? ' — unavailable for unprivileged' : ''}</span>
            </div>
          </label>

          <label class="flex items-center gap-2.5 p-3 bg-panel rounded-lg border-2 border-line cursor-pointer">
            <input type="checkbox" bind:checked={gpu} class="w-4 h-4 accent-primary cursor-pointer" />
            <div>
              <span class="text-xs font-black uppercase text-ink">GPU Acceleration</span>
              <span class="text-[10px] text-muted block">Direct Adreno/Mali GPU pass-through</span>
            </div>
          </label>

          <label class="flex items-center gap-2.5 p-3 bg-panel rounded-lg border-2 border-line cursor-pointer">
            <input
              type="checkbox"
              bind:checked={termuxX11}
              on:change={() => { if (termuxX11) anland = false; }}
              class="w-4 h-4 accent-primary cursor-pointer"
            />
            <div>
              <span class="text-xs font-black uppercase text-ink">Termux:X11 Display</span>
              <span class="text-[10px] text-muted block">X11 graphical display server (/tmp/.X11-unix)</span>
            </div>
          </label>

          <label class="flex items-center gap-2.5 p-3 bg-panel rounded-lg border-2 border-line cursor-pointer">
            <input
              type="checkbox"
              bind:checked={anland}
              on:change={() => { if (anland) termuxX11 = false; }}
              class="w-4 h-4 accent-primary cursor-pointer"
            />
            <div>
              <span class="text-xs font-black uppercase text-ink flex items-center gap-1.5">
                <Monitor size={13} class="text-purple-400" /> Anland Wayland (Native)
              </span>
              <span class="text-[10px] text-muted block">Native Wayland broker daemon (/run/display.sock)</span>
            </div>
          </label>
        </div>

        <!-- Step 6: Networking -->
        <div class="space-y-3 p-4 bg-panel rounded-xl border-2 border-line">
          <span class="font-black uppercase text-xs text-ink flex items-center gap-1.5">
            <Wifi size={13} class="text-primary" /> Network Configuration
          </span>
          <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div>
              <label class="label-brutal">Network Mode</label>
              <select bind:value={net} class="input-brutal w-full">
                <option value="nat">NAT (Isolated Virtual IP)</option>
                <option value="host" disabled={unprivileged}>Host (Direct Android Network){unprivileged ? ' — unavailable for unprivileged' : ''}</option>
                <option value="none">None (Air-gapped)</option>
                <option value="gateway">Gateway (Router mode)</option>
                <option value="macvlan">Macvlan {kernelCapabilities && kernelCapabilities.macvlan === 0 ? '(⚠️ No kernel support)' : '(Physical LAN)'}</option>
              </select>
            </div>

            <div>
              <label class="label-brutal">Upstream Interface</label>
              {#if hostInterfaces.length > 0}
                <select bind:value={upstream} class="input-brutal w-full font-mono text-[11px]">
                  <option value="">Auto-Detect Interface</option>
                  {#each hostInterfaces as ifi}
                    <option value={ifi.name}>
                      {ifi.name} ({ifi.type.toUpperCase()}{ifi.ip ? ' - ' + ifi.ip : ''} [{ifi.state}])
                    </option>
                  {/each}
                </select>
              {:else}
                <input
                  type="text"
                  bind:value={upstream}
                  placeholder="wlan0, rmnet_data0"
                  class="input-brutal w-full font-mono text-xs"
                />
              {/if}
            </div>

            {#if net === 'nat'}
              <div>
                <label class="label-brutal">Port Forwarding</label>
                <input
                  type="text"
                  bind:value={ports}
                  placeholder="8080:80, 2222:22/tcp6, 5353:53/udp6"
                  class="input-brutal w-full font-mono text-xs"
                />
              </div>
              <div>
                <label class="label-brutal">Static NAT IP</label>
                <input
                  type="text"
                  bind:value={natIP}
                  placeholder="10.0.3.15"
                  class="input-brutal w-full font-mono text-xs"
                />
              </div>
            {/if}

            {#if net === 'macvlan'}
              <div class="col-span-full grid grid-cols-1 md:grid-cols-2 gap-3 p-3 bg-paper-dark border-2 border-line rounded">
                <div>
                  <label class="label-brutal">Macvlan Parent Interface <span class="text-accent">*</span></label>
                  {#if hostInterfaces.length > 0}
                    <select bind:value={macvlanParent} class="input-brutal w-full font-mono text-[11px]">
                      <option value="">Select Parent NIC (e.g. eth0, usb0)</option>
                      {#each hostInterfaces as ifi}
                        <option value={ifi.name}>
                          {ifi.name} ({ifi.type.toUpperCase()}{ifi.ip ? ' - ' + ifi.ip : ''})
                        </option>
                      {/each}
                    </select>
                  {:else}
                    <input
                      type="text"
                      bind:value={macvlanParent}
                      placeholder="eth0, usb0"
                      class="input-brutal w-full font-mono text-xs"
                    />
                  {/if}
                  <p class="text-[10px] text-muted mt-1">Host NIC to attach to (required). Requires Ethernet or USB NIC.</p>
                </div>
                <div>
                  <label class="label-brutal">Macvlan Mode</label>
                  <select bind:value={macvlanMode} class="input-brutal w-full">
                    <option value="bridge">bridge (Default - containers & LAN communicate)</option>
                    <option value="private">private (No inter-macvlan communication)</option>
                    <option value="vepa">vepa (Virtual Ethernet Port Aggregator)</option>
                    <option value="passthru">passthru (Dedicated 1-to-1 NIC mapping)</option>
                  </select>
                  <p class="text-[10px] text-muted mt-1">Traffic policy across host and physical network switch.</p>
                </div>
              </div>
            {/if}

            {#if net === 'gateway'}
              <div class="col-span-full grid grid-cols-1 md:grid-cols-2 gap-3 p-3 bg-paper-dark border-2 border-line rounded">
                <div>
                  <label class="label-brutal">Gateway Container <span class="text-accent">*</span></label>
                  <div class="space-y-1.5">
                    {#if runningContainers.length > 0}
                      <select
                        bind:value={gatewaySelect}
                        on:change={() => {
                          if (gatewaySelect) {
                            gateway = gatewaySelect;
                          }
                        }}
                        class="input-brutal w-full font-mono text-xs"
                      >
                        <option value="">-- Quick Pick from Running Containers ({runningContainers.length}) --</option>
                        {#each runningContainers as c}
                          <option value={c.name}>{c.name} ({c.os || 'Running'})</option>
                        {/each}
                      </select>
                    {/if}
                    <input
                      type="text"
                      bind:value={gateway}
                      placeholder="e.g. openwrt-01"
                      class="input-brutal w-full font-mono text-xs"
                      required
                    />
                  </div>
                  <p class="text-[10px] text-muted mt-1">Name of the gateway container to route traffic through (--gateway).</p>
                </div>
                <div>
                  <label class="label-brutal">Gateway LAN Interface</label>
                  <input
                    type="text"
                    bind:value={gatewayIface}
                    placeholder="eth1 (auto default)"
                    class="input-brutal w-full font-mono text-xs"
                  />
                  <p class="text-[10px] text-muted mt-1">Interface inside gateway container (--gateway-iface, default: eth1).</p>
                </div>
                <div>
                  <label class="label-brutal">Gateway LAN Segment / Subnet</label>
                  <input
                    type="text"
                    bind:value={gatewayNet}
                    placeholder="lan (auto default)"
                    class="input-brutal w-full font-mono text-xs"
                  />
                  <p class="text-[10px] text-muted mt-1">LAN segment name (--gateway-net, default: lan).</p>
                </div>
                <div>
                  <label class="label-brutal">Gateway Bridge</label>
                  <input
                    type="text"
                    bind:value={gatewayBridge}
                    placeholder="ds-lan (auto default)"
                    class="input-brutal w-full font-mono text-xs"
                  />
                  <p class="text-[10px] text-muted mt-1">Host bridge name (--gateway-bridge, default: ds-lan).</p>
                </div>
              </div>
            {/if}
          </div>
        </div>

        <!-- Advanced Toggle -->
        <div>
          <button
            type="button"
            on:click={() => (showAdvanced = !showAdvanced)}
            class="text-xs font-bold text-primary hover:underline flex items-center gap-1"
          >
            <Sliders size={13} />
            {showAdvanced ? 'Hide Advanced Options' : 'Show Advanced Options (Custom Init, Env, Binds)'}
          </button>

          {#if showAdvanced}
            <div class="mt-3 p-4 bg-panel-alt rounded-lg border-2 border-line space-y-3">
              <div>
                <label class="label-brutal">Custom Init Binary (--init)</label>
                <input
                  type="text"
                  bind:value={customInit}
                  placeholder="/sbin/init, /bin/systemd"
                  class="input-brutal w-full font-mono text-xs"
                />
              </div>
              <div>
                <label class="label-brutal">Environment Variables (KEY=VALUE per line)</label>
                <textarea
                  bind:value={envVars}
                  rows="2"
                  placeholder="FOO=bar&#10;PORT=8080"
                  class="input-brutal w-full font-mono text-xs"
                ></textarea>
              </div>
              <div>
                <label class="label-brutal">Custom Bind Mounts (/host:/container[:ro][:owner] per line)</label>
                <textarea
                  bind:value={customBinds}
                  rows="2"
                  placeholder="/data/data/com.termux/files:/termux&#10;/sdcard/Download:/download:ro:owner"
                  class="input-brutal w-full font-mono text-xs"
                ></textarea>
              </div>
            </div>
          {/if}
        </div>

        <!-- Modal Action Buttons -->
        <div class="pt-4 border-t-2 border-line flex items-center justify-end gap-3">
          <button
            type="button"
            on:click={onClose}
            class="btn-brutal"
          >
            Cancel
          </button>
          <button
            type="submit"
            disabled={isSubmitting}
            class="btn-brutal btn-brutal-primary font-black"
          >
            {isSubmitting ? 'Creating...' : submitLabel}
          </button>
        </div>
      </form>
    </div>
  </div>
{/if}
