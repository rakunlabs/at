<script lang="ts">
  import { Archive, ArchiveRestore, Bell, Bot, LogOut, UserPlus, Users, X } from 'lucide-svelte';
  import type { Channel, ChannelNotifyMode, ChannelRef } from '@/lib/api/channels';

  // Who is in the channel, and the person's own settings for it. The page
  // owns the channel and performs the changes.
  interface Props {
    channel: Channel;
    selfId: string;
    nameOf: (kind: string, id: string) => string;
    isOnline: (id: string) => boolean;
    canManage: boolean;
    onclose: () => void;
    onadd: () => void;
    onremove: (member: ChannelRef) => void;
    onautoreply: (agentId: string, on: boolean) => void;
    onarchive: (archived: boolean) => void;
    onnotify: (mode: ChannelNotifyMode) => void;
  }
  let { channel, selfId, nameOf, isOnline, canManage, onclose, onadd, onremove, onautoreply, onarchive, onnotify }: Props = $props();
</script>

<aside class="flex w-full min-w-0 flex-col border-l border-dark-border md:w-72 max-md:absolute max-md:inset-0 max-md:z-20 max-md:bg-dark-base" aria-label="Members">
  <header class="flex h-11 shrink-0 items-center justify-between border-b border-dark-border px-3">
    <h2 class="text-sm font-medium text-dark-text">Members</h2>
    <button onclick={onclose} aria-label="Close members" class="flex size-8 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated"><X size={15} /></button>
  </header>
  <div class="min-h-0 flex-1 overflow-y-auto p-2">
    {#if channel.kind !== 'dm' && channel.is_member && !channel.archived_at}
      <button onclick={onadd} class="mb-2 flex w-full items-center gap-2 px-2 py-1.5 text-sm text-accent hover:bg-dark-surface"><UserPlus size={14} /> Add people or agents</button>
    {/if}
    <ul>
      {#each channel.members || [] as m (m.kind + m.id)}
        <li class="group flex items-center gap-2 px-2 py-1.5 text-sm hover:bg-dark-surface">
          {#if m.kind === 'agent'}<Bot size={14} class="text-oc-violet" />{:else}
            {@const on = isOnline(m.id)}
            <span class="relative inline-flex"><Users size={14} class="text-dark-text-muted" /><span class={['absolute -bottom-0.5 -right-0.5 size-1.5 border border-dark-base', on ? 'bg-oc-green' : 'bg-dark-text-faint']} title={on ? 'Online' : 'Away'}></span></span>
            <span class="sr-only">{on ? 'online' : 'away'}</span>
          {/if}
          <span class="min-w-0 flex-1 truncate text-dark-text">{m.name || nameOf(m.kind, m.id)}{m.kind === 'user' && m.id === selfId ? ' (you)' : ''}</span>
          {#if m.role === 'owner'}<span class="text-[10px] text-dark-text-muted">owner</span>{/if}
          {#if m.kind === 'agent' && channel.kind !== 'dm'}
            <label class="flex items-center gap-1 text-[10px] text-dark-text-muted" title="Answer messages that mention nobody when the router picks it">
              <input type="checkbox" checked={m.auto_reply} disabled={!canManage || !!channel.archived_at} onchange={(e) => onautoreply(m.id, e.currentTarget.checked)} class="size-3" />
              auto
            </label>
          {/if}
          {#if channel.kind !== 'dm' && canManage && !(m.kind === 'user' && m.id === selfId)}
            <button onclick={() => onremove({ kind: m.kind, id: m.id })} aria-label={`Remove ${m.name}`} class="flex size-6 items-center justify-center text-dark-text-muted opacity-0 hover:text-oc-red group-hover:opacity-100 focus-visible:opacity-100 pointer-coarse:opacity-100"><X size={12} /></button>
          {/if}
        </li>
      {/each}
    </ul>
    {#if channel.is_member}
      <label class="mt-4 flex items-center gap-2 border-t border-dark-border px-2 pt-3 text-xs text-dark-text-secondary">
        <Bell size={13} class="shrink-0" /><span class="flex-1">Notify me</span>
        <select value={channel.notify || 'mentions'} onchange={(e) => onnotify(e.currentTarget.value as ChannelNotifyMode)} class="h-8 border border-dark-border bg-dark-base px-1 text-xs text-dark-text">
          <option value="all">All messages</option>
          <option value="mentions">Mentions and answers</option>
          <option value="mute">Nothing (mute)</option>
        </select>
      </label>
      <p class="mt-1 px-2 text-[11px] text-dark-text-muted">Applies to your devices with notifications on. Approvals always arrive.</p>
      <div class="mt-4 space-y-1 border-t border-dark-border pt-3 text-xs">
        {#if channel.kind !== 'dm' && canManage}
          <button onclick={() => onarchive(!channel.archived_at)} class="flex w-full items-center gap-2 px-2 py-1.5 text-dark-text-secondary hover:bg-dark-surface hover:text-dark-text">
            {#if channel.archived_at}<ArchiveRestore size={13} /> Unarchive channel{:else}<Archive size={13} /> Archive channel{/if}
          </button>
        {/if}
        <button onclick={() => onremove({ kind: 'user', id: selfId })} class="flex w-full items-center gap-2 px-2 py-1.5 text-dark-text-secondary hover:bg-dark-surface hover:text-oc-red"><LogOut size={13} /> Leave {channel.kind === 'dm' ? 'conversation' : 'channel'}</button>
      </div>
    {/if}
  </div>
</aside>
