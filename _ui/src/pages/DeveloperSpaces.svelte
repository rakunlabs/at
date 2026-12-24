<script lang="ts">
  import { onMount, tick } from 'svelte';
  import {
    ChevronDown, Download, FilePlus, FolderGit2, FolderPlus, GitBranch, LoaderCircle, MessageSquare,
    PanelBottom, PanelLeft, PanelRight, Power, RefreshCw, Search, Settings, Trash2, Upload, X, GitCompare,
    Monitor, Plus, Star, Server, Eye, EyeOff, ChevronsDownUp, ChevronRight, Copy, Scissors, ClipboardPaste, Pencil,
    SquareTerminal, Link2, Files, FolderOpen, FileText, FolderUp, FolderDown,
  } from 'lucide-svelte';
  import SquareAlert from '@/lib/components/icons/SquareAlert.svelte';
  import { storeNavbar } from '@/lib/store/store.svelte';
  import { addToast } from '@/lib/store/toast.svelte';
  import {
    cloneDeveloperProject, copyDeveloperFile, createDeveloperFile, deleteDeveloperFile,
    fetchDeveloperFileBlob, getDeveloperGitDiff, getDeveloperGitStatus, getDeveloperSpace, listDeveloperFiles,
    readDeveloperFile, renameDeveloperFile, resetDeveloperSpace, searchDeveloperFiles, startDeveloperSpace, stopDeveloperSpace,
    updateDeveloperSpace, uploadDeveloperFile, writeDeveloperFile, DEFAULT_DEVELOPER_IMAGE,
    listDeveloperSpaces, createDeveloperSpace, updateDeveloperSpaceMeta, deleteDeveloperSpace, listDeveloperMachines, developerSpaceSelection,
    developerFileURL,
    type DeveloperFileEntry, type DeveloperSearchMatch, type DeveloperSpace, type DeveloperMachine,
  } from '@/lib/api/developer-spaces';
  import MachinesPanel from '@/lib/components/developer/MachinesPanel.svelte';
  import { developerSpaceLabel } from '@/lib/helper/developer-machines';
  import { dockerInsideAllowed, isolationDescription, isolationOptions, type DeveloperIsolation } from '@/lib/helper/developer-isolation';
  import FileTree, { fileIcons, TREE_DRAG_TYPE } from '@/lib/components/developer/FileTree.svelte';
  import CodeEditor from '@/lib/components/developer/CodeEditor.svelte';
  import GitPanel from '@/lib/components/developer/GitPanel.svelte';
  import TerminalPanel from '@/lib/components/developer/TerminalPanel.svelte';
  import HomeSettings from '@/lib/components/developer/HomeSettings.svelte';
  import Markdown from '@/lib/components/Markdown.svelte';
  import {
    baseName, isMarkdownFile, isWithin, joinPath, parentPath, renamedPath, validEntryName,
    SNAPSHOT_DIR, chatProjectLink, type DeveloperTerminalTab,
    copyName, fileKind, flattenTree, formatSize, isHiddenName, previewKind, uploadFolders, type TreeDraft, type UploadItem,
  } from '@/lib/helper/developer-space';
  import { droppedItems, pickedItems, MAX_UPLOAD_FILES } from '@/lib/helper/developer-upload';
  import { router } from 'svelte-spa-router';

  storeNavbar.title = 'Developer Space';

  // ─── Tabs in the main area ───
  type FileTab = { kind: 'file'; key: string; path: string; content: string; saved: string; version: string; loading: boolean; binary: boolean; tooLarge: boolean; preview: boolean; imageURL: string; mediaURL: string; error: string; stale: boolean };
  type DiffTab = { kind: 'diff'; key: string; project: string; file: string; staged: boolean; untracked: boolean; head: boolean; diff: string; loading: boolean };
  type Tab = FileTab | DiffTab;

  const LAYOUT_KEY = 'at.developer-space.layout';
  const SPACE_KEY = 'at.developer-space.selected';

  let space = $state<DeveloperSpace | null>(null);
  // Several spaces: the picker in the top bar switches between them.
  let spaces = $state<DeveloperSpace[]>([]);
  let machines = $state<DeveloperMachine[]>([]);
  let spaceMenu = $state(false);
  let machinesOpen = $state(false);
  let newSpaceOpen = $state(false);
  let newSpace = $state<{ name: string; kind: 'container' | 'machine'; machineId: string; root: string }>({ name: '', kind: 'container', machineId: '', root: '' });
  let creatingSpace = $state(false);
  const machineName = (id = '') => machines.find(m => m.id === id)?.name ?? '';
  const spaceMachine = $derived(space?.kind === 'machine' ? machines.find(m => m.id === space!.machine_id) : undefined);
  const isMachine = $derived(space?.kind === 'machine');
  const machineOnline = $derived(!!spaceMachine?.online);
  let loadError = $state('');
  let project = $state('');
  let projects = $state<DeveloperFileEntry[]>([]);
  let listings = $state<Record<string, DeveloperFileEntry[] | undefined>>({});
  let expanded = $state<Record<string, boolean>>({});
  let folderLoading = $state<Record<string, boolean>>({});
  let tabs = $state<Tab[]>([]);
  let activeKey = $state('');
  let gitChanged = $state<Set<string>>(new Set());
  let gitRevision = $state(0);
  let sidebarView = $state<'files' | 'search'>('files');
  let rightView = $state<'git' | 'none'>('git');
  let showLeft = $state(true);
  let showTerminal = $state(true);
  let leftWidth = $state(260);
  let rightWidth = $state(300);
  let terminalHeight = $state(240);
  let terminalMinimized = $state(false);
  let terminalMaximized = $state(false);
  let terminals = $state<DeveloperTerminalTab[]>([]);
  let activeTerminal = $state('');
  let projectMenu = $state(false);
  let newProjectMode = $state<'' | 'folder' | 'clone'>('');
  let newProjectName = $state('');
  let cloneRemote = $state('');
  let cloneBranch = $state('');
  let creatingProject = $state(false);
  let menu = $state<{ x: number; y: number; entry: DeveloperFileEntry | null; folder: string } | null>(null);
  // File management in the tree.
  let showHidden = $state(true);
  let treeFilter = $state('');
  let focusedPath = $state('');
  let draft = $state<TreeDraft | null>(null);
  let clipboard = $state<{ path: string; type: DeveloperFileEntry['type']; mode: 'cut' | 'copy' } | null>(null);
  const treeRoot = $derived(project);
  const focusedEntry = $derived(focusedPath ? (listings[parentPath(focusedPath)] ?? []).find(e => e.path === focusedPath) : undefined);
  let searchQuery = $state('');
  let searchResults = $state<DeveloperSearchMatch[]>([]);
  let searching = $state(false);
  let searchTruncated = $state(false);
  let starting = $state(false);
  let runtimeConnected = $state(false);
  let settingsOpen = $state(false);
  let settingsSaving = $state(false);
  let settingsForm = $state<{ image: string; cpu: string; memory: string; diskGiB: string; format: boolean; isolation: DeveloperIsolation; dockerInside: boolean }>({ image: '', cpu: '', memory: '', diskGiB: '', format: true, isolation: '', dockerInside: false });
  const isolationChoices = $derived(isolationOptions(space?.runtime));
  const storedIsolation = $derived<DeveloperIsolation>((space?.config?.isolation ?? '') as DeveloperIsolation);
  const selectedIsolation = $derived(isolationChoices.find(option => option.id === settingsForm.isolation));
  let uploadInput: HTMLInputElement;
  let folderUploadInput: HTMLInputElement;
  let uploadFolder = '';
  let upload = $state<{ done: number; total: number; bytes: number; totalBytes: number; current: string; cancelled: boolean; failed: number } | null>(null);
  let imageSizes = $state<Record<string, string>>({});
  /** A file Chats asked to open; opened once the runtime is attached. */
  let pendingFile = '';

  const activeTab = $derived(tabs.find(t => t.key === activeKey));
  const runtimeAvailable = $derived(runtimeConnected && space?.status === 'ready' && !space.execution_suspended && !space.active_control_id);
  const dirty = $derived(new Set(tabs.filter((t): t is FileTab => t.kind === 'file' && t.content !== t.saved).map(t => t.path)));

  // ─── Load ───

  onMount(() => {
    try {
      const saved = JSON.parse(localStorage.getItem(LAYOUT_KEY) || '{}');
      if (typeof saved.leftWidth === 'number') leftWidth = saved.leftWidth;
      if (typeof saved.rightWidth === 'number') rightWidth = saved.rightWidth;
      if (typeof saved.terminalHeight === 'number') terminalHeight = saved.terminalHeight;
      if (typeof saved.showTerminal === 'boolean') showTerminal = saved.showTerminal;
      if (typeof saved.terminalMinimized === 'boolean') terminalMinimized = saved.terminalMinimized;
      if (typeof saved.showLeft === 'boolean') showLeft = saved.showLeft;
      if (saved.rightView === 'git' || saved.rightView === 'none') rightView = saved.rightView;
      if (typeof saved.project === 'string') project = saved.project;
      if (typeof saved.showHidden === 'boolean') showHidden = saved.showHidden;
    } catch { /* defaults */ }
    if (window.matchMedia('(max-width: 767px)').matches) { showLeft = false; rightView = 'none'; showTerminal = false; }
    // Chats links here with ?project=&file= after an edit.
    const query = new URLSearchParams(router.querystring || '');
    const linkedProject = query.get('project');
    if (linkedProject !== null) project = linkedProject;
    pendingFile = query.get('file') || '';
    // ?space= (from Chats) wins over the remembered choice.
    developerSpaceSelection.id = query.get('space') || localStorage.getItem(SPACE_KEY) || '';
    void boot();
    const beforeUnload = (event: BeforeUnloadEvent) => { if (dirty.size) event.preventDefault(); };
    window.addEventListener('beforeunload', beforeUnload);
    return () => window.removeEventListener('beforeunload', beforeUnload);
  });

  $effect(() => {
    const layout = { leftWidth, rightWidth, terminalHeight, terminalMinimized, showTerminal, showLeft, rightView, project, showHidden };
    localStorage.setItem(LAYOUT_KEY, JSON.stringify(layout));
  });

  // Keep the active tab visible when the strip overflows.
  $effect(() => {
    const key = activeKey;
    if (!key) return;
    void tick().then(() => document.querySelector(`[data-tab-key="${CSS.escape(key)}"]`)?.scrollIntoView({ block: 'nearest', inline: 'nearest' }));
  });

  async function loadSpaces() {
    try {
      [spaces, machines] = await Promise.all([listDeveloperSpaces(), listDeveloperMachines().catch(() => [] as DeveloperMachine[])]);
    } catch { /* the picker keeps its last list */ }
  }

  async function boot() {
    loadError = '';
    try {
      space = await getDeveloperSpace();
    } catch (e: any) {
      // A remembered space that was deleted falls back to the default one.
      if (developerSpaceSelection.id && e?.response?.status === 404) {
        developerSpaceSelection.id = '';
        localStorage.removeItem(SPACE_KEY);
        return boot();
      }
      loadError = e?.response?.data?.message || 'Could not open your developer space';
      return;
    }
    await loadSpaces();
    // Opening the page loads metadata only; starting the container is explicit.
    // A space that is already running (started earlier, or used from Chats)
    // is attached to without starting anything.
    // A computer that is offline has nothing to attach to yet.
    const reachable = space.kind === 'machine' ? !!machines.find(m => m.id === space!.machine_id)?.online : !space.runtime?.unavailable;
    if (reachable && space.status === 'ready' && !space.execution_suspended && !space.active_control_id) await attach();
  }

  /** Switches the page to another space; unsaved files block it. */
  async function switchSpace(id: string) {
    spaceMenu = false;
    if (id === space?.id) return;
    if (dirty.size && !confirm('You have unsaved files in this space. Switch anyway? Unsaved edits are lost.')) return;
    const target = spaces.find(s => s.id === id);
    developerSpaceSelection.id = target?.is_default ? '' : id;
    if (developerSpaceSelection.id) localStorage.setItem(SPACE_KEY, id); else localStorage.removeItem(SPACE_KEY);
    tabs = []; activeKey = ''; terminals = []; listings = {}; expanded = {}; projects = []; project = '';
    runtimeConnected = false; settingsOpen = false;
    await boot();
  }

  async function submitNewSpace(event: SubmitEvent) {
    event.preventDefault();
    if (creatingSpace || !newSpace.name.trim()) return;
    if (newSpace.kind === 'machine' && !newSpace.machineId) {
      addToast('Choose a computer, or add one under Computers first.', 'alert');
      return;
    }
    creatingSpace = true;
    try {
      const created = await createDeveloperSpace({
        name: newSpace.name.trim(), kind: newSpace.kind,
        ...(newSpace.kind === 'machine' ? { machine_id: newSpace.machineId, root_path: newSpace.root.trim() } : {}),
      });
      newSpaceOpen = false;
      newSpace = { name: '', kind: 'container', machineId: '', root: '' };
      await loadSpaces();
      await switchSpace(created.id);
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not create the space', 'alert');
    } finally {
      creatingSpace = false;
    }
  }

  /** Switches to the computer's space, or opens the New space form for it. */
  async function useMachine(m: DeveloperMachine) {
    machinesOpen = false;
    const existing = spaces.find(s => s.kind === 'machine' && s.machine_id === m.id);
    if (existing) {
      await switchSpace(existing.id);
      return;
    }
    newSpace = { name: m.name, kind: 'machine', machineId: m.id, root: '' };
    newSpaceOpen = true;
  }

  async function renameSpace() {
    if (!space) return;
    const name = prompt('Name of this space', space.name)?.trim();
    if (!name || name === space.name) return;
    try {
      space = { ...space, ...(await updateDeveloperSpaceMeta(space.id, { name })) };
      await loadSpaces();
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not rename the space', 'alert');
    }
  }

  async function makeDefault() {
    if (!space) return;
    try {
      space = { ...space, ...(await updateDeveloperSpaceMeta(space.id, { default: true })) };
      developerSpaceSelection.id = '';
      localStorage.removeItem(SPACE_KEY);
      await loadSpaces();
      addToast(`${space.name} is now your default space; Chats uses it unless a chat picks another.`, 'info');
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not change the default space', 'alert');
    }
  }

  /** Connects the page to a container that is already running. */
  async function attach() {
    runtimeConnected = true;
    await loadRoot();
    if (project && !projects.some(p => p.path === project)) project = '';
    if (project) await openProject(project);
    if (pendingFile) { const file = pendingFile; pendingFile = ''; await openFile(file); }
  }

  async function start() {
    if (starting || space?.active_control_id) return;
    starting = true;
    try {
      space = await startDeveloperSpace();
      await attach();
      if (!terminals.length) newTerminal();
    } catch (e: any) {
      const message = e?.response?.data?.message || 'The space could not start';
      try { space = await getDeveloperSpace(); } catch { /* retain metadata on a failed read */ }
      space = space ? { ...space, status: 'error', error: message } : space;
    } finally {
      starting = false;
    }
  }

  async function stop() {
	if (space?.runtime?.backend === 'kubernetes' && !confirm('Stop this Kubernetes space? Workspace and home files are kept, but installed system packages will be lost. Use a prepared image to keep your tools available.')) return;
    if (dirty.size && !confirm('You have unsaved files. Stop the space anyway? Unsaved edits stay in the editor.')) return;
    try {
      space = await stopDeveloperSpace();
      runtimeConnected = false;
      terminals = [];
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not stop the space', 'alert');
      try {
        space = await getDeveloperSpace();
        if (space.execution_suspended) { runtimeConnected = false; terminals = []; }
      } catch { /* failure does not prove the runtime stopped */ }
    }
  }

  function openSettings() {
    if (!space) return;
    settingsForm = {
      image: space.image || '',
      cpu: space.cpu_limit || '',
      memory: space.memory_limit || '',
      diskGiB: space.disk_limit_bytes ? String(+(space.disk_limit_bytes / 2 ** 30).toFixed(2)) : '',
      format: !space.config?.disable_formatter,
      isolation: (space.config?.isolation ?? '') as DeveloperIsolation,
      dockerInside: !!space.config?.docker_inside,
    };
    settingsOpen = true;
  }

  async function saveSettings() {
    if (!space) return;
    const disk = settingsForm.diskGiB.trim();
    const diskBytes = disk ? Math.round(Number(disk) * 2 ** 30) : 0;
    if (disk && (!Number.isFinite(diskBytes) || diskBytes <= 0)) {
      addToast('Disk limit must be a positive number of GiB', 'alert');
      return;
    }
    // Only container settings need a restart; the formatter switch does not.
    const dockerInside = dockerInsideAllowed(settingsForm.isolation) && settingsForm.dockerInside;
    const isolationChanged = settingsForm.isolation !== storedIsolation || dockerInside !== !!space.config?.docker_inside;
    const containerChanged = settingsForm.image.trim() !== (space.image || '') || settingsForm.cpu.trim() !== (space.cpu_limit || '')
      || settingsForm.memory.trim() !== (space.memory_limit || '') || diskBytes !== (space.disk_limit_bytes || 0) || isolationChanged;
    const running = space.status === 'ready' && containerChanged;
    if (running && dirty.size && !confirm('Applying these settings restarts the container. You have unsaved files; continue? Unsaved edits stay in the editor.')) return;
    settingsSaving = true;
    try {
      space = await updateDeveloperSpace({
        image: settingsForm.image.trim(), cpu_limit: settingsForm.cpu.trim(), memory_limit: settingsForm.memory.trim(),
        disk_limit_bytes: diskBytes,
        config: { ...space.config, disable_formatter: !settingsForm.format, isolation: settingsForm.isolation, docker_inside: dockerInside },
      });
      settingsOpen = false;
      if (running) {
        addToast('Settings saved. Restarting the container; packages installed in the old one are not carried over.', 'info');
        terminals = [];
        await start();
      } else if (containerChanged) {
        addToast('Settings saved. They apply the next time the space starts.', 'info');
      } else {
        addToast('Settings saved.', 'info');
      }
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not save the settings', 'alert');
    } finally {
      settingsSaving = false;
    }
  }

  async function restartForHome() {
    if (dirty.size && !confirm('Mounting the home restarts the container. You have unsaved files; continue? Unsaved edits stay in the editor.')) return;
    terminals = [];
    await start();
  }

  async function reset() {
    if (isMachine && space) {
      if (!confirm(`Remove the space "${space.name}"? Its files stay on ${spaceMachine?.name || 'the computer'}; only the space is removed from AT.`)) return;
      try {
        await deleteDeveloperSpace(space.id);
        developerSpaceSelection.id = '';
        localStorage.removeItem(SPACE_KEY);
        tabs = []; activeKey = ''; terminals = []; listings = {}; expanded = {}; project = ''; runtimeConnected = false;
        await boot();
      } catch (e: any) {
        addToast(e?.response?.data?.message || 'Could not remove the space', 'alert');
      }
      return;
    }
    const answer = prompt('This permanently deletes every file and project in your developer space. Type "delete" to confirm.');
    if (answer !== 'delete') return;
    try {
      const result = await resetDeveloperSpace();
      if (result.cleanup_warning) addToast(result.cleanup_warning, 'alert');
      developerSpaceSelection.id = '';
      localStorage.removeItem(SPACE_KEY);
      tabs = []; activeKey = ''; terminals = []; listings = {}; expanded = {}; project = ''; runtimeConnected = false;
      await boot();
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not reset the space', 'alert');
      try {
        space = await getDeveloperSpace();
        if (space.execution_suspended) { runtimeConnected = false; terminals = []; }
      } catch { /* keep the last known space and edits */ }
    }
  }

  // ─── Files ───

  async function loadFolder(folder: string) {
    if (!runtimeAvailable) return;
    folderLoading = { ...folderLoading, [folder]: true };
    try {
      const result = await listDeveloperFiles(folder);
      // .at-snapshots holds the undo history; it is not a project.
      const entries = folder === '' ? result.entries.filter(e => e.name !== SNAPSHOT_DIR) : result.entries;
      listings = { ...listings, [folder]: entries };
      if (folder === '') projects = entries.filter(e => e.type === 'dir' && !isHiddenName(e.name));
    } catch (e: any) {
      if (e?.response?.status === 404) {
        const { [folder]: _, ...rest } = listings; listings = rest;
        expanded = { ...expanded, [folder]: false };
      } else addToast(e?.response?.data?.message || `Could not list ${folder || 'the space'}`, 'alert');
    } finally {
      const { [folder]: _, ...rest } = folderLoading; folderLoading = rest;
    }
  }

  const loadRoot = () => loadFolder('');

  async function refreshTree() {
    if (!runtimeAvailable) return;
    const open = ['', ...Object.keys(expanded).filter(k => expanded[k])];
    await Promise.all(open.map(loadFolder));
    await refreshGitMarks();
  }

  async function toggleFolder(path: string) {
    if (!runtimeAvailable) return;
    const next = !expanded[path];
    expanded = { ...expanded, [path]: next };
    if (next && !listings[path]) await loadFolder(path);
  }

  async function openProject(path: string) {
    project = path;
    projectMenu = false;
    // Selection is metadata-only until the user explicitly starts.
    if (!runtimeAvailable) return;
    expanded = { ...expanded, [path]: true };
    if (!listings[path]) await loadFolder(path);
    await refreshGitMarks();
  }

  async function refreshGitMarks() {
    if (!runtimeAvailable) return;
    if (!project) { gitChanged = new Set(); return; }
    try {
      const status = await getDeveloperGitStatus(project);
      const marks = new Set<string>();
      for (const file of [...status.staged.map(f => f.path), ...status.unstaged.map(f => f.path), ...status.untracked, ...status.conflicted]) {
        const full = joinPath(project, file);
        marks.add(full);
        let folder = parentPath(full);
        while (folder && folder !== project) { marks.add(folder); folder = parentPath(folder); }
      }
      gitChanged = marks;
    } catch { gitChanged = new Set(); }
  }

  async function openFile(path: string) {
    if (!runtimeAvailable) return;
    const key = `file:${path}`;
    const existing = tabs.find(t => t.key === key);
    activeKey = key;
    if (existing) return;
    const tab: FileTab = { kind: 'file', key, path, content: '', saved: '', version: '', loading: true, binary: false, tooLarge: false, preview: isMarkdownFile(path), imageURL: '', mediaURL: '', error: '', stale: false };
    tabs = [...tabs, tab];
    await loadFileTab(key);
  }

  function fileTab(key: string): FileTab | undefined {
    const tab = tabs.find(t => t.key === key);
    return tab?.kind === 'file' ? tab : undefined;
  }

  function patchTab(key: string, patch: Partial<Tab>) {
    tabs = tabs.map(t => (t.key === key ? ({ ...t, ...patch } as Tab) : t));
  }

  async function loadFileTab(key: string) {
    if (!runtimeAvailable) return;
    const tab = fileTab(key);
    if (!tab) return;
    patchTab(key, { loading: true, error: '' });
    try {
      const kind = previewKind(tab.path);
      if (kind === 'pdf') {
        // A sandboxed response (CSP sandbox) is refused by Chrome's PDF
        // viewer, so PDFs load as a blob, like images.
        const blob = await fetchDeveloperFileBlob(tab.path);
        if (tab.mediaURL.startsWith('blob:')) URL.revokeObjectURL(tab.mediaURL);
        patchTab(key, { mediaURL: URL.createObjectURL(new Blob([blob], { type: 'application/pdf' })), loading: false, binary: true, stale: false });
        return;
      }
      if (kind === 'video' || kind === 'audio') {
        // Streamed by the server with Range support: the element seeks
        // without downloading the whole file. A cache-busting key makes
        // Reload fetch the current bytes.
        const url = new URL(developerFileURL(tab.path));
        url.searchParams.set('v', String(Date.now()));
        patchTab(key, { mediaURL: url.toString(), loading: false, binary: true, stale: false });
        return;
      }
      if (kind === 'image') {
        const blob = await fetchDeveloperFileBlob(tab.path);
        if (tab.imageURL) URL.revokeObjectURL(tab.imageURL);
        patchTab(key, { imageURL: URL.createObjectURL(blob), loading: false, binary: true, stale: false });
        return;
      }
      const file = await readDeveloperFile(tab.path);
      patchTab(key, {
        content: file.content ?? '', saved: file.content ?? '', version: file.version ?? '',
        binary: !!file.binary, tooLarge: !!file.too_large, loading: false, stale: false,
      });
    } catch (e: any) {
      patchTab(key, { loading: false, error: e?.response?.data?.message || e?.message || 'Could not open the file' });
    }
  }

  async function saveTab(key: string) {
    if (!runtimeAvailable) return;
    const tab = fileTab(key);
    if (!tab || tab.binary || tab.tooLarge || tab.content === tab.saved) return;
    const content = tab.content;
    try {
      const result = await writeDeveloperFile(tab.path, content, tab.version);
      patchTab(key, { saved: content, version: result.version, stale: false });
      gitRevision++;
      void refreshGitMarks();
    } catch (e: any) {
      if (e?.response?.status === 409) {
        patchTab(key, { stale: true });
        addToast('This file changed on disk since you opened it. Reload it or overwrite from the banner.', 'alert');
      } else addToast(e?.response?.data?.message || 'Could not save the file', 'alert');
    }
  }

  async function overwrite(key: string) {
    if (!runtimeAvailable) return;
    const tab = fileTab(key);
    if (!tab) return;
    try {
      const result = await writeDeveloperFile(tab.path, tab.content, '');
      patchTab(key, { saved: tab.content, version: result.version, stale: false });
      gitRevision++;
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not save the file', 'alert');
    }
  }

  function closeTab(key: string) {
    const tab = tabs.find(t => t.key === key);
    if (tab?.kind === 'file' && tab.content !== tab.saved && !confirm(`Discard unsaved changes to ${baseName(tab.path)}?`)) return;
    if (tab?.kind === 'file' && tab.imageURL) URL.revokeObjectURL(tab.imageURL);
    if (tab?.kind === 'file' && tab.mediaURL.startsWith('blob:')) URL.revokeObjectURL(tab.mediaURL);
    const index = tabs.findIndex(t => t.key === key);
    tabs = tabs.filter(t => t.key !== key);
    if (activeKey === key) activeKey = tabs[Math.min(index, tabs.length - 1)]?.key ?? '';
  }

  async function download(path: string) {
    if (!runtimeAvailable) return;
    // A plain link: the server streams the file, so large files never sit
    // in the page's memory. The download attribute keeps a failed request
    // (stopped space, deleted file) in the downloads bar instead of
    // navigating away from the page.
    const a = document.createElement('a');
    a.href = developerFileURL(path, { download: true });
    a.download = baseName(path);
    a.rel = 'noopener';
    a.click();
  }

  // ─── Tree actions ───

  function showMenu(event: MouseEvent, entry: DeveloperFileEntry | null, folder = '') {
    if (!runtimeAvailable) return;
    menu = { x: Math.min(event.clientX, window.innerWidth - 250), y: Math.min(event.clientY, window.innerHeight - 440), entry, folder: entry ? (entry.type === 'dir' ? entry.path : parentPath(entry.path)) : folder };
  }

  async function createEntry(folder: string, type: 'file' | 'dir') {
    if (!runtimeAvailable) return;
    menu = null;
    // The new name is typed inline in the tree, inside the target folder.
    if (folder && !expanded[folder]) {
      expanded = { ...expanded, [folder]: true };
      if (!listings[folder]) await loadFolder(folder);
    }
    sidebarView = 'files';
    showLeft = true;
    treeFilter = '';
    draft = { mode: 'create', folder, type };
  }

  async function renameEntry(entry: DeveloperFileEntry) {
    if (!runtimeAvailable) return;
    menu = null;
    draft = { mode: 'rename', path: entry.path };
  }

  /** Applies the inline input. Blur and Enter both commit; an unchanged or empty name cancels. */
  async function commitDraft(current: TreeDraft, rawName: string) {
    if (!runtimeAvailable || draft !== current) return;
    draft = null;
    const name = rawName.trim();
    if (current.mode === 'create') {
      if (!name) return;
      const problem = validEntryName(name);
      if (problem) { addToast(problem, 'alert'); return; }
      const path = joinPath(current.folder, name);
      try {
        await createDeveloperFile(path, current.type);
        await loadFolder(current.folder);
        focusedPath = path;
        if (current.type === 'file') await openFile(path);
      } catch (e: any) {
        addToast(e?.response?.data?.message || 'Could not create it', 'alert');
      }
      return;
    }
    const from = current.path;
    if (!name || name === baseName(from)) return;
    const problem = validEntryName(name);
    if (problem) { addToast(problem, 'alert'); return; }
    await moveEntry(from, joinPath(parentPath(from), name));
  }

  /** Renames or moves `from` to `to`, keeping open tabs, the project and the clipboard pointed at it. */
  async function moveEntry(from: string, to: string) {
    if (!runtimeAvailable) return;
    if (from === to) return;
    const dirtyInside = tabs.some(t => t.kind === 'file' && isWithin(t.path, from) && t.content !== t.saved);
    if (dirtyInside && !confirm(`${baseName(from)} has unsaved edits open. Move it anyway? The edits stay in their tabs.`)) return;
    try {
      await renameDeveloperFile(from, to);
      tabs = tabs.map(t => (t.kind === 'file' && isWithin(t.path, from) ? { ...t, path: renamedPath(t.path, from, to), key: `file:${renamedPath(t.path, from, to)}` } : t));
      if (activeKey.startsWith('file:') && isWithin(activeKey.slice(5), from)) activeKey = `file:${renamedPath(activeKey.slice(5), from, to)}`;
      if (project === from) project = to;
      if (clipboard && isWithin(clipboard.path, from)) clipboard = null;
      expanded = Object.fromEntries(Object.entries(expanded).map(([k, v]) => [renamedPath(k, from, to), v]));
      focusedPath = to;
      await Promise.all([...new Set([parentPath(from), parentPath(to)])].map(loadFolder));
      void refreshGitMarks();
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not move it', 'alert');
    }
  }

  /** Dropped on a folder: moves a tree entry there under the same name. */
  async function dropMove(from: string, toFolder: string) {
    if (!runtimeAvailable) return;
    if (isWithin(toFolder, from)) { addToast('A folder cannot be moved into itself.', 'alert'); return; }
    const target = joinPath(toFolder, baseName(from));
    if ((listings[toFolder] ?? []).some(e => e.path === target)) { addToast(`${baseName(from)} already exists in ${toFolder || 'the space'}.`, 'alert'); return; }
    await moveEntry(from, target);
  }

  function setClipboard(entry: DeveloperFileEntry, mode: 'cut' | 'copy') {
    menu = null;
    clipboard = { path: entry.path, type: entry.type, mode };
    addToast(`${mode === 'cut' ? 'Cut' : 'Copied'} ${entry.name}. Paste it into a folder.`, 'info');
  }

  /** Pastes the clipboard into `folder`; a copy next to an existing name gets " copy". */
  async function pasteInto(folder: string) {
    if (!runtimeAvailable) return;
    menu = null;
    const item = clipboard;
    if (!item) return;
    if (item.type === 'dir' && isWithin(folder, item.path)) { addToast('A folder cannot be pasted into itself.', 'alert'); return; }
    if (!listings[folder]) await loadFolder(folder);
    const taken = new Set((listings[folder] ?? []).map(e => e.name));
    if (item.mode === 'cut') {
      if (parentPath(item.path) === folder) { clipboard = null; return; }
      if (taken.has(baseName(item.path))) { addToast(`${baseName(item.path)} already exists here.`, 'alert'); return; }
      await moveEntry(item.path, joinPath(folder, baseName(item.path)));
      clipboard = null;
    } else {
      await copyEntry(item.path, joinPath(folder, copyName(baseName(item.path), taken, item.type === 'dir')));
    }
    if (folder) expanded = { ...expanded, [folder]: true };
  }

  async function duplicateEntry(entry: DeveloperFileEntry) {
    if (!runtimeAvailable) return;
    menu = null;
    const folder = parentPath(entry.path);
    const taken = new Set((listings[folder] ?? []).map(e => e.name));
    await copyEntry(entry.path, joinPath(folder, copyName(entry.name, taken, entry.type === 'dir')));
  }

  async function copyEntry(from: string, to: string) {
    if (!runtimeAvailable) return;
    try {
      await copyDeveloperFile(from, to);
      await loadFolder(parentPath(to));
      focusedPath = to;
      void refreshGitMarks();
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not copy it', 'alert');
    }
  }

  async function copyPath(path: string, absolute: boolean) {
    menu = null;
    const text = absolute ? (isMachine ? path : `/workspace/${path}`) : path;
    try { await navigator.clipboard.writeText(text); addToast('Path copied.', 'info'); }
    catch { addToast(text, 'info'); }
  }

  function terminalAt(folder: string) {
    if (!runtimeAvailable) return;
    menu = null;
    terminals = [...terminals, { id: `t${Date.now()}`, cwd: folder, generation: 0 }];
    activeTerminal = terminals[terminals.length - 1].id;
    showTerminal = true;
    terminalMinimized = false;
  }

  function collapseAll() {
    expanded = project ? { [project]: true } : {};
  }

  /** Arrow keys, Enter, F2, Delete and clipboard shortcuts on the focused tree row. */
  function treeKeydown(event: KeyboardEvent) {
    if (!runtimeAvailable || draft || (event.target as HTMLElement).tagName === 'INPUT') return;
    const rows = flattenTree(listings, expanded, treeRoot, showHidden, treeFilter);
    if (!rows.length) return;
    const index = rows.findIndex(r => r.path === focusedPath);
    const current = index >= 0 ? rows[index] : undefined;
    const go = (row: DeveloperFileEntry | undefined) => {
      if (!row) return;
      focusedPath = row.path;
      void tick().then(() => document.querySelector<HTMLElement>(`[data-tree-path="${CSS.escape(row.path)}"]`)?.focus());
    };
    const mod = event.ctrlKey || event.metaKey;
    let handled = true;
    switch (event.key) {
      case 'ArrowDown': go(rows[Math.min(rows.length - 1, index + 1)]); break;
      case 'ArrowUp': go(rows[Math.max(0, index - 1)]); break;
      case 'Home': go(rows[0]); break;
      case 'End': go(rows[rows.length - 1]); break;
      case 'ArrowRight':
        if (current?.type === 'dir') { if (!expanded[current.path]) void toggleFolder(current.path); else go(rows[index + 1]); }
        break;
      case 'ArrowLeft':
        if (current?.type === 'dir' && expanded[current.path]) void toggleFolder(current.path);
        else go(rows.find(r => r.path === parentPath(current?.path ?? '')));
        break;
      case 'Enter':
        if (current) { if (current.type === 'dir') void toggleFolder(current.path); else void openFile(current.path); }
        break;
      case 'F2': if (current) void renameEntry(current); break;
      case 'Delete': if (current) void deleteEntry(current); break;
      default:
        if (mod && event.key.toLowerCase() === 'c' && current) setClipboard(current, 'copy');
        else if (mod && event.key.toLowerCase() === 'x' && current) setClipboard(current, 'cut');
        else if (mod && event.key.toLowerCase() === 'v' && clipboard) void pasteInto(current ? (current.type === 'dir' ? current.path : parentPath(current.path)) : treeRoot);
        else if (mod && event.key.toLowerCase() === 'd' && current) void duplicateEntry(current);
        else handled = false;
    }
    if (handled) event.preventDefault();
  }

  async function deleteEntry(entry: DeveloperFileEntry) {
    if (!runtimeAvailable) return;
    menu = null;
    const what = entry.type === 'dir' ? `the folder "${entry.path}" and everything in it` : `"${entry.path}"`;
    if (!confirm(`Delete ${what}? This cannot be undone.`)) return;
    try {
      await deleteDeveloperFile(entry.path);
      tabs = tabs.filter(t => !(t.kind === 'file' && isWithin(t.path, entry.path)));
      if (activeKey && !tabs.some(t => t.key === activeKey)) activeKey = tabs[0]?.key ?? '';
      if (project === entry.path) project = '';
      if (clipboard && isWithin(clipboard.path, entry.path)) clipboard = null;
      if (isWithin(focusedPath, entry.path)) focusedPath = parentPath(entry.path);
      await loadFolder(parentPath(entry.path));
      void refreshGitMarks();
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not delete it', 'alert');
    }
  }

  function pickUpload(folder: string, folders = false) {
    if (!runtimeAvailable) return;
    menu = null;
    uploadFolder = folder;
    (folders ? folderUploadInput : uploadInput).click();
  }

  /** Plain file list (picker or a drop without folders). */
  async function uploadFiles(folder: string, files: FileList | File[]) {
    if (!runtimeAvailable) return;
    await uploadItems(folder, [...files].map(file => ({ file, relativePath: file.name })));
  }

  /** A drop on the tree: folders are walked so their structure is kept. */
  async function uploadDrop(folder: string, transfer: DataTransfer) {
    if (!runtimeAvailable) return;
    const { items, truncated } = await droppedItems(transfer);
    if (truncated) addToast(`Only the first ${MAX_UPLOAD_FILES} files of the drop are uploaded.`, 'alert');
    await uploadItems(folder, items);
  }

  /**
   * Uploads files keeping their relative folders: folders are created first
   * (shallowest first), then files one at a time with a progress strip.
   * Cancel stops after the file in flight.
   */
  async function uploadItems(folder: string, items: UploadItem[]) {
    if (!runtimeAvailable) return;
    if (!items.length) return;
    if (upload) { addToast('An upload is already running.', 'alert'); return; }
    if (items.length > MAX_UPLOAD_FILES) {
      addToast(`Only the first ${MAX_UPLOAD_FILES} files are uploaded.`, 'alert');
      items = items.slice(0, MAX_UPLOAD_FILES);
    }
    const totalBytes = items.reduce((sum, item) => sum + item.file.size, 0);
    upload = { done: 0, total: items.length, bytes: 0, totalBytes, current: '', cancelled: false, failed: 0 };
    try {
      for (const sub of uploadFolders(items)) {
        try { await createDeveloperFile(joinPath(folder, sub), 'dir'); }
        catch (e: any) { if (e?.response?.status !== 409) throw e; }
      }
      for (const item of items) {
        if (upload.cancelled) break;
        upload.current = item.relativePath;
        const target = joinPath(folder, parentPath(item.relativePath));
        try { await uploadDeveloperFile(target, item.file); }
        catch (e: any) {
          upload.failed++;
          if (upload.failed <= 3) addToast(`${item.relativePath}: ${e?.response?.data?.message || 'upload failed'}`, 'alert');
        }
        upload.done++;
        upload.bytes += item.file.size;
      }
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Upload failed', 'alert');
    } finally {
      const { done, failed, cancelled } = upload;
      upload = null;
      if (folder) expanded = { ...expanded, [folder]: true };
      await loadFolder(folder);
      const ok = done - failed;
      if (ok > 0) addToast(`Uploaded ${ok} file${ok === 1 ? '' : 's'}${failed ? `, ${failed} failed` : ''}${cancelled ? ' (cancelled)' : ''}`);
      void refreshGitMarks();
    }
  }

  /** Folders download as a zip the server streams; the browser handles the file. */
  function downloadFolder(path: string) {
    if (!runtimeAvailable) return;
    menu = null;
    const a = document.createElement('a');
    a.href = developerFileURL(path, { folder: true });
    a.download = `${baseName(path) || 'workspace'}.zip`;
    a.rel = 'noopener';
    a.click();
  }

  // ─── Projects ───

  async function createProject() {
    if (!runtimeAvailable) return;
    creatingProject = true;
    try {
      if (newProjectMode === 'folder') {
        const problem = validEntryName(newProjectName);
        if (problem) { addToast(problem, 'alert'); return; }
        await createDeveloperFile(newProjectName.trim(), 'dir');
        await loadRoot();
        await openProject(newProjectName.trim());
      } else {
        const result = await cloneDeveloperProject(cloneRemote.trim(), newProjectName.trim(), cloneBranch.trim());
        await loadRoot();
        await openProject(result.path);
        addToast(`Cloned into ${result.path}`);
      }
      newProjectMode = ''; newProjectName = ''; cloneRemote = ''; cloneBranch = '';
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not create the project', 'alert');
    } finally {
      creatingProject = false;
    }
  }

  // ─── Diff tabs ───

  async function openDiff(file: string, opts: { staged?: boolean; untracked?: boolean; head?: boolean }) {
    if (!runtimeAvailable) return;
    const key = `diff:${project}:${opts.head ? 'head' : opts.staged ? 'staged' : 'work'}:${file}`;
    if (!tabs.some(t => t.key === key)) tabs = [...tabs, { kind: 'diff', key, project, file, staged: !!opts.staged, untracked: !!opts.untracked, head: !!opts.head, diff: '', loading: true }];
    activeKey = key;
    await loadDiff(key);
  }

  async function loadDiff(key: string) {
    if (!runtimeAvailable) return;
    const tab = tabs.find(t => t.key === key);
    if (tab?.kind !== 'diff') return;
    patchTab(key, { loading: true });
    try {
      const result = await getDeveloperGitDiff(tab.project, tab.file, { staged: tab.staged, untracked: tab.untracked, head: tab.head });
      patchTab(key, { diff: result.diff, loading: false });
    } catch (e: any) {
      patchTab(key, { diff: e?.response?.data?.message || 'Could not load the diff', loading: false });
    }
  }

  function diffLineClass(line: string) {
    if (line.startsWith('+++') || line.startsWith('---')) return 'text-dark-text-muted';
    if (line.startsWith('+')) return 'bg-green-950/40 text-green-300';
    if (line.startsWith('-')) return 'bg-red-950/40 text-red-300';
    if (line.startsWith('@@')) return 'text-blue-300';
    return 'text-dark-text-secondary';
  }

  // ─── Search ───

  async function runSearch() {
    if (!runtimeAvailable) return;
    if (!searchQuery.trim()) return;
    searching = true;
    try {
      const result = await searchDeveloperFiles(project, searchQuery);
      searchResults = result.matches;
      searchTruncated = result.truncated;
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Search failed', 'alert');
    } finally {
      searching = false;
    }
  }

  // ─── Terminals ───

  let terminalSeq = 0;
  function newTerminal() {
    if (!runtimeAvailable) return;
    const id = `t${Date.now()}-${terminalSeq++}`;
    terminals = [...terminals, { id, cwd: project, generation: 0 }];
    activeTerminal = id;
    showTerminal = true;
    terminalMinimized = false;
  }

  function closeTerminal(id: string) {
    const index = terminals.findIndex(t => t.id === id);
    terminals = terminals.filter(t => t.id !== id);
    if (activeTerminal === id) activeTerminal = terminals[Math.min(index, terminals.length - 1)]?.id ?? '';
  }

  // ─── Resizing ───

  function drag(event: PointerEvent, apply: (dx: number, dy: number) => void) {
    event.preventDefault();
    const startX = event.clientX, startY = event.clientY;
    const target = event.currentTarget as HTMLElement;
    target.setPointerCapture(event.pointerId);
    const move = (e: PointerEvent) => apply(e.clientX - startX, e.clientY - startY);
    const up = () => { target.removeEventListener('pointermove', move); target.removeEventListener('pointerup', up); };
    target.addEventListener('pointermove', move);
    target.addEventListener('pointerup', up);
  }
  const clamp = (value: number, min: number, max: number) => Math.max(min, Math.min(max, value));

  function resizeLeft(event: PointerEvent) { const start = leftWidth; drag(event, dx => { leftWidth = clamp(start + dx, 180, 520); }); }
  function resizeRight(event: PointerEvent) { const start = rightWidth; drag(event, dx => { rightWidth = clamp(start - dx, 220, 560); }); }
  function resizeTerminal(event: PointerEvent) { const start = terminalHeight; drag(event, (_dx, dy) => { terminalHeight = clamp(start - dy, 100, Math.round(window.innerHeight * 0.75)); }); }

  function keydown(event: KeyboardEvent) {
    if ((event.ctrlKey || event.metaKey) && event.key === 's' && activeTab?.kind === 'file' && !terminalMaximized) {
      event.preventDefault();
      void saveTab(activeTab.key);
    }
    if ((event.ctrlKey || event.metaKey) && event.key === '`') {
      event.preventDefault();
      showTerminal = !showTerminal;
      if (showTerminal && !terminals.length) newTerminal();
    }
    if (event.key === 'Escape') { menu = null; projectMenu = false; spaceMenu = false; }
    if ((event.ctrlKey || event.metaKey) && event.shiftKey && event.key.toLowerCase() === 'e' && runtimeAvailable) {
      event.preventDefault();
      showLeft = true;
      sidebarView = 'files';
      void tick().then(() => (document.querySelector<HTMLElement>('[data-tree-path][tabindex="0"]') ?? document.querySelector<HTMLElement>('[data-tree-path]'))?.focus());
    }
  }

  function tabLabel(tab: Tab) {
    if (tab.kind === 'file') return baseName(tab.path);
    return `${baseName(tab.file)} (${tab.staged ? 'staged' : 'changes'})`;
  }

  // ─── Full screen terminal ───

  function toggleTerminalMaximized() {
    terminalMaximized = !terminalMaximized;
    if (terminalMaximized) terminalMinimized = false;
  }

  // Full screen ends with the terminal it shows, so it never returns by itself.
  $effect(() => {
    if (terminalMaximized && !(showTerminal && runtimeAvailable && terminals.length)) terminalMaximized = false;
  });

  // Escape belongs to the shell. The capture phase takes this chord before xterm
  // reads it; outside the terminal it keeps its usual meaning.
  function terminalFullScreenKey(event: KeyboardEvent) {
    if (!(event.ctrlKey || event.metaKey) || !event.shiftKey || event.altKey || event.code !== 'KeyF') return;
    if (!terminalMaximized && !(event.target as Element | null)?.closest?.('[data-terminal-panel]')) return;
    event.preventDefault();
    event.stopPropagation();
    if (!event.repeat && terminals.length) toggleTerminalMaximized();
  }
</script>

<svelte:head><title>AT | Developer Space</title></svelte:head>
<svelte:window onkeydowncapture={terminalFullScreenKey} onkeydown={keydown} onclick={() => { menu = null; spaceMenu = false; }} />

<input bind:this={uploadInput} type="file" multiple class="hidden" onchange={event => { const files = event.currentTarget.files; if (files) void uploadFiles(uploadFolder, files); event.currentTarget.value = ''; }} />
<input bind:this={folderUploadInput} type="file" multiple webkitdirectory class="hidden" onchange={event => { const files = event.currentTarget.files; if (files) void uploadItems(uploadFolder, pickedItems(files)); event.currentTarget.value = ''; }} />

{#if loadError}
  <div class="p-6"><p role="alert" class="settings-error">{loadError}</p><button class="settings-button mt-3" onclick={boot}>Try again</button></div>
{:else}
<div class="flex h-full min-h-0 flex-col bg-dark-base text-dark-text">
  <!-- Top bar -->
  <div class="flex h-10 shrink-0 items-center gap-2 max-sm:gap-1 border-b border-dark-border bg-dark-surface px-2">
    <button type="button" onclick={() => (showLeft = !showLeft)} class={['shrink-0 p-1.5 hover:bg-dark-elevated', showLeft ? 'text-dark-text' : 'text-dark-text-muted']} title="Toggle side bar" aria-label="Toggle side bar" aria-pressed={showLeft}><PanelLeft size={15} /></button>

    {#if space}
      <div class="relative min-w-0">
        <button type="button" onclick={event => { event.stopPropagation(); spaceMenu = !spaceMenu; projectMenu = false; }} class="inline-flex w-full max-w-64 items-center gap-1.5 border border-dark-border-subtle bg-dark-base px-2.5 py-1 text-xs hover:bg-dark-elevated" aria-haspopup="menu" aria-expanded={spaceMenu} title="Switch space">
          {#if isMachine}<Monitor size={13} class={machineOnline ? 'shrink-0 text-green-400' : 'shrink-0 text-dark-text-muted'} />{:else}<Server size={13} class="shrink-0 text-dark-text-muted" />{/if}
          <span class="truncate font-medium">{space.name || 'Workspace'}</span>
          <ChevronDown size={12} class="shrink-0 text-dark-text-muted" />
        </button>
        {#if spaceMenu}
          <div role="menu" tabindex="-1" class="absolute left-0 top-full z-30 mt-1 w-80 max-sm:fixed max-sm:inset-x-2 max-sm:top-auto max-sm:w-auto border border-dark-border bg-dark-surface py-1 text-xs shadow-lg" onclick={event => event.stopPropagation()} onkeydown={() => {}}>
            {#each spaces as s (s.id)}
              <button type="button" role="menuitem" onclick={() => switchSpace(s.id)} class={['flex w-full items-center gap-2 px-3 py-1.5 text-left hover:bg-dark-elevated', space.id === s.id ? 'font-semibold' : '']}>
                {#if s.kind === 'machine'}<Monitor size={13} class={machines.find(m => m.id === s.machine_id)?.online ? 'text-green-400' : 'text-dark-text-muted'} />{:else}<Server size={13} class="text-dark-text-muted" />{/if}
                <span class="truncate">{developerSpaceLabel(s, machineName(s.machine_id))}</span>
                {#if s.is_default}<span class="ml-auto shrink-0 text-dark-text-faint">default</span>{/if}
              </button>
            {/each}
            <div class="my-1 border-t border-dark-border"></div>
            <button type="button" role="menuitem" onclick={() => { newSpaceOpen = true; spaceMenu = false; }} class="flex w-full items-center gap-2 px-3 py-1.5 text-left hover:bg-dark-elevated"><Plus size={13} /> New space</button>
            <button type="button" role="menuitem" onclick={() => { machinesOpen = true; spaceMenu = false; }} class="flex w-full items-center gap-2 px-3 py-1.5 text-left hover:bg-dark-elevated"><Monitor size={13} /> Computers…</button>
            {#if space}
              <div class="my-1 border-t border-dark-border"></div>
              <button type="button" role="menuitem" onclick={() => { spaceMenu = false; void renameSpace(); }} class="block w-full px-3 py-1.5 text-left hover:bg-dark-elevated">Rename this space</button>
              {#if !space.is_default}
                <button type="button" role="menuitem" onclick={() => { spaceMenu = false; void makeDefault(); }} class="flex w-full items-center gap-2 px-3 py-1.5 text-left hover:bg-dark-elevated"><Star size={13} /> Make default (used by Chats)</button>
              {/if}
            {/if}
          </div>
        {/if}
      </div>
    {/if}

    <div class="relative min-w-0">
      <button type="button" disabled={!runtimeAvailable} onclick={event => { event.stopPropagation(); projectMenu = !projectMenu; }} class="inline-flex w-full max-w-72 items-center gap-1.5 border border-dark-border-subtle bg-dark-base px-2.5 py-1 text-xs hover:bg-dark-elevated disabled:opacity-50" aria-haspopup="menu" aria-expanded={projectMenu}>
        <FolderGit2 size={13} class="shrink-0 text-dark-text-muted" />
        <span class="truncate font-medium">{project || 'All files'}</span>
        <ChevronDown size={12} class="shrink-0 text-dark-text-muted" />
      </button>
      {#if projectMenu && runtimeAvailable}
        <div role="menu" tabindex="-1" class="absolute left-0 top-full z-30 mt-1 w-72 max-sm:fixed max-sm:inset-x-2 max-sm:top-auto max-sm:w-auto border border-dark-border bg-dark-surface py-1 text-xs shadow-lg" onclick={event => event.stopPropagation()} onkeydown={() => {}}>
          <button type="button" role="menuitem" onclick={() => { project = ''; projectMenu = false; void refreshGitMarks(); }} class={['block w-full px-3 py-1.5 text-left hover:bg-dark-elevated', project === '' ? 'font-semibold' : '']}>All files <span class="text-dark-text-muted">/workspace</span></button>
          {#each projects as p (p.path)}
            <button type="button" role="menuitem" onclick={() => openProject(p.path)} class={['flex w-full items-center gap-2 px-3 py-1.5 text-left hover:bg-dark-elevated', project === p.path ? 'font-semibold' : '']}>
              <FolderGit2 size={13} class="text-dark-text-muted" /> <span class="truncate">{p.name}</span>
            </button>
          {/each}
          <div class="my-1 border-t border-dark-border"></div>
          <button type="button" role="menuitem" onclick={() => { newProjectMode = 'folder'; projectMenu = false; }} class="flex w-full items-center gap-2 px-3 py-1.5 text-left hover:bg-dark-elevated"><FolderPlus size={13} /> New empty project</button>
          <button type="button" role="menuitem" onclick={() => { newProjectMode = 'clone'; projectMenu = false; }} class="flex w-full items-center gap-2 px-3 py-1.5 text-left hover:bg-dark-elevated"><GitBranch size={13} /> Clone a Git repository</button>
        </div>
      {/if}
    </div>

    <span class="flex-1"></span>

    {#if space}
      <span class="hidden items-center gap-1.5 text-xs text-dark-text-muted sm:inline-flex" title={space.error || ''}>
        {#if isMachine}
          <span class={['size-2', machineOnline ? 'bg-green-500' : 'bg-dark-text-faint']}></span>
          {spaceMachine ? `${spaceMachine.name} · ${machineOnline ? 'online' : 'offline'}` : 'computer removed'}
        {:else}
          <span class={['size-2', starting ? 'bg-blue-500 animate-pulse motion-reduce:animate-none' : space.status === 'ready' ? 'bg-green-500' : space.status === 'error' ? 'bg-red-500' : 'bg-dark-text-faint']}></span>
          {starting ? 'Starting…' : space.status === 'ready' ? 'Running' : space.status === 'error' ? 'Error' : space.status === 'stopped' ? 'Stopped' : 'Not started'}
        {/if}
      </span>
      {#if runtimeConnected && space.status === 'ready' && !starting}
        <button type="button" onclick={stop} class="shrink-0 p-1.5 text-dark-text-muted hover:text-dark-text hover:bg-dark-elevated" title={isMachine ? 'Disconnect the page (the computer stays connected)' : 'Stop the container (files are kept)'} aria-label="Stop the space"><Power size={14} /></button>
      {:else if !starting}
        <button type="button" onclick={start} disabled={starting || !!space.active_control_id || (isMachine ? !machineOnline : !!space.runtime?.unavailable)} class="inline-flex items-center gap-1 px-2.5 py-1 text-xs text-dark-base hover:bg-dark-highest bg-accent disabled:opacity-50" title={isMachine ? (machineOnline ? 'Open the folder on your computer' : 'Run `at machine connect` on the computer first') : space.runtime?.unavailable ? (space.runtime.notice || 'Containers are not available on this server') : 'Start the container'}>{isMachine ? 'Open' : 'Start'}</button>
      {/if}
      {#if !isMachine}
        <button type="button" onclick={() => (settingsOpen ? (settingsOpen = false) : openSettings())} class={['shrink-0 p-1.5 hover:text-dark-text hover:bg-dark-elevated', settingsOpen ? 'text-dark-text' : 'text-dark-text-muted']} title="Space settings (image and resource limits)" aria-label="Space settings" aria-expanded={settingsOpen}><Settings size={14} /></button>
      {/if}
      <button type="button" onclick={reset} class="shrink-0 p-1.5 text-dark-text-muted hover:text-red-300 hover:bg-dark-elevated" title={isMachine ? 'Remove this space (files stay on the computer)' : 'Reset the space (deletes everything)'} aria-label={isMachine ? 'Remove the space' : 'Reset the space'}><Trash2 size={14} /></button>
    {/if}
    <button type="button" onclick={() => { showTerminal = !showTerminal; if (showTerminal && !terminals.length) newTerminal(); }} class={['shrink-0 p-1.5 hover:bg-dark-elevated', showTerminal ? 'text-dark-text' : 'text-dark-text-muted']} title="Toggle terminal (Ctrl+`)" aria-label="Toggle terminal" aria-pressed={showTerminal}><PanelBottom size={15} /></button>
    <button type="button" onclick={() => (rightView = rightView === 'git' ? 'none' : 'git')} class={['shrink-0 p-1.5 hover:bg-dark-elevated', rightView !== 'none' ? 'text-dark-text' : 'text-dark-text-muted']} title="Toggle source control" aria-label="Toggle source control" aria-pressed={rightView !== 'none'}><PanelRight size={15} /></button>
  </div>

  {#if machinesOpen}
    <MachinesPanel onclose={() => (machinesOpen = false)} onchange={list => (machines = list)} onuse={useMachine}
      uselabel={m => (spaces.some(s => s.kind === 'machine' && s.machine_id === m.id) ? 'Open space' : 'Create space')} />
  {/if}

  {#if newSpaceOpen}
    <form class="border-b border-dark-border bg-dark-surface px-3 py-2 text-xs" onsubmit={submitNewSpace}>
      <div class="flex flex-wrap items-end gap-2">
        <label class="w-52">Name
          <input bind:value={newSpace.name} required maxlength="64" placeholder="e.g. Experiments" class="mt-1 block w-full border border-dark-border bg-dark-base px-2 py-1.5 text-sm text-dark-text" />
        </label>
        <div role="radiogroup" aria-label="Where the space runs" class="flex items-center gap-3 py-1.5">
          <label class="flex items-center gap-1.5"><input type="radio" name="space-kind" checked={newSpace.kind === 'container'} onchange={() => (newSpace.kind = 'container')} /> Container on the server</label>
          <label class="flex items-center gap-1.5"><input type="radio" name="space-kind" checked={newSpace.kind === 'machine'} onchange={() => (newSpace.kind = 'machine')} /> One of my computers</label>
        </div>
        {#if newSpace.kind === 'machine'}
          <label class="w-48">Computer
            <select bind:value={newSpace.machineId} class="mt-1 block w-full border border-dark-border bg-dark-base px-2 py-1.5 text-sm text-dark-text">
              <option value="">Choose…</option>
              {#each machines.filter(m => m.paired) as m (m.id)}<option value={m.id}>{m.name}{m.online ? '' : ' (offline)'}</option>{/each}
            </select>
          </label>
          <label class="w-56" title="Relative to the folder the computer shares; empty = the whole shared folder">Folder
            <input bind:value={newSpace.root} placeholder="e.g. code (empty = all)" spellcheck="false" class="mt-1 block w-full border border-dark-border bg-dark-base px-2 py-1.5 font-mono text-sm text-dark-text" />
          </label>
        {/if}
        <button type="submit" disabled={creatingSpace || !newSpace.name.trim()} class="inline-flex items-center gap-1.5 bg-accent px-3 py-1.5 font-medium text-dark-base disabled:opacity-50">{#if creatingSpace}<LoaderCircle size={13} class="animate-spin motion-reduce:animate-none" />{/if}Create</button>
        <button type="button" onclick={() => (newSpaceOpen = false)} class="px-2 py-1.5 text-dark-text-secondary hover:bg-dark-elevated">Cancel</button>
      </div>
      {#if newSpace.kind === 'machine'}
        <p class="mt-1.5 text-dark-text-muted">
          {#if !machines.some(m => m.paired)}No computer is connected yet. <button type="button" class="underline underline-offset-2" onclick={() => { machinesOpen = true; }}>Add one</button> first.{:else}The space is a folder on that computer; commands run there directly, as the account running <code class="font-mono">at machine connect</code>.{/if}
        </p>
      {:else}
        <p class="mt-1.5 text-dark-text-muted">A new, empty container with its own <code class="font-mono">/workspace</code>. Change its image and limits under settings after creating it.</p>
      {/if}
    </form>
  {/if}

  {#if isMachine && !machineOnline}
    <p role="status" class="flex items-start gap-2 border-b border-dark-border px-3 py-2 text-xs text-dark-text-secondary">
      <SquareAlert size={14} class="mt-0.5 shrink-0" />
      <span>{spaceMachine ? `${spaceMachine.name} is offline.` : 'The computer of this space was removed.'} Run <code class="font-mono">at machine connect</code> on it, then press Open. <button type="button" class="underline underline-offset-2" onclick={() => (machinesOpen = true)}>Computers…</button></span>
    </p>
  {/if}

  {#if space?.status === 'error' && !starting}
    <p role="alert" class="flex items-start gap-2 border-b border-red-900 bg-red-950/40 px-3 py-2 text-xs text-red-300"><SquareAlert size={14} class="mt-0.5 shrink-0" /> {space.error || 'The space could not start.'} Files in your space are safe; try Start again.</p>
  {/if}
  {#if space?.execution_suspended && !starting}
    <p role="status" class="flex items-start gap-2 border-b border-dark-border px-3 py-2 text-xs text-dark-text-secondary">
      <SquareAlert size={14} class="mt-0.5 shrink-0" />
      <span>{space.active_control_id ? 'Space control is pending. If its owner stopped, an operator must verify runtime termination before recovery.' : 'Runtime access is suspended. Use Start to reopen it.'} Files are kept. Work is never restarted automatically.</span>
    </p>
  {/if}

  {#if space?.runtime?.notice && !(isMachine && space.runtime.unavailable)}
    <p class="border-b border-dark-border px-3 py-2 text-xs text-dark-text-secondary">{space.runtime.notice}{#if space.runtime.unavailable}
      {@const paired = machines.filter(m => m.paired)}
      {#if paired.length}
        Use one of your computers instead:
        {#each paired as m (m.id)}
          <button type="button" onclick={() => useMachine(m)} class="ml-1 underline underline-offset-2 hover:text-dark-text">{m.name}</button>
        {/each}
      {:else}
        <button type="button" onclick={() => (machinesOpen = true)} class="underline underline-offset-2 hover:text-dark-text">Connect your computer instead</button>
        (<a href="#/docs?g=developer-computers" class="underline underline-offset-2 hover:text-dark-text">how</a>).
      {/if}
    {/if}</p>
  {/if}

  {#if settingsOpen && space}
    <form class="border-b border-dark-border bg-dark-surface px-3 py-2 text-xs" onsubmit={event => { event.preventDefault(); void saveSettings(); }}>
      <div class="flex flex-wrap items-end gap-2">
        <label class="min-w-64 flex-[2]">Base image
          <input bind:value={settingsForm.image} placeholder={DEFAULT_DEVELOPER_IMAGE} spellcheck="false" autocomplete="off" class="mt-1 block w-full border border-dark-border bg-dark-base px-2 py-1.5 font-mono text-sm text-dark-text" />
        </label>
        <label class="w-24" title="Cores, e.g. 2 or 0.5. Empty = 2; host = no limit">CPU cores<input bind:value={settingsForm.cpu} placeholder="2" inputmode="text" list="developer-host-limit" class="mt-1 block w-full border border-dark-border bg-dark-base px-2 py-1.5 font-mono text-sm text-dark-text" /></label>
        <label class="w-24" title="Size, e.g. 512m or 4g. Empty = 4g; host = no limit">Memory<input bind:value={settingsForm.memory} placeholder="4g" list="developer-host-limit" class="mt-1 block w-full border border-dark-border bg-dark-base px-2 py-1.5 font-mono text-sm text-dark-text" /></label>
        <datalist id="developer-host-limit"><option value="host"></option></datalist>
        <label class="w-24">Disk (GiB)<input bind:value={settingsForm.diskGiB} placeholder="20" inputmode="decimal" class="mt-1 block w-full border border-dark-border bg-dark-base px-2 py-1.5 font-mono text-sm text-dark-text" /></label>
        <label class="flex items-center gap-1.5 py-1.5" title="After a Chats tool edits a file, run gofmt, prettier, ruff, rustfmt, shfmt… when installed in the space"><input type="checkbox" bind:checked={settingsForm.format} />Format after edits</label>
        <button type="submit" disabled={settingsSaving || starting} class="inline-flex items-center gap-1.5 px-3 py-1.5 font-medium text-dark-base disabled:opacity-50 bg-accent">{#if settingsSaving}<LoaderCircle size={13} class="animate-spin motion-reduce:animate-none" />{/if}{space.status === 'ready' ? 'Save & restart' : 'Save'}</button>
        <button type="button" onclick={() => (settingsOpen = false)} class="px-2 py-1.5 text-dark-text-secondary hover:bg-dark-elevated">Cancel</button>
      </div>
      <p class="mt-1.5 text-dark-text-muted">
        Leave empty for <code class="font-mono">{DEFAULT_DEVELOPER_IMAGE}</code>. AT installs no development tools.
        Write <code class="font-mono">host</code> for CPU or memory to use the host's without a limit{#if space.runtime?.backend === 'kubernetes'} (Kubernetes keeps the default limit){/if}.
        {#if space.runtime?.backend === 'kubernetes'}
          Use a prepared Linux image for tools you need after a restart. Installed packages are lost when the pod stops or is replaced; workspace and enabled home volumes are kept.
        {:else}
          Add tools from the terminal. Installed packages stay while the container is stopped and are lost when the image or limits change; files in <code class="font-mono">/workspace</code> are kept.
        {/if}
      </p>
      <div role="group" aria-label="Isolation" class="mt-2 border-t border-dark-border pt-2">
        <div class="flex flex-wrap items-center gap-x-4 gap-y-1">
          <span class="text-dark-text-muted">Isolation</span>
          {#each isolationChoices as option (option.id)}
            {@const selectable = option.available || option.id === storedIsolation}
            <label class={['flex items-center gap-1.5', !selectable ? 'opacity-50' : '']} title={option.available ? '' : option.notice}>
              <input type="radio" name="isolation" checked={settingsForm.isolation === option.id} disabled={!selectable} onchange={() => (settingsForm.isolation = option.id)} />{option.label}
            </label>
          {/each}
          <label class={['flex items-center gap-1.5', !dockerInsideAllowed(settingsForm.isolation) ? 'opacity-50' : '']} title={dockerInsideAllowed(settingsForm.isolation) ? 'Run a Docker daemon inside this space' : 'Needs Sysbox or microVM isolation'}>
            <input type="checkbox" bind:checked={settingsForm.dockerInside} disabled={!dockerInsideAllowed(settingsForm.isolation)} />Docker inside
          </label>
        </div>
        <p class="mt-1 text-dark-text-muted">
          {#if selectedIsolation && !selectedIsolation.available}
            <span class="text-[var(--oc-red)]">This space uses {selectedIsolation.label} isolation, but the server does not offer it now, so the space cannot start. {selectedIsolation.notice}</span>
          {:else}
            {isolationDescription(settingsForm.isolation)}
            {#if dockerInsideAllowed(settingsForm.isolation) && settingsForm.dockerInside}
              Docker inside: install Docker in the image or from the terminal (for example <code class="font-mono">apt install docker.io</code>), then start it with <code class="font-mono">dockerd &amp;</code>. Images and containers are kept in a separate volume across restarts and are deleted with the space.
            {/if}
          {/if}
        </p>
        {#if isolationChoices.some(option => option.id && !option.available)}
          <p class="mt-1 text-dark-text-faint">
            {#each isolationChoices.filter(option => option.id && !option.available) as option}
              <span class="block">{option.label}: {option.notice}</span>
            {/each}
          </p>
        {/if}
      </div>
      <HomeSettings running={space.status === 'ready'} onrestart={restartForHome} />
    </form>
  {/if}

  {#if newProjectMode && runtimeAvailable}
    <form class="flex flex-wrap items-end gap-2 border-b border-dark-border bg-dark-surface px-3 py-2 text-xs" onsubmit={event => { event.preventDefault(); void createProject(); }}>
      {#if newProjectMode === 'clone'}
        <label class="min-w-64 flex-[2]">Repository URL<input bind:value={cloneRemote} required placeholder="https://github.com/org/repo.git" class="mt-1 block w-full border border-dark-border bg-dark-base px-2 py-1.5 font-mono text-sm text-dark-text" /></label>
        <label class="w-32">Branch<input bind:value={cloneBranch} placeholder="default" class="mt-1 block w-full border border-dark-border bg-dark-base px-2 py-1.5 font-mono text-sm text-dark-text" /></label>
      {/if}
      <label class="min-w-40 flex-1">Folder name{newProjectMode === 'clone' ? ' (optional)' : ''}<input bind:value={newProjectName} required={newProjectMode === 'folder'} placeholder={newProjectMode === 'clone' ? 'from the URL' : 'my-project'} class="mt-1 block w-full border border-dark-border bg-dark-base px-2 py-1.5 text-sm text-dark-text" /></label>
      <button type="submit" disabled={creatingProject} class="inline-flex items-center gap-1.5 px-3 py-1.5 font-medium text-dark-base disabled:opacity-50 bg-accent">{#if creatingProject}<LoaderCircle size={13} class="animate-spin motion-reduce:animate-none" />{/if}{newProjectMode === 'clone' ? 'Clone' : 'Create'}</button>
      <button type="button" onclick={() => (newProjectMode = '')} class="px-2 py-1.5 text-dark-text-secondary hover:bg-dark-elevated">Cancel</button>
    </form>
  {/if}

  <div class="flex min-h-0 flex-1">
    <!-- Left: explorer -->
    {#if showLeft}
      <aside class="grain-background flex min-h-0 shrink-0 flex-col border-r border-dark-border bg-dark-base max-md:absolute max-md:inset-y-10 max-md:left-0 max-md:z-20 max-md:w-[85vw] max-md:shadow-xl" style={`width:${leftWidth}px`}>
        <a href={chatProjectLink(project)} class="group flex h-9 shrink-0 items-center gap-2 border-b border-dark-border px-3 text-xs text-dark-text-secondary hover:bg-dark-surface hover:text-dark-text" title="Chats can read, edit and commit in this space with the Developer Space tools">
          <MessageSquare size={13} class="shrink-0 text-accent" />
          <span class="min-w-0 flex-1 truncate">Work on <span class="font-semibold text-dark-text">{project || 'the space'}</span> in Chats</span>
          <ChevronRight size={12} class="shrink-0 text-dark-text-faint group-hover:text-dark-text" />
        </a>

        <div class="flex h-9 shrink-0 items-center gap-0.5 border-b border-dark-border px-1">
          <div role="tablist" aria-label="Side bar" class="flex items-stretch self-stretch">
            <button type="button" role="tab" aria-selected={sidebarView === 'files'} onclick={() => (sidebarView = 'files')} class={['relative px-2.5 text-[11px] font-semibold', sidebarView === 'files' ? 'text-dark-text' : 'text-dark-text-muted hover:text-dark-text-secondary']}>Files{#if sidebarView === 'files'}<span class="absolute inset-x-1.5 bottom-0 h-0.5 bg-accent"></span>{/if}</button>
            <button type="button" role="tab" aria-selected={sidebarView === 'search'} onclick={() => (sidebarView = 'search')} class={['relative px-2.5 text-[11px] font-semibold', sidebarView === 'search' ? 'text-dark-text' : 'text-dark-text-muted hover:text-dark-text-secondary']}>Search{#if sidebarView === 'search'}<span class="absolute inset-x-1.5 bottom-0 h-0.5 bg-accent"></span>{/if}</button>
          </div>
          <span class="flex-1"></span>
          {#if sidebarView === 'files' && runtimeAvailable}
            <button type="button" onclick={() => createEntry(focusedEntry?.type === 'dir' ? focusedEntry.path : focusedEntry ? parentPath(focusedEntry.path) : treeRoot, 'file')} class="p-1 text-dark-text-muted hover:text-dark-text hover:bg-dark-elevated" title="New file" aria-label="New file"><FilePlus size={13} /></button>
            <button type="button" onclick={() => createEntry(focusedEntry?.type === 'dir' ? focusedEntry.path : focusedEntry ? parentPath(focusedEntry.path) : treeRoot, 'dir')} class="p-1 text-dark-text-muted hover:text-dark-text hover:bg-dark-elevated" title="New folder" aria-label="New folder"><FolderPlus size={13} /></button>
            <button type="button" onclick={() => pickUpload(focusedEntry?.type === 'dir' ? focusedEntry.path : treeRoot)} class="p-1 text-dark-text-muted hover:text-dark-text hover:bg-dark-elevated" title="Upload files (or drop files and folders on the tree)" aria-label="Upload files"><Upload size={13} /></button>
            <button type="button" onclick={() => pickUpload(focusedEntry?.type === 'dir' ? focusedEntry.path : treeRoot, true)} class="p-1 text-dark-text-muted hover:text-dark-text hover:bg-dark-elevated" title="Upload a folder" aria-label="Upload a folder"><FolderUp size={13} /></button>
            <button type="button" onclick={() => (showHidden = !showHidden)} class={['p-1 hover:bg-dark-elevated', showHidden ? 'text-dark-text' : 'text-dark-text-muted hover:text-dark-text']} title={showHidden ? 'Hide dotfiles (.env, .git, …)' : 'Show dotfiles (.env, .git, …)'} aria-label="Show hidden files" aria-pressed={showHidden}>{#if showHidden}<Eye size={13} />{:else}<EyeOff size={13} />{/if}</button>
            <button type="button" onclick={collapseAll} class="p-1 text-dark-text-muted hover:text-dark-text hover:bg-dark-elevated" title="Collapse all folders" aria-label="Collapse all folders"><ChevronsDownUp size={13} /></button>
            <button type="button" onclick={refreshTree} class="p-1 text-dark-text-muted hover:text-dark-text hover:bg-dark-elevated" title="Refresh" aria-label="Refresh files"><RefreshCw size={13} /></button>
          {/if}
        </div>

        {#if !runtimeAvailable}
          <p role="status" class="min-h-0 flex-1 px-3 py-3 text-xs text-dark-text-muted">{starting ? 'Starting your space…' : 'Start the space to browse, create or upload files.'}</p>
        {:else if sidebarView === 'files'}
          <div class="flex shrink-0 items-center gap-1.5 border-b border-dark-border-subtle px-2 py-1.5">
            <Search size={12} class="shrink-0 text-dark-text-faint" />
            <input bind:value={treeFilter} placeholder="Filter file names" aria-label="Filter file names" spellcheck="false" class="min-w-0 flex-1 bg-transparent text-xs text-dark-text placeholder:text-dark-text-faint focus:outline-none" onkeydown={event => { if (event.key === 'Escape') { treeFilter = ''; (event.currentTarget as HTMLInputElement).blur(); } }} />
            {#if treeFilter}<button type="button" onclick={() => (treeFilter = '')} class="p-0.5 text-dark-text-muted hover:text-dark-text" aria-label="Clear filter"><X size={12} /></button>{/if}
          </div>
          <!-- Breadcrumb: where the tree is rooted; clicking a segment lists from there. -->
          <nav aria-label="Location" class="flex shrink-0 items-center gap-0.5 overflow-x-auto whitespace-nowrap px-2 pt-1.5 pb-1 text-[11px] text-dark-text-muted">
            <button type="button" onclick={() => { if (project) { project = ''; void refreshGitMarks(); } }} class={['px-1 hover:text-dark-text', !project ? 'text-dark-text-secondary' : '']} title={isMachine ? 'The whole space' : '/workspace'}>{isMachine ? (space?.name || 'space') : 'workspace'}</button>
            {#if project}
              <ChevronRight size={11} class="shrink-0 text-dark-text-faint" />
              <span class="px-1 font-semibold text-dark-text-secondary">{project}</span>
            {/if}
            {#if clipboard}
              <span class="ml-auto inline-flex shrink-0 items-center gap-1 pl-2 text-dark-text-faint" title={clipboard.path}>
                {#if clipboard.mode === 'cut'}<Scissors size={11} />{:else}<Copy size={11} />{/if}{baseName(clipboard.path)}
                <button type="button" onclick={() => (clipboard = null)} class="hover:text-dark-text" aria-label="Clear clipboard"><X size={11} /></button>
              </span>
            {/if}
          </nav>
          <!-- svelte-ignore a11y_no_static_element_interactions -->
          <div
            aria-label="Files"
            class="min-h-0 flex-1 overflow-auto pb-6"
            onkeydown={treeKeydown}
            oncontextmenu={event => { if (!(event.target as HTMLElement).closest('[data-tree-path]')) { event.preventDefault(); showMenu(event, null, treeRoot); } }}
            ondragover={event => { event.preventDefault(); if (event.dataTransfer) event.dataTransfer.dropEffect = event.dataTransfer.types.includes(TREE_DRAG_TYPE) ? 'move' : 'copy'; }}
            ondrop={event => {
              event.preventDefault();
              const moved = event.dataTransfer?.getData(TREE_DRAG_TYPE);
              if (moved) { if (parentPath(moved) !== treeRoot) void dropMove(moved, treeRoot); }
              else if (event.dataTransfer?.files.length) void uploadDrop(treeRoot, event.dataTransfer);
            }}
          >
            <FileTree
              {listings} {expanded} loading={folderLoading} folder={treeRoot}
              selected={activeTab?.kind === 'file' ? activeTab.path : ''} focused={focusedPath}
              cut={clipboard?.mode === 'cut' ? clipboard.path : ''} {showHidden} filter={treeFilter} {draft}
              {dirty} changed={gitChanged}
              ontoggle={toggleFolder} onopen={entry => openFile(entry.path)} onfocus={path => (focusedPath = path)}
              onmenu={(event, entry) => showMenu(event, entry)}
              ondropfiles={(folder, transfer) => uploadDrop(folder, transfer)}
              onmove={(from, to) => dropMove(from, to)}
              oncommit={commitDraft} oncanceldraft={() => (draft = null)}
            />
            {#if !project && listings['']?.length === 0 && !draft}
              <div class="px-3 py-3 text-xs text-dark-text-muted">
                <p>Your space is empty.</p>
                <button type="button" onclick={() => (newProjectMode = 'clone')} class="mt-2 inline-flex items-center gap-1.5 underline-offset-2 hover:underline text-dark-text"><GitBranch size={12} /> Clone a repository</button><br />
                <button type="button" onclick={() => (newProjectMode = 'folder')} class="mt-1 inline-flex items-center gap-1.5 underline-offset-2 hover:underline text-dark-text"><FolderPlus size={12} /> Create an empty project</button>
              </div>
            {:else if !showHidden && (listings[treeRoot] ?? []).length > 0 && (listings[treeRoot] ?? []).every(e => isHiddenName(e.name))}
              <p class="px-3 py-3 text-xs text-dark-text-muted">Only hidden files here. <button type="button" class="underline underline-offset-2 hover:text-dark-text" onclick={() => (showHidden = true)}>Show them</button></p>
            {/if}
          </div>
          {#if upload}
            <!-- Upload progress: files and bytes; Cancel stops after the current file. -->
            <div class="shrink-0 border-t border-dark-border px-3 py-2 text-[11px] text-dark-text-secondary" role="status">
              <div class="flex items-center gap-2">
                <LoaderCircle size={12} class="shrink-0 animate-spin text-accent motion-reduce:animate-none" />
                <span class="min-w-0 flex-1 truncate" title={upload.current}>Uploading {upload.done + 1 > upload.total ? upload.total : upload.done + 1}/{upload.total} · {upload.current}</span>
                <button type="button" onclick={() => { if (upload) upload.cancelled = true; }} disabled={upload.cancelled} class="shrink-0 px-1.5 text-dark-text-muted hover:text-dark-text disabled:opacity-50">{upload.cancelled ? 'Stopping…' : 'Cancel'}</button>
              </div>
              <div class="mt-1.5 h-1 bg-dark-elevated"><div class="h-full bg-accent" style={`width:${upload.totalBytes ? Math.round((upload.bytes / upload.totalBytes) * 100) : Math.round((upload.done / upload.total) * 100)}%`}></div></div>
              <p class="mt-1 text-dark-text-faint">{formatSize(upload.bytes)} of {formatSize(upload.totalBytes)}{upload.failed ? ` · ${upload.failed} failed` : ''}</p>
            </div>
          {/if}
          {#if focusedEntry}
            {@const kind = fileIcons[fileKind(focusedEntry.name)]}
            <!-- Details of the focused entry. -->
            <div class="flex shrink-0 items-center gap-2 border-t border-dark-border px-3 py-1.5 text-[11px] text-dark-text-muted" title={focusedEntry.path}>
              {#if focusedEntry.type === 'dir'}<FolderOpen size={12} class="shrink-0 text-[var(--oc-peach)]" />{:else if focusedEntry.type === 'symlink'}<Link2 size={12} class="shrink-0" />{:else}<kind.icon size={12} class={`shrink-0 ${kind.tone}`} />{/if}
              <span class="min-w-0 flex-1 truncate text-dark-text-secondary">{focusedEntry.name}</span>
              {#if focusedEntry.type !== 'dir'}<span class="shrink-0">{formatSize(focusedEntry.size)}</span>{/if}
              {#if focusedEntry.mtime}<span class="shrink-0">{new Date(focusedEntry.mtime * 1000).toLocaleString(undefined, { dateStyle: 'short', timeStyle: 'short' })}</span>{/if}
            </div>
          {/if}
        {:else}
          <div class="flex min-h-0 flex-1 flex-col">
            <form class="p-2" onsubmit={event => { event.preventDefault(); void runSearch(); }}>
              <div class="flex border border-dark-border bg-dark-base">
                <input bind:value={searchQuery} placeholder={`Search ${project || 'all files'} (regex)`} aria-label="Search text" class="min-w-0 flex-1 bg-transparent px-2 py-1 text-xs text-dark-text focus:outline-none" />
                <button type="submit" class="px-2 text-dark-text-muted" aria-label="Search">{#if searching}<LoaderCircle size={13} class="animate-spin motion-reduce:animate-none" />{:else}<Search size={13} />{/if}</button>
              </div>
            </form>
            <ul class="min-h-0 flex-1 overflow-y-auto text-xs">
              {#each searchResults as match, i (i)}
                {@const kind = fileIcons[fileKind(baseName(match.path))]}
                <li><button type="button" onclick={() => openFile(joinPath(project, match.path))} class="block w-full border-l-2 border-transparent px-3 py-1 text-left hover:border-accent hover:bg-dark-surface">
                  <span class="flex min-w-0 items-center gap-1.5 font-mono text-dark-text"><kind.icon size={12} class={`shrink-0 ${kind.tone}`} /><span class="truncate">{match.path}</span><span class="shrink-0 text-dark-text-faint">:{match.line}</span></span>
                  <span class="block truncate pl-[18px] font-mono text-dark-text-muted">{match.text.trim()}</span>
                </button></li>
              {:else}
                {#if searchQuery.trim() && !searching}<li class="px-3 py-2 text-dark-text-faint">Press Enter to search {project || 'all files'}.</li>{/if}
              {/each}
              {#if searchTruncated}<li class="px-3 py-1 text-dark-text-muted">Showing the first 2000 matches.</li>{/if}
            </ul>
          </div>
        {/if}
      </aside>
      <div role="separator" aria-orientation="vertical" aria-label="Resize side bar" class="w-1 shrink-0 cursor-col-resize bg-transparent hover:bg-accent/40 max-md:hidden" onpointerdown={resizeLeft}></div>
    {/if}

    <!-- Center: tabs + terminal -->
    <div class="flex min-h-0 min-w-0 flex-1 flex-col">
      <div class="flex h-9 shrink-0 items-end overflow-x-auto border-b border-dark-border bg-dark-surface">
        {#each tabs as tab (tab.key)}
          {@const tabKind = tab.kind === 'file' ? fileIcons[fileKind(baseName(tab.path))] : null}
          <div data-tab-key={tab.key} class={['group relative flex h-9 shrink-0 items-center gap-1.5 border-r border-dark-border pl-3 pr-1.5 text-xs', tab.key === activeKey ? 'bg-dark-base text-dark-text' : 'text-dark-text-muted hover:bg-dark-elevated hover:text-dark-text-secondary']}>
            {#if tab.key === activeKey}<span aria-hidden="true" class="absolute inset-x-0 top-0 h-0.5 bg-accent"></span>{/if}
            <button type="button" onclick={() => (activeKey = tab.key)} onauxclick={event => { if (event.button === 1) { event.preventDefault(); closeTab(tab.key); } }} class="inline-flex max-w-52 items-center gap-1.5" title={tab.kind === 'file' ? tab.path : tab.kind === 'diff' ? tab.file : ''}>
              {#if tab.kind === 'diff'}
                <GitCompare size={13} class="shrink-0 text-[var(--oc-peach)]" />
              {:else if tabKind}
                <tabKind.icon size={13} class={`shrink-0 ${tabKind.tone}`} />
              {/if}
              <span class="truncate">{tabLabel(tab)}</span>
            </button>
            <button type="button" onclick={() => closeTab(tab.key)} class="flex size-5 items-center justify-center hover:bg-dark-elevated" aria-label={`Close ${tabLabel(tab)}`}>
              {#if tab.kind === 'file' && tab.content !== tab.saved}
                <span class="size-2 group-hover:hidden bg-dark-text-secondary"></span>
                <X size={12} class="hidden group-hover:block" />
              {:else}
                <X size={12} class="opacity-50 group-hover:opacity-100" />
              {/if}
            </button>
          </div>
        {/each}
      </div>

      <div class="relative min-h-0 flex-1">
        {#each tabs as tab (tab.key)}
          <div class={['absolute inset-0 flex flex-col', tab.key === activeKey ? '' : 'invisible']}>
            {#if !runtimeAvailable}
              <p role="status" class="p-4 text-xs text-dark-text-muted">Start the space to access this file. Unsaved edits are kept.</p>
            {:else if tab.kind === 'file'}
              <div class="flex h-8 shrink-0 items-center gap-2 border-b border-dark-border px-3 text-xs text-dark-text-muted">
                <span class="flex min-w-0 flex-1 items-center gap-0.5 truncate font-mono" title={tab.path}>
                  {#each tab.path.split('/') as segment, i (i)}
                    {#if i > 0}<ChevronRight size={11} class="shrink-0 text-dark-text-faint" />{/if}
                    <span class={i === tab.path.split('/').length - 1 ? 'text-dark-text-secondary' : ''}>{segment}</span>
                  {/each}
                </span>
                {#if isMarkdownFile(tab.path) && !tab.binary}
                  <button type="button" onclick={() => patchTab(tab.key, { preview: !tab.preview })} class="px-1.5 py-0.5 hover:bg-dark-elevated">{tab.preview ? 'Edit' : 'Preview'}</button>
                {/if}
                {#if tab.content !== tab.saved && !tab.binary}
                  <button type="button" onclick={() => saveTab(tab.key)} class="px-2 py-0.5 text-dark-base bg-accent" title="Save (Ctrl+S)">Save</button>
                {/if}
                <button type="button" onclick={() => download(tab.path)} class="p-1 hover:bg-dark-elevated" title="Download" aria-label="Download file"><Download size={13} /></button>
                <button type="button" onclick={() => loadFileTab(tab.key)} class="p-1 hover:bg-dark-elevated" title="Reload from disk" aria-label="Reload file"><RefreshCw size={13} /></button>
              </div>
              {#if tab.stale}
                <div class="flex flex-wrap items-center gap-2 border-b border-amber-800 bg-amber-950/40 px-3 py-1.5 text-xs text-amber-200">
                  <span class="flex-1">This file changed on disk{tab.content !== tab.saved ? ' while you were editing it' : ''}.</span>
                  <button type="button" onclick={() => loadFileTab(tab.key)} class="border border-amber-400 px-2 py-0.5 hover:bg-amber-900">Load disk version</button>
                  {#if tab.content !== tab.saved}<button type="button" onclick={() => overwrite(tab.key)} class="border border-amber-400 px-2 py-0.5 hover:bg-amber-900">Keep mine and overwrite</button>{/if}
                </div>
              {/if}
              <div class="min-h-0 flex-1">
                {#if tab.loading}
                  <p class="p-4 text-sm text-dark-text-muted">Loading…</p>
                {:else if tab.error}
                  <div class="p-4 text-sm">
                    <p role="alert" class="text-red-400">{tab.error}</p>
                    <button type="button" onclick={() => download(tab.path)} class="mt-2 inline-flex items-center gap-1.5 border border-dark-border px-3 py-1.5 text-xs hover:bg-dark-elevated"><Download size={13} /> Download</button>
                  </div>
                {:else if tab.mediaURL && previewKind(tab.path) === 'video'}
                  <div class="flex h-full items-center justify-center bg-black p-2">
                    <!-- svelte-ignore a11y_media_has_caption -->
                    <video src={tab.mediaURL} controls preload="metadata" class="max-h-full max-w-full" onerror={() => patchTab(tab.key, { error: 'This browser cannot play this video format. Download it instead.' })}></video>
                  </div>
                {:else if tab.mediaURL && previewKind(tab.path) === 'audio'}
                  {@const kindIcon = fileIcons[fileKind(baseName(tab.path))]}
                  <div class="flex h-full flex-col items-center justify-center gap-4 p-6">
                    <kindIcon.icon size={48} class={kindIcon.tone} />
                    <p class="font-mono text-sm text-dark-text-secondary">{baseName(tab.path)}</p>
                    <audio src={tab.mediaURL} controls preload="metadata" class="w-full max-w-lg" onerror={() => patchTab(tab.key, { error: 'This browser cannot play this audio format. Download it instead.' })}></audio>
                  </div>
                {:else if tab.mediaURL && previewKind(tab.path) === 'pdf'}
                  <iframe src={tab.mediaURL} title={tab.path} class="h-full w-full border-0 bg-white"></iframe>
                {:else if tab.imageURL}
                  <div class="flex h-full flex-col">
                    <div class="flex min-h-0 flex-1 items-center justify-center overflow-auto bg-[conic-gradient(var(--color-dark-surface)_25%,var(--color-dark-base)_0_50%,var(--color-dark-surface)_0_75%,var(--color-dark-base)_0)] bg-[length:16px_16px] p-4">
                      <img src={tab.imageURL} alt={tab.path} class="max-h-full max-w-full" onload={event => { const img = event.currentTarget as HTMLImageElement; imageSizes = { ...imageSizes, [tab.key]: `${img.naturalWidth} × ${img.naturalHeight}` }; }} />
                    </div>
                    {#if imageSizes[tab.key]}<p class="shrink-0 border-t border-dark-border px-3 py-1 text-[11px] text-dark-text-muted">{imageSizes[tab.key]} px</p>{/if}
                  </div>
                {:else if tab.binary || tab.tooLarge}
                  <div class="p-4 text-sm text-dark-text-secondary">
                    <p>{tab.tooLarge ? 'This file is larger than the 2 MiB editor limit.' : 'This is a binary file and cannot be edited here.'}</p>
                    <button type="button" onclick={() => download(tab.path)} class="mt-2 inline-flex items-center gap-1.5 border px-3 py-1.5 text-xs border-dark-border hover:bg-dark-elevated"><Download size={13} /> Download</button>
                  </div>
                {:else if tab.preview}
                  <div class="h-full overflow-y-auto p-6"><div class="mx-auto max-w-3xl"><Markdown source={tab.content} enhance /></div></div>
                {:else}
                  <CodeEditor path={tab.path} value={tab.saved === tab.content ? tab.saved : tab.content} onchange={value => patchTab(tab.key, { content: value })} onsave={() => saveTab(tab.key)} />
                {/if}
              </div>
            {:else}
              <div class="flex h-8 shrink-0 items-center gap-2 border-b border-dark-border px-3 text-xs text-dark-text-muted">
                <span class="min-w-0 flex-1 truncate font-mono">{tab.project}/{tab.file} · {tab.head ? 'all changes' : tab.staged ? 'staged' : tab.untracked ? 'new file' : 'working tree'}</span>
                <button type="button" onclick={() => openFile(joinPath(tab.project, tab.file))} class="px-1.5 py-0.5 hover:bg-dark-elevated">Open file</button>
                <button type="button" onclick={() => loadDiff(tab.key)} class="p-1 hover:bg-dark-elevated" aria-label="Reload diff"><RefreshCw size={13} /></button>
              </div>
              <div class="min-h-0 flex-1 overflow-auto bg-dark-base">
                {#if tab.loading}
                  <p class="p-4 text-sm text-dark-text-muted">Loading…</p>
                {:else if !tab.diff.trim()}
                  <p class="p-4 text-sm text-dark-text-muted">No differences.</p>
                {:else}
                  <pre class="min-w-max py-2 font-mono text-xs leading-5">{#each tab.diff.split('\n') as line}<div class={['px-4', diffLineClass(line)]}>{line || ' '}</div>{/each}</pre>
                {/if}
              </div>
            {/if}
          </div>
        {:else}
          <div class="flex h-full flex-col items-center justify-center gap-3 p-6 text-center text-sm text-dark-text-muted">
            <FolderGit2 size={32} class="text-dark-border" />
            <p class="max-w-md">Pick a project from the top bar or open a file from the side bar. To have an AI read, edit or commit here, open Chats and turn on the Developer Space tools.</p>
            <div class="flex flex-wrap justify-center gap-2">
              <a href={chatProjectLink(project)} class="inline-flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium text-dark-base hover:bg-dark-highest bg-accent"><MessageSquare size={13} /> Work on {project || 'the space'} in Chats</a>
              <button type="button" disabled={!runtimeAvailable} onclick={() => (newProjectMode = 'clone')} class="inline-flex items-center gap-1.5 border border-dark-border px-3 py-1.5 text-xs hover:bg-dark-elevated disabled:opacity-50"><GitBranch size={13} /> Clone a repository</button>
            </div>
          </div>
        {/each}
      </div>

      {#if showTerminal}
        {#if !terminalMinimized || space?.status !== 'ready'}
          <div role="separator" aria-orientation="horizontal" aria-label="Resize terminal" class="h-1 shrink-0 cursor-row-resize hover:bg-accent/50 bg-dark-border" onpointerdown={resizeTerminal}></div>
        {/if}
        {#if runtimeAvailable}
          <!-- Minimizing clips the panel to its tab strip instead of unmounting
               it, so the shells stay connected and xterm keeps its size. Full
               screen restyles the same elements for the same reason; fixed skips
               the body's safe-area padding, so it brings its own. -->
          <div
            class={terminalMaximized ? 'fixed inset-0 z-50 bg-dark-surface' : 'shrink-0 overflow-hidden'}
            style={terminalMaximized ? 'padding:env(safe-area-inset-top) env(safe-area-inset-right) env(safe-area-inset-bottom) env(safe-area-inset-left)' : `height:${terminalMinimized ? 32 : terminalHeight}px`}
          >
            <div style={terminalMaximized ? 'height:100%' : `height:${terminalHeight}px`}>
              <TerminalPanel tabs={terminals} active={activeTerminal} minimized={terminalMinimized} ontoggleminimize={() => (terminalMinimized = !terminalMinimized)} maximized={terminalMaximized} ontogglemaximize={toggleTerminalMaximized} onselect={id => (activeTerminal = id)} onclose={closeTerminal} onnew={newTerminal} onreconnect={id => { terminals = terminals.map(t => (t.id === id ? { ...t, generation: t.generation + 1 } : t)); }} />
            </div>
          </div>
        {:else}
          <div class="flex shrink-0 items-center justify-center bg-[#1e1e1e] text-xs text-dark-text-muted" style={`height:${terminalHeight}px`}>{starting ? 'Starting your space…' : 'Start the space to open a terminal.'}</div>
        {/if}
      {/if}
    </div>

    <!-- Right: source control -->
    {#if rightView === 'git'}
      <div role="separator" aria-orientation="vertical" aria-label="Resize source control" class="w-1 shrink-0 cursor-col-resize hover:bg-accent/40 max-md:hidden" onpointerdown={resizeRight}></div>
      <aside class="grain-background flex min-h-0 shrink-0 flex-col border-l border-dark-border bg-dark-base max-md:absolute max-md:inset-y-10 max-md:right-0 max-md:z-20 max-md:w-[85vw] max-md:shadow-xl" style={`width:${rightWidth}px`}>
        <div class="flex h-9 shrink-0 items-center border-b border-dark-border px-3">
          <h3 class="flex-1 text-[11px] font-semibold text-dark-text-muted">Source control{project ? ` · ${project}` : ''}</h3>
        </div>
        <div class="min-h-0 flex-1">
          {#if runtimeAvailable}
            <GitPanel project={project} revision={gitRevision} ondiff={openDiff} onchanged={() => { void refreshTree(); for (const t of tabs) if (t.kind === 'file' && t.content === t.saved) void loadFileTab(t.key); }} />
          {:else}
            <p class="p-3 text-xs text-dark-text-muted">Start the space to see changes.</p>
          {/if}
        </div>
      </aside>
    {/if}
  </div>
</div>
{/if}

{#snippet menuItem(label: string, icon: typeof Copy | null, run: () => void, hint = '', danger = false)}
  {@const Icon = icon}
  <button type="button" role="menuitem" onclick={run} class={['flex w-full items-center gap-2 px-3 py-1.5 text-left', danger ? 'text-[var(--oc-red)] hover:bg-red-950/40' : 'text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text']}>
    <span class="flex w-3.5 shrink-0 justify-center">{#if Icon}<Icon size={13} />{/if}</span>
    <span class="flex-1">{label}</span>
    {#if hint}<kbd class="font-sans text-[10px] text-dark-text-faint">{hint}</kbd>{/if}
  </button>
{/snippet}

{#if menu && runtimeAvailable}
  {@const entry = menu.entry}
  {@const folder = menu.folder}
  <div role="menu" tabindex="-1" class="fixed z-50 w-60 border border-dark-border bg-dark-surface py-1 text-xs shadow-lg" style={`left:${menu.x}px;top:${menu.y}px`} onclick={event => event.stopPropagation()} onkeydown={() => {}}>
    {#if entry}
      <p class="truncate border-b border-dark-border-subtle px-3 pb-1.5 pt-0.5 font-mono text-[11px] text-dark-text-faint" title={entry.path}>{entry.path}</p>
    {/if}
    {#if entry && entry.type !== 'dir'}
      {@render menuItem('Open', FileText, () => { menu = null; void openFile(entry.path); }, 'Enter')}
      {@render menuItem('Download', Download, () => { menu = null; void download(entry.path); })}
      <div class="my-1 border-t border-dark-border-subtle"></div>
    {/if}
    {@render menuItem('New file', FilePlus, () => createEntry(folder, 'file'))}
    {@render menuItem('New folder', FolderPlus, () => createEntry(folder, 'dir'))}
    {@render menuItem('Upload files…', Upload, () => pickUpload(folder))}
    {@render menuItem('Upload folder…', FolderUp, () => pickUpload(folder, true))}
    {#if entry?.type === 'dir' || !entry}
      {@render menuItem('Download as zip', FolderDown, () => downloadFolder(entry ? entry.path : folder))}
      {@render menuItem('Open terminal here', SquareTerminal, () => terminalAt(folder))}
    {/if}
    {#if entry?.type === 'dir' && !entry.path.includes('/') && project !== entry.path}
      {@render menuItem('Open as project', FolderGit2, () => { menu = null; void openProject(entry.path); })}
    {/if}
    <div class="my-1 border-t border-dark-border-subtle"></div>
    {#if entry}
      {@render menuItem('Cut', Scissors, () => setClipboard(entry, 'cut'), 'Ctrl+X')}
      {@render menuItem('Copy', Copy, () => setClipboard(entry, 'copy'), 'Ctrl+C')}
    {/if}
    {#if clipboard}
      {@render menuItem(`Paste ${baseName(clipboard.path)}`, ClipboardPaste, () => pasteInto(folder), 'Ctrl+V')}
    {/if}
    {#if entry}
      {@render menuItem('Duplicate', Files, () => duplicateEntry(entry), 'Ctrl+D')}
      <div class="my-1 border-t border-dark-border-subtle"></div>
      {@render menuItem('Copy path', null, () => copyPath(entry.path, true))}
      {@render menuItem('Copy relative path', null, () => copyPath(entry.path, false))}
      <div class="my-1 border-t border-dark-border-subtle"></div>
      {@render menuItem('Rename', Pencil, () => renameEntry(entry), 'F2')}
      {@render menuItem('Delete', Trash2, () => deleteEntry(entry), 'Del', true)}
    {/if}
  </div>
{/if}
